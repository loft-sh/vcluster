package servicemonitor

import (
	"context"
	"crypto/sha256"
	"fmt"

	providervcluster "github.com/loft-sh/e2e-framework/pkg/provider/vcluster"
	"github.com/loft-sh/e2e-framework/pkg/setup/cluster"
	setuphelm "github.com/loft-sh/e2e-framework/pkg/setup/helm"
	"github.com/loft-sh/vcluster/e2e/constants"
	"github.com/loft-sh/vcluster/pkg/util/kubeconfig"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"
	clientpkg "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/e2e-framework/third_party/helm"
)

func currentFixture(ctx context.Context, prometheusNamespace, hostNamespace string) *fixture {
	return &fixture{host: cluster.ControllerRuntimeClientFrom(ctx, constants.GetHostClusterName()), hostKube: cluster.KubeClientFrom(ctx, constants.GetHostClusterName()), tenant: cluster.CurrentClusterClientFrom(ctx), vciName: cluster.CurrentClusterNameFrom(ctx), podNamespace: hostNamespace, prometheusNamespace: prometheusNamespace, suffix: prometheusNamespace}
}

// Upgrade applies the chart through the same CLI/provider used to create the tenant.
// Callers that need tenant API access must establish a fresh port-forward afterward.
func Upgrade(ctx context.Context, valuesFile, chartDir, hostNamespace string) {
	GinkgoHelper()
	vc, ok := cluster.From(ctx, cluster.CurrentClusterNameFrom(ctx)).(*providervcluster.Cluster)
	Expect(ok).To(BeTrue())
	Expect(vc.Upgrade(ctx, valuesFile, "--local-chart-dir", chartDir)).To(Succeed())
	host := cluster.ControllerRuntimeClientFrom(ctx, constants.GetHostClusterName())
	Eventually(func(g Gomega) {
		sts := &appsv1.StatefulSet{}
		g.Expect(host.Get(ctx, clientpkg.ObjectKey{Namespace: hostNamespace, Name: cluster.CurrentClusterNameFrom(ctx)}, sts)).To(Succeed(), "get control plane StatefulSet %s/%s", hostNamespace, cluster.CurrentClusterNameFrom(ctx))
		status := fmt.Sprintf("generation=%d/%d current=%s update=%s ready=%d/%d",
			sts.Status.ObservedGeneration, sts.Generation, sts.Status.CurrentRevision,
			sts.Status.UpdateRevision, sts.Status.ReadyReplicas, *sts.Spec.Replicas)
		g.Expect(sts.Status.ObservedGeneration).To(BeNumerically(">=", sts.Generation), status)
		g.Expect(sts.Status.UpdateRevision).NotTo(BeEmpty(), status)
		g.Expect(sts.Status.CurrentRevision).To(Equal(sts.Status.UpdateRevision), status)
		g.Expect(sts.Status.ReadyReplicas).To(Equal(*sts.Spec.Replicas), status)
	}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutVeryLong).Should(Succeed())
}

// UpgradeSpec requires a real Helm-owned, certificate-authenticated monitor as
// its precondition, so a fresh install cannot accidentally satisfy the test.
func UpgradeSpec(prometheusNamespace func() string, hostNamespace string, upgrade func(context.Context) clientpkg.Client) {
	It("hands a Helm-rendered monitor over to the controller after upgrading a released tenant", func(ctx context.Context) {
		f := currentFixture(ctx, prometheusNamespace(), hostNamespace)
		legacy := &unstructured.Unstructured{}
		legacy.SetGroupVersionKind(serviceMonitorListGVK.GroupVersion().WithKind("ServiceMonitor"))
		Expect(f.host.Get(ctx, clientpkg.ObjectKey{Namespace: hostNamespace, Name: "vc-" + f.vciName}, legacy)).To(Succeed())
		Expect(legacy.GetAnnotations()).To(HaveKeyWithValue("meta.helm.sh/release-name", f.vciName))
		endpoints, found, err := unstructured.NestedSlice(legacy.Object, "spec", "endpoints")
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue())
		Expect(endpoints).NotTo(BeEmpty())
		for _, item := range endpoints {
			ep, ok := item.(map[string]interface{})
			Expect(ok).To(BeTrue(), "ServiceMonitor endpoint must be an object")
			Expect(ep).NotTo(HaveKey("authorization"))
			tls, ok := ep["tlsConfig"].(map[string]interface{})
			Expect(ok).To(BeTrue(), "legacy endpoint must have a tlsConfig object")
			Expect(tls).To(HaveKey("cert"))
			Expect(tls).To(HaveKey("keySecret"))
		}
		By("Upgrading the existing Helm release with monitoring still enabled", func() {
			f.tenant = upgrade(ctx)
			f.assertServiceMonitorScraped(ctx, DefaultPaths)
		})
	})
}

