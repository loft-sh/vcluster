package setup

import (
	"context"
	"errors"
	"fmt"

	"github.com/loft-sh/e2e-framework/pkg/setup/cluster"
	setuphelm "github.com/loft-sh/e2e-framework/pkg/setup/helm"
	"github.com/loft-sh/vcluster/e2e/constants"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/e2e-framework/third_party/helm"
)

// InstallPrometheus starts a ready scraper before the vCluster is created.
func InstallPrometheus(ctx context.Context, name string) error {
	GinkgoHelper()
	kube := cluster.KubeClientFrom(ctx, constants.GetHostClusterName())
	_, err := kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}, metav1.CreateOptions{})
	if err != nil {
		return err
	}
	DeferCleanup(func(ctx context.Context) {
		Expect(client.IgnoreNotFound(kube.CoreV1().Namespaces().Delete(ctx, name, metav1.DeleteOptions{}))).To(Succeed())
	})
	// Register before installation so a partially failed Helm release is cleaned up.
	// CI owns the Kind host and monitoring CRD lifecycle. Retain these CRDs
	// because other suites may use them; deleting them would destroy other monitors.
	DeferCleanup(func(ctx context.Context) {
		Eventually(func(g Gomega, ctx context.Context) {
			_, err := setuphelm.Uninstall(setuphelm.WithClusterName(constants.GetHostClusterName()), setuphelm.WithHelmOptions(helm.WithName(name), helm.WithNamespace(name), helm.WithArgs("--ignore-not-found")))(ctx)
			g.Expect(err).NotTo(HaveOccurred(), "uninstall scrape Prometheus")
		}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
	})
	var installErr error
	err = wait.PollUntilContextTimeout(ctx, constants.PollingInterval, constants.PollingTimeoutVeryLong, true, func(ctx context.Context) (bool, error) {
		_, installErr = setuphelm.Upgrade(setuphelm.WithClusterName(constants.GetHostClusterName()), setuphelm.WithHelmOptions(
			helm.WithName(name), helm.WithNamespace(name), helm.WithChart("kube-prometheus-stack"), helm.WithVersion("88.3.0"),
			helm.WithArgs("--install", "--repo=https://prometheus-community.github.io/helm-charts",
				"--set=grafana.enabled=false", "--set=alertmanager.enabled=false", "--set=nodeExporter.enabled=false", "--set=kubeStateMetrics.enabled=false", "--set=defaultRules.create=false",
				"--set=prometheus.prometheusSpec.serviceMonitorSelectorNilUsesHelmValues=false"),
		))(ctx)
		return installErr == nil, nil
	})
	if err != nil {
		return fmt.Errorf("install scrape Prometheus: %w", errors.Join(installErr, err))
	}
	By("Waiting for the scraper before creating a fresh cluster", func() {
		Eventually(func(g Gomega, ctx context.Context) {
			deployments, err := kube.AppsV1().Deployments(name).List(ctx, metav1.ListOptions{})
			g.Expect(err).NotTo(HaveOccurred(), "list scraper deployments")
			g.Expect(deployments.Items).NotTo(BeEmpty(), "Prometheus operator deployment is missing")
			for _, deployment := range deployments.Items {
				g.Expect(deployment.Status.AvailableReplicas).To(BeNumerically(">=", *deployment.Spec.Replicas), "operator %s is not ready", deployment.Name)
			}
			statefulsets, err := kube.AppsV1().StatefulSets(name).List(ctx, metav1.ListOptions{})
			g.Expect(err).NotTo(HaveOccurred(), "list scraper StatefulSets")
			g.Expect(statefulsets.Items).NotTo(BeEmpty(), "Prometheus scraper StatefulSet is missing")
			for _, statefulset := range statefulsets.Items {
				g.Expect(statefulset.Status.ReadyReplicas).To(BeNumerically(">=", *statefulset.Spec.Replicas), "scraper %s is not ready", statefulset.Name)
			}
		}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutVeryLong).Should(Succeed())
	})
	return nil
}