// DisableSpec follows ScrapeSpec in an Ordered suite. The probe copies the old
// token and CA before the Secret is removed, then waits for HTTP 401 after upgrade.
func DisableSpec(hostNamespace string, disable func(context.Context)) {
	It("revokes the issued token and garbage collects the monitor when monitoring is disabled", func(ctx context.Context) {
		f := currentFixture(ctx, "", hostNamespace)
		f.suffix = "revocation"
		secret := &corev1.Secret{}
		Expect(f.host.Get(ctx, clientpkg.ObjectKey{Namespace: hostNamespace, Name: "vc-" + f.vciName + "-metrics"}, secret)).To(Succeed())
		script := fmt.Sprintf(`set -eu
cp /metrics/certificate-authority /tmp/ca
token=$(cat /metrics/token)
url='https://%s.%s/metrics'
status() { curl --silent --show-error --connect-timeout 2 --max-time 5 --cacert /tmp/ca -H "Authorization: Bearer $token" --output /dev/null --write-out '%%{http_code}' "$url"; }
test "$(status)" = 200
echo ready
while true; do
 code=$(status || true)
 if test "$code" = 401; then echo revoked; exit 0; fi
 sleep 2
done
`, f.vciName, hostNamespace)
		probe := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: f.name("metrics-token"), Namespace: hostNamespace}, Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever, AutomountServiceAccountToken: ptr.To(false),
			Containers: []corev1.Container{{Name: "probe", Image: execPodImage, Command: []string{"sh", "-c", script}, VolumeMounts: []corev1.VolumeMount{{Name: "metrics", MountPath: "/metrics", ReadOnly: true}}}},
			Volumes:    []corev1.Volume{{Name: "metrics", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: secret.Name}}}},
		}}
		Expect(f.host.Create(ctx, probe)).To(Succeed())
		DeferCleanup(func(ctx context.Context) { Expect(clientpkg.IgnoreNotFound(f.host.Delete(ctx, probe))).To(Succeed()) })
		Eventually(func(g Gomega) {
			logs, err := f.hostKube.CoreV1().Pods(hostNamespace).GetLogs(probe.Name, &corev1.PodLogOptions{}).DoRaw(ctx)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(string(logs)).To(ContainSubstring("ready"), "probe must successfully authenticate before disabling monitoring")
		}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
		disable(ctx)
		monitor := &unstructured.Unstructured{}
		monitor.SetGroupVersionKind(serviceMonitorListGVK.GroupVersion().WithKind("ServiceMonitor"))
		Eventually(func(g Gomega) {
			g.Expect(kerrors.IsNotFound(f.host.Get(ctx, clientpkg.ObjectKeyFromObject(secret), &corev1.Secret{}))).To(BeTrue(), "metrics Secret must be deleted")
			g.Expect(kerrors.IsNotFound(f.host.Get(ctx, clientpkg.ObjectKey{Namespace: hostNamespace, Name: "vc-" + f.vciName}, monitor))).To(BeTrue(), "ServiceMonitor must be garbage collected")
			got := &corev1.Pod{}
			g.Expect(f.host.Get(ctx, clientpkg.ObjectKeyFromObject(probe), got)).To(Succeed())
			if got.Status.Phase == corev1.PodFailed {
				logs, err := f.hostKube.CoreV1().Pods(hostNamespace).GetLogs(probe.Name, &corev1.PodLogOptions{}).DoRaw(ctx)
				g.Expect(err).NotTo(HaveOccurred())
				StopTrying("token revocation probe failed: " + string(logs)).Now()
			}
			g.Expect(got.Status.Phase).To(Equal(corev1.PodSucceeded), "captured token must receive HTTP 401")
		}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutVeryLong).Should(Succeed())
	})
}

// RepairSpec exercises Register's live ServiceMonitor and Secret watches. Each
// repair must finish in a minute, well before the ten-minute periodic reconcile.
// Run after ScrapeSpec and before DisableSpec in an Ordered suite.
func RepairSpec(prometheusNamespace func() string, hostNamespace string) {
	It("repairs edited and deleted monitors through the live watch and resumes scraping", func(ctx context.Context) {
		f := currentFixture(ctx, prometheusNamespace(), hostNamespace)
		f.suffix += "-repair"
		monitor := &unstructured.Unstructured{}
		monitor.SetGroupVersionKind(serviceMonitorListGVK.GroupVersion().WithKind("ServiceMonitor"))
		key := clientpkg.ObjectKey{Namespace: hostNamespace, Name: "vc-" + f.vciName}
		Expect(f.host.Get(ctx, key, monitor)).To(Succeed())
		desiredSpec := monitor.DeepCopy().Object["spec"]
		owners := monitor.GetOwnerReferences()
		Expect(owners).To(HaveLen(1))
		By("Repairing an edited endpoint without a periodic resync", func() {
			base := monitor.DeepCopy()
			Expect(unstructured.SetNestedField(monitor.Object, []interface{}{map[string]interface{}{"port": "https", "path": "/broken", "scheme": "https"}}, "spec", "endpoints")).To(Succeed())
			Expect(f.host.Patch(ctx, monitor, clientpkg.MergeFrom(base))).To(Succeed())
			Eventually(func(g Gomega) {
				g.Expect(f.host.Get(ctx, key, monitor)).To(Succeed(), "get ServiceMonitor %s", key)
				g.Expect(monitor.Object["spec"]).To(Equal(desiredSpec), "watch must restore every endpoint of ServiceMonitor %s", key)
			}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
		})
		By("Recreating a deleted monitor with its credential owner", func() {
			oldUID := monitor.GetUID()
			Expect(f.host.Delete(ctx, monitor)).To(Succeed())
			Eventually(func(g Gomega) {
				g.Expect(f.host.Get(ctx, key, monitor)).To(Succeed(), "ServiceMonitor %s must be recreated", key)
				g.Expect(monitor.GetUID()).NotTo(Equal(oldUID), "must observe a replacement ServiceMonitor %s", key)
				g.Expect(monitor.GetOwnerReferences()).To(Equal(owners), "replacement ServiceMonitor %s must keep its Secret owner", key)
				g.Expect(monitor.Object["spec"]).To(Equal(desiredSpec), "replacement ServiceMonitor %s must have the desired spec", key)
			}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
		})
		f.assertServiceMonitorScraped(ctx, DefaultPaths)
	})

	It("replaces a corrupted token through the Secret watch and resumes scoped scraping", func(ctx context.Context) {
		f := currentFixture(ctx, prometheusNamespace(), hostNamespace)
		f.suffix += "-rotation"
		secret := &corev1.Secret{}
		key := clientpkg.ObjectKey{Namespace: hostNamespace, Name: "vc-" + f.vciName + "-metrics"}
		By("Corrupting the published credential on a running tenant", func() {
			Expect(f.host.Get(ctx, key, secret)).To(Succeed())
			base := secret.DeepCopy()
			secret.Data[kubeconfig.TokenSecretKey] = []byte("invalid-metrics-token")
			Expect(f.host.Patch(ctx, secret, clientpkg.MergeFrom(base))).To(Succeed())
		})
		By("Waiting for a replacement token before the periodic reconcile", func() {
			Eventually(func(g Gomega) {
				g.Expect(f.host.Get(ctx, key, secret)).To(Succeed(), "get metrics Secret %s", key)
				g.Expect(secret.Data[kubeconfig.TokenSecretKey]).NotTo(BeEmpty(), "metrics Secret %s must hold a token", key)
				g.Expect(string(secret.Data[kubeconfig.TokenSecretKey])).NotTo(Equal("invalid-metrics-token"), "metrics Secret %s must get a replacement token", key)
			}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
		})
		// Reuse the HTTP 200/403 scope probe and require scrape timestamps
		// newer than this check, so pre-corruption samples cannot pass.
		f.assertServiceMonitorScraped(ctx, DefaultPaths)
		// The replacement token is minutes old, far from the renewal window,
		// so any change now means a reconcile re-minted a valid token. Each
		// Secret write fires the Secret watch, so that bug would loop.
		By("Keeping the valid token across reconciles", func() {
			Expect(f.host.Get(ctx, key, secret)).To(Succeed())
			before := sha256.Sum256(secret.Data[kubeconfig.TokenSecretKey])
			base := secret.DeepCopy()
			metav1.SetMetaDataAnnotation(&secret.ObjectMeta, "e2e.vcluster.loft.sh/reconcile-trigger", "keep-token")
			Expect(f.host.Patch(ctx, secret, clientpkg.MergeFrom(base))).To(Succeed())
			// Digests keep the token out of failure output.
			Consistently(func(g Gomega) {
				got := &corev1.Secret{}
				g.Expect(f.host.Get(ctx, key, got)).To(Succeed())
				g.Expect(sha256.Sum256(got.Data[kubeconfig.TokenSecretKey])).To(Equal(before), "metrics token was re-minted")
			}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutShort).Should(Succeed())
		})
	})
}

// UninstallSpec follows ScrapeSpec on a tenant with setOwner=false and
// sync.toHost.configMaps.all=true. Helm retains the namespace, so successful
// cleanup must come from the monitoring owner chain rather than namespace deletion.
func UninstallSpec(hostNamespace string) {
	It("garbage collects monitoring on uninstall while retaining synced objects with setOwner disabled", func(ctx context.Context) {
		f := currentFixture(ctx, "", hostNamespace)
		f.suffix = "uninstall"
		retained := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: f.name("retained-after"), Namespace: "default"}, Data: map[string]string{"keep": "yes"}}
		hostKey := clientpkg.ObjectKey{Namespace: hostNamespace, Name: translate.SingleNamespaceHostName(retained.Name, retained.Namespace, f.vciName)}
		var retainedUID string
		By("Checking that synced objects have no control-plane owner", func() {
			Expect(f.tenant.Create(ctx, retained)).To(Succeed())
			Eventually(func(g Gomega) {
				synced := &corev1.ConfigMap{}
				g.Expect(f.host.Get(ctx, hostKey, synced)).To(Succeed(), "ConfigMap must sync to host as %s", hostKey)
				g.Expect(synced.Data).To(Equal(retained.Data), "synced ConfigMap %s data", hostKey)
				g.Expect(synced.OwnerReferences).To(BeEmpty(), "synced ConfigMap %s must have no owner with setOwner disabled", hostKey)
				retainedUID = string(synced.UID)
			}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
		})
		By("Checking the Service to Secret to ServiceMonitor owner chain", func() {
			service := &corev1.Service{}
			secret := &corev1.Secret{}
			monitor := &unstructured.Unstructured{}
			monitor.SetGroupVersionKind(serviceMonitorListGVK.GroupVersion().WithKind("ServiceMonitor"))
			Expect(f.host.Get(ctx, clientpkg.ObjectKey{Namespace: hostNamespace, Name: f.vciName}, service)).To(Succeed())
			Expect(f.host.Get(ctx, clientpkg.ObjectKey{Namespace: hostNamespace, Name: "vc-" + f.vciName + "-metrics"}, secret)).To(Succeed())
			Expect(f.host.Get(ctx, clientpkg.ObjectKey{Namespace: hostNamespace, Name: "vc-" + f.vciName}, monitor)).To(Succeed())
			Expect(secret.OwnerReferences).To(ConsistOf(metav1.OwnerReference{APIVersion: "v1", Kind: "Service", Name: service.Name, UID: service.UID}))
			Expect(monitor.GetOwnerReferences()).To(ConsistOf(metav1.OwnerReference{APIVersion: "v1", Kind: "Secret", Name: secret.Name, UID: secret.UID}))
		})
		By("Uninstalling the Helm release without deleting its namespace", func() {
			_, err := setuphelm.Uninstall(setuphelm.WithClusterName(constants.GetHostClusterName()), setuphelm.WithHelmOptions(helm.WithName(f.vciName), helm.WithNamespace(hostNamespace)))(ctx)
			Expect(err).NotTo(HaveOccurred())
		})
		By("Waiting for monitoring garbage collection while synced data survives", func() {
			Eventually(func(g Gomega) {
				g.Expect(f.host.Get(ctx, clientpkg.ObjectKey{Name: hostNamespace}, &corev1.Namespace{})).To(Succeed(), "Helm must retain namespace %s", hostNamespace)
				g.Expect(kerrors.IsNotFound(f.host.Get(ctx, clientpkg.ObjectKey{Namespace: hostNamespace, Name: f.vciName}, &corev1.Service{}))).To(BeTrue(), "Helm must delete the owning Service")
				g.Expect(kerrors.IsNotFound(f.host.Get(ctx, clientpkg.ObjectKey{Namespace: hostNamespace, Name: "vc-" + f.vciName + "-metrics"}, &corev1.Secret{}))).To(BeTrue(), "metrics Secret must be garbage collected")
				monitor := &unstructured.Unstructured{}
				monitor.SetGroupVersionKind(serviceMonitorListGVK.GroupVersion().WithKind("ServiceMonitor"))
				g.Expect(kerrors.IsNotFound(f.host.Get(ctx, clientpkg.ObjectKey{Namespace: hostNamespace, Name: "vc-" + f.vciName}, monitor))).To(BeTrue(), "ServiceMonitor must be garbage collected")
				synced := &corev1.ConfigMap{}
				g.Expect(f.host.Get(ctx, hostKey, synced)).To(Succeed(), "synced ConfigMap %s must survive uninstall", hostKey)
				g.Expect(string(synced.UID)).To(Equal(retainedUID), "synced ConfigMap %s must not be recreated", hostKey)
				g.Expect(synced.Data).To(Equal(retained.Data), "synced ConfigMap %s data", hostKey)
			}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
			// Garbage collection may still be running once the Secret is gone,
			// so keep checking that it does not reach the synced ConfigMap.
			Consistently(func(g Gomega) {
				synced := &corev1.ConfigMap{}
				g.Expect(f.host.Get(ctx, hostKey, synced)).To(Succeed(), "synced ConfigMap %s must survive uninstall", hostKey)
				g.Expect(string(synced.UID)).To(Equal(retainedUID), "synced ConfigMap %s must not be recreated", hostKey)
			}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutShort).Should(Succeed())
		})
		// The suite normally retains namespaces for failed-spec diagnostics.
		// Once assertions succeed, remove the deliberately retained test data.
		DeferCleanup(func(ctx context.Context) {
			Expect(clientpkg.IgnoreNotFound(f.host.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: hostNamespace}}))).To(Succeed())
		})
	})
}
