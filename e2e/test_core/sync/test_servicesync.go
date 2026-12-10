package test_core

import (
	"context"
	"fmt"
	"sort"

	"github.com/loft-sh/e2e-framework/pkg/setup/cluster"
	"github.com/loft-sh/vcluster/e2e/constants"
	"github.com/loft-sh/vcluster/e2e/labels"
	"github.com/loft-sh/vcluster/pkg/util/random"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/utils/ptr"
)

// ServiceSyncSpec registers the spec.
func ServiceSyncSpec() {
	Describe("Service replication and sync",
		labels.Core,
		func() {
			var (
				hostClient        kubernetes.Interface
				vClusterClient    kubernetes.Interface
				vClusterName      string
				vClusterNamespace string
			)

			BeforeEach(func(ctx context.Context) context.Context {
				hostClient = cluster.KubeClientFrom(ctx, constants.GetHostClusterName())
				Expect(hostClient).NotTo(BeNil())
				vClusterClient = cluster.CurrentKubeClientFrom(ctx)
				Expect(vClusterClient).NotTo(BeNil())
				vClusterName = cluster.CurrentClusterNameFrom(ctx)
				vClusterNamespace = "vcluster-" + vClusterName
				return ctx
			})

			It("replicates service and endpoints from host namespace into vcluster", func(ctx context.Context) {
				// fromhost-svc/svc-test -> default/svc-test is configured in vcluster-servicesync.yaml;
				// these names are fixed to match that rule and cannot be randomized without updating the config.
				const (
					fromNS   = "fromhost-svc"
					fromName = "svc-test"
					toNS     = "default"
					toName   = "svc-test"
				)

				By("creating source namespace on host", func() {
					_, err := hostClient.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
						ObjectMeta: metav1.ObjectMeta{Name: fromNS},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})
				DeferCleanup(func(ctx context.Context) {
					err := hostClient.CoreV1().Namespaces().Delete(ctx, fromNS, metav1.DeleteOptions{})
					if kerrors.IsNotFound(err) {
						return
					}
					Expect(err).To(Succeed())
					Eventually(func(g Gomega) {
						_, err := hostClient.CoreV1().Namespaces().Get(ctx, fromNS, metav1.GetOptions{})
						g.Expect(kerrors.IsNotFound(err)).To(BeTrue())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				var fromService *corev1.Service
				By("creating source service on host", func() {
					var err error
					fromService, err = hostClient.CoreV1().Services(fromNS).Create(ctx, &corev1.Service{
						ObjectMeta: metav1.ObjectMeta{Name: fromName, Namespace: fromNS},
						Spec: corev1.ServiceSpec{
							Selector: map[string]string{"test": "test"},
							Ports: []corev1.ServicePort{
								{Name: "custom", Port: 8080, Protocol: corev1.ProtocolTCP},
							},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				var toService *corev1.Service
				By("waiting for the replicated service to appear in vcluster", func() {
					Eventually(func(g Gomega) {
						var err error
						toService, err = vClusterClient.CoreV1().Services(toNS).Get(ctx, toName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By("asserting the replicated service has correct ports", func() {
					Expect(toService.Spec.Ports).To(HaveLen(1))
					Expect(toService.Spec.Ports[0].Name).To(Equal("custom"))
					Expect(toService.Spec.Ports[0].Port).To(Equal(int32(8080)))
				})

				//nolint:staticcheck
				var toEndpoints *corev1.Endpoints
				By("waiting for the replicated endpoint to appear in vcluster", func() {
					Eventually(func(g Gomega) {
						var err error
						//nolint:staticcheck
						toEndpoints, err = vClusterClient.CoreV1().Endpoints(toNS).Get(ctx, toName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(toEndpoints.Subsets).To(HaveLen(1))
						g.Expect(toEndpoints.Subsets[0].Addresses).To(HaveLen(1))
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By("asserting endpoint IP equals source service ClusterIP", func() {
					Expect(toEndpoints.Subsets[0].Addresses[0].IP).To(Equal(fromService.Spec.ClusterIP))
				})

				By("deleting the source service on host", func() {
					Expect(hostClient.CoreV1().Services(fromNS).Delete(ctx, fromName, metav1.DeleteOptions{})).To(Succeed())
				})

				By("waiting for the replicated service to be removed from vcluster", func() {
					Eventually(func(g Gomega) {
						_, err := vClusterClient.CoreV1().Services(toNS).Get(ctx, toName, metav1.GetOptions{})
						g.Expect(kerrors.IsNotFound(err)).To(BeTrue(), "replicated service should be deleted after source is gone")
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By("waiting for the replicated endpoint to be removed from vcluster", func() {
					Eventually(func(g Gomega) {
						//nolint:staticcheck
						_, err := vClusterClient.CoreV1().Endpoints(toNS).Get(ctx, toName, metav1.GetOptions{})
						g.Expect(kerrors.IsNotFound(err)).To(BeTrue(), "replicated endpoint should be deleted after source is gone")
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})
			})

			It("maps service from vcluster namespace to host with translated selector", func(ctx context.Context) {
				// tohost-svc/svc-test -> svc-test is configured in vcluster-servicesync.yaml;
				// these names are fixed to match that rule and cannot be randomized without updating the config.
				const (
					fromNS   = "tohost-svc"
					fromName = "svc-test"
					toName   = "svc-test"
				)

				By("creating source namespace in vcluster", func() {
					_, err := vClusterClient.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
						ObjectMeta: metav1.ObjectMeta{Name: fromNS},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})
				DeferCleanup(func(ctx context.Context) {
					err := vClusterClient.CoreV1().Namespaces().Delete(ctx, fromNS, metav1.DeleteOptions{})
					if kerrors.IsNotFound(err) {
						return
					}
					Expect(err).To(Succeed())
					Eventually(func(g Gomega) {
						_, err := vClusterClient.CoreV1().Namespaces().Get(ctx, fromNS, metav1.GetOptions{})
						g.Expect(kerrors.IsNotFound(err)).To(BeTrue())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By("creating source service in vcluster", func() {
					_, err := vClusterClient.CoreV1().Services(fromNS).Create(ctx, &corev1.Service{
						ObjectMeta: metav1.ObjectMeta{Name: fromName, Namespace: fromNS},
						Spec: corev1.ServiceSpec{
							Selector: map[string]string{"test": "test"},
							Ports: []corev1.ServicePort{
								{Name: "custom", Port: 8080, Protocol: corev1.ProtocolTCP},
							},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				var toService *corev1.Service
				By("waiting for the mapped service to appear on host", func() {
					Eventually(func(g Gomega) {
						var err error
						toService, err = hostClient.CoreV1().Services(vClusterNamespace).Get(ctx, toName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By("asserting the mapped service has correct ports", func() {
					Expect(toService.Spec.Ports).To(HaveLen(1))
					Expect(toService.Spec.Ports[0].Name).To(Equal("custom"))
					Expect(toService.Spec.Ports[0].Port).To(Equal(int32(8080)))
				})

				By("asserting the mapped service selector is translated to host labels", func() {
					Expect(toService.Spec.Selector).To(HaveLen(3))
					Expect(toService.Spec.Selector[translate.NamespaceLabel]).To(Equal(fromNS))
					// vClusterName holds the actual vcluster name used at deploy time;
					// translate.VClusterName is only valid inside the vcluster process itself.
					Expect(toService.Spec.Selector[translate.MarkerLabel]).To(Equal(vClusterName))
					Expect(toService.Spec.Selector[translate.HostLabel("test")]).To(Equal("test"))
				})

				By("deleting the source service in vcluster", func() {
					Expect(vClusterClient.CoreV1().Services(fromNS).Delete(ctx, fromName, metav1.DeleteOptions{})).To(Succeed())
				})

				By("waiting for the mapped service to be removed from host", func() {
					Eventually(func(g Gomega) {
						_, err := hostClient.CoreV1().Services(vClusterNamespace).Get(ctx, toName, metav1.GetOptions{})
						g.Expect(kerrors.IsNotFound(err)).To(BeTrue(), "mapped service should be deleted after source is gone")
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})
			})

			It("syncs endpoints of headless service replicated from host into vcluster", func(ctx context.Context) {
				// fromhost-nginx/nginx -> default/nginx-fromhost is configured in vcluster-servicesync.yaml;
				// these names are fixed to match that rule and cannot be randomized without updating the config.
				const (
					fromNS   = "fromhost-nginx"
					fromName = "nginx"
					toNS     = "default"
					toName   = "nginx-fromhost"
				)
				var two int32 = 2
				var zero int32

				By("creating source namespace on host", func() {
					_, err := hostClient.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
						ObjectMeta: metav1.ObjectMeta{Name: fromNS},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})
				DeferCleanup(func(ctx context.Context) {
					err := hostClient.CoreV1().Namespaces().Delete(ctx, fromNS, metav1.DeleteOptions{})
					if kerrors.IsNotFound(err) {
						return
					}
					Expect(err).To(Succeed())
					Eventually(func(g Gomega) {
						_, err := hostClient.CoreV1().Namespaces().Get(ctx, fromNS, metav1.GetOptions{})
						g.Expect(kerrors.IsNotFound(err)).To(BeTrue())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By("creating an nginx deployment on host", func() {
					_, err := hostClient.AppsV1().Deployments(fromNS).Create(ctx, &appsv1.Deployment{
						ObjectMeta: metav1.ObjectMeta{Name: fromName, Namespace: fromNS},
						Spec: appsv1.DeploymentSpec{
							Replicas: &two,
							Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "nginx"}},
							Template: corev1.PodTemplateSpec{
								ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "nginx"}},
								Spec: corev1.PodSpec{
									Containers: []corev1.Container{{Name: "nginx", Image: "nginx"}},
								},
							},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				By("creating a headless service targeting the deployment on host", func() {
					_, err := hostClient.CoreV1().Services(fromNS).Create(ctx, &corev1.Service{
						ObjectMeta: metav1.ObjectMeta{Name: fromName, Namespace: fromNS},
						Spec: corev1.ServiceSpec{
							Selector:  map[string]string{"app": "nginx"},
							ClusterIP: corev1.ClusterIPNone,
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				By("waiting for the replicated service to appear in vcluster", func() {
					Eventually(func(g Gomega) {
						_, err := vClusterClient.CoreV1().Services(toNS).Get(ctx, toName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				//nolint:staticcheck
				var fromEPs, toEPs *corev1.Endpoints
				By(fmt.Sprintf("waiting for %d endpoints on both sides to be populated", two), func() {
					Eventually(func(g Gomega) {
						var err error
						//nolint:staticcheck
						fromEPs, err = hostClient.CoreV1().Endpoints(fromNS).Get(ctx, fromName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(fromEPs.Subsets).To(HaveLen(1))
						g.Expect(fromEPs.Subsets[0].Addresses).To(HaveLen(int(two)))
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutVeryLong).Should(Succeed())

					Eventually(func(g Gomega) {
						var err error
						//nolint:staticcheck
						toEPs, err = vClusterClient.CoreV1().Endpoints(toNS).Get(ctx, toName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(toEPs.Subsets).To(HaveLen(1))
						g.Expect(toEPs.Subsets[0].Addresses).To(HaveLen(int(two)))
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutVeryLong).Should(Succeed())
				})

				By("asserting endpoint IPs match between host and vcluster (order-independent)", func() {
					Expect(endpointIPs(fromEPs.Subsets[0].Addresses)).To(ConsistOf(endpointIPs(toEPs.Subsets[0].Addresses)))
				})

				By("scaling the deployment to 0", func() {
					Eventually(func(g Gomega) {
						dep, err := hostClient.AppsV1().Deployments(fromNS).Get(ctx, fromName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						dep.Spec.Replicas = &zero
						_, err = hostClient.AppsV1().Deployments(fromNS).Update(ctx, dep, metav1.UpdateOptions{})
						g.Expect(err).To(Succeed())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
				})

				By("waiting for host endpoints to be cleared", func() {
					Eventually(func(g Gomega) {
						//nolint:staticcheck
						ep, err := hostClient.CoreV1().Endpoints(fromNS).Get(ctx, fromName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(ep.Subsets).To(BeNil())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By("waiting for vcluster endpoints to also be cleared", func() {
					Eventually(func(g Gomega) {
						//nolint:staticcheck
						ep, err := vClusterClient.CoreV1().Endpoints(toNS).Get(ctx, toName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(ep.Subsets).To(BeNil())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By(fmt.Sprintf("scaling the deployment back to %d", two), func() {
					Eventually(func(g Gomega) {
						dep, err := hostClient.AppsV1().Deployments(fromNS).Get(ctx, fromName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						dep.Spec.Replicas = &two
						_, err = hostClient.AppsV1().Deployments(fromNS).Update(ctx, dep, metav1.UpdateOptions{})
						g.Expect(err).To(Succeed())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
				})

				By(fmt.Sprintf("waiting for %d endpoints to be repopulated on both sides", two), func() {
					Eventually(func(g Gomega) {
						var err error
						//nolint:staticcheck
						fromEPs, err = hostClient.CoreV1().Endpoints(fromNS).Get(ctx, fromName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(fromEPs.Subsets).To(HaveLen(1))
						g.Expect(fromEPs.Subsets[0].Addresses).To(HaveLen(int(two)))
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutVeryLong).Should(Succeed())

					Eventually(func(g Gomega) {
						var err error
						//nolint:staticcheck
						toEPs, err = vClusterClient.CoreV1().Endpoints(toNS).Get(ctx, toName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(toEPs.Subsets).To(HaveLen(1))
						g.Expect(toEPs.Subsets[0].Addresses).To(HaveLen(int(two)))
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutVeryLong).Should(Succeed())
				})

				By("asserting endpoint IPs still match after scale-up", func() {
					Expect(endpointIPs(fromEPs.Subsets[0].Addresses)).To(ConsistOf(endpointIPs(toEPs.Subsets[0].Addresses)))
				})
			})

			It("syncs endpoints of headless service mapped from vcluster to host", func(ctx context.Context) {
				// tohost-nginx/nginx -> nginx-tohost is configured in vcluster-servicesync.yaml;
				// these names are fixed to match that rule and cannot be randomized without updating the config.
				const (
					fromNS   = "tohost-nginx"
					fromName = "nginx"
					toName   = "nginx-tohost"
				)
				var two int32 = 2
				var zero int32

				By("creating source namespace in vcluster", func() {
					_, err := vClusterClient.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
						ObjectMeta: metav1.ObjectMeta{Name: fromNS},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})
				DeferCleanup(func(ctx context.Context) {
					err := vClusterClient.CoreV1().Namespaces().Delete(ctx, fromNS, metav1.DeleteOptions{})
					if kerrors.IsNotFound(err) {
						return
					}
					Expect(err).To(Succeed())
					Eventually(func(g Gomega) {
						_, err := vClusterClient.CoreV1().Namespaces().Get(ctx, fromNS, metav1.GetOptions{})
						g.Expect(kerrors.IsNotFound(err)).To(BeTrue())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By("creating an nginx deployment in vcluster", func() {
					_, err := vClusterClient.AppsV1().Deployments(fromNS).Create(ctx, &appsv1.Deployment{
						ObjectMeta: metav1.ObjectMeta{Name: fromName, Namespace: fromNS},
						Spec: appsv1.DeploymentSpec{
							Replicas: &two,
							Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "nginx"}},
							Template: corev1.PodTemplateSpec{
								ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "nginx"}},
								Spec: corev1.PodSpec{
									Containers: []corev1.Container{{Name: "nginx", Image: "nginx"}},
								},
							},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				By("creating a headless service targeting the deployment in vcluster", func() {
					_, err := vClusterClient.CoreV1().Services(fromNS).Create(ctx, &corev1.Service{
						ObjectMeta: metav1.ObjectMeta{Name: fromName, Namespace: fromNS},
						Spec: corev1.ServiceSpec{
							Selector:  map[string]string{"app": "nginx"},
							ClusterIP: corev1.ClusterIPNone,
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				By("waiting for the mapped service to appear on host", func() {
					Eventually(func(g Gomega) {
						_, err := hostClient.CoreV1().Services(vClusterNamespace).Get(ctx, toName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				//nolint:staticcheck
				var fromEPs, toEPs *corev1.Endpoints
				By(fmt.Sprintf("waiting for %d endpoints on both sides to be populated", two), func() {
					Eventually(func(g Gomega) {
						var err error
						//nolint:staticcheck
						fromEPs, err = vClusterClient.CoreV1().Endpoints(fromNS).Get(ctx, fromName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(fromEPs.Subsets).To(HaveLen(1))
						g.Expect(fromEPs.Subsets[0].Addresses).To(HaveLen(int(two)))
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutVeryLong).Should(Succeed())

					Eventually(func(g Gomega) {
						var err error
						//nolint:staticcheck
						toEPs, err = hostClient.CoreV1().Endpoints(vClusterNamespace).Get(ctx, toName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(toEPs.Subsets).To(HaveLen(1))
						g.Expect(toEPs.Subsets[0].Addresses).To(HaveLen(int(two)))
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutVeryLong).Should(Succeed())
				})

				By("asserting endpoint IPs match between vcluster and host (order-independent)", func() {
					Expect(endpointIPs(fromEPs.Subsets[0].Addresses)).To(ConsistOf(endpointIPs(toEPs.Subsets[0].Addresses)))
				})

				By("scaling the deployment to 0", func() {
					Eventually(func(g Gomega) {
						dep, err := vClusterClient.AppsV1().Deployments(fromNS).Get(ctx, fromName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						dep.Spec.Replicas = &zero
						_, err = vClusterClient.AppsV1().Deployments(fromNS).Update(ctx, dep, metav1.UpdateOptions{})
						g.Expect(err).To(Succeed())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
				})

				By("waiting for vcluster endpoints to be cleared", func() {
					Eventually(func(g Gomega) {
						//nolint:staticcheck
						ep, err := vClusterClient.CoreV1().Endpoints(fromNS).Get(ctx, fromName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(ep.Subsets).To(BeNil())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By("waiting for host endpoints to also be cleared", func() {
					Eventually(func(g Gomega) {
						//nolint:staticcheck
						ep, err := hostClient.CoreV1().Endpoints(vClusterNamespace).Get(ctx, toName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(ep.Subsets).To(BeNil())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By(fmt.Sprintf("scaling the deployment back to %d", two), func() {
					Eventually(func(g Gomega) {
						dep, err := vClusterClient.AppsV1().Deployments(fromNS).Get(ctx, fromName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						dep.Spec.Replicas = &two
						_, err = vClusterClient.AppsV1().Deployments(fromNS).Update(ctx, dep, metav1.UpdateOptions{})
						g.Expect(err).To(Succeed())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
				})

				By(fmt.Sprintf("waiting for %d endpoints to be repopulated on both sides", two), func() {
					Eventually(func(g Gomega) {
						var err error
						//nolint:staticcheck
						fromEPs, err = vClusterClient.CoreV1().Endpoints(fromNS).Get(ctx, fromName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(fromEPs.Subsets).To(HaveLen(1))
						g.Expect(fromEPs.Subsets[0].Addresses).To(HaveLen(int(two)))
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutVeryLong).Should(Succeed())

					Eventually(func(g Gomega) {
						var err error
						//nolint:staticcheck
						toEPs, err = hostClient.CoreV1().Endpoints(vClusterNamespace).Get(ctx, toName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(toEPs.Subsets).To(HaveLen(1))
						g.Expect(toEPs.Subsets[0].Addresses).To(HaveLen(int(two)))
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutVeryLong).Should(Succeed())
				})

				By("asserting endpoint IPs still match after scale-up", func() {
					Expect(endpointIPs(fromEPs.Subsets[0].Addresses)).To(ConsistOf(endpointIPs(toEPs.Subsets[0].Addresses)))
				})
			})

			It("syncs Service, Endpoints, and EndpointSlice to host when Endpoint is created before Service", func(ctx context.Context) {
				svcNS := "default"
				svcName := "test-svc-sync-" + random.String(6)
				translatedName := translate.SingleNamespaceHostName(svcName, svcNS, vClusterName)

				By("creating Endpoint in vcluster before the Service exists", func() {
					//nolint:staticcheck
					_, err := vClusterClient.CoreV1().Endpoints(svcNS).Create(ctx, &corev1.Endpoints{
						ObjectMeta: metav1.ObjectMeta{Name: svcName, Namespace: svcNS},
						//nolint:staticcheck
						Subsets: []corev1.EndpointSubset{
							{
								Addresses: []corev1.EndpointAddress{{IP: "1.1.1.1"}},
								Ports:     []corev1.EndpointPort{{Port: 5000}},
							},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})
				DeferCleanup(func(ctx context.Context) {
					//nolint:staticcheck
					err := vClusterClient.CoreV1().Endpoints(svcNS).Delete(ctx, svcName, metav1.DeleteOptions{})
					if kerrors.IsNotFound(err) {
						return
					}
					Expect(err).To(Succeed())
				})

				By("creating headless Service in vcluster", func() {
					_, err := vClusterClient.CoreV1().Services(svcNS).Create(ctx, &corev1.Service{
						ObjectMeta: metav1.ObjectMeta{Name: svcName, Namespace: svcNS},
						Spec: corev1.ServiceSpec{
							ClusterIP: corev1.ClusterIPNone,
							Ports: []corev1.ServicePort{
								{Name: "custom-port", Port: 8080, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt(5000)},
							},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})
				DeferCleanup(func(ctx context.Context) {
					err := vClusterClient.CoreV1().Services(svcNS).Delete(ctx, svcName, metav1.DeleteOptions{})
					if kerrors.IsNotFound(err) {
						return
					}
					Expect(err).To(Succeed())
				})

				By("waiting for Service to appear on host with correct ports", func() {
					Eventually(func(g Gomega) {
						hostSvc, err := hostClient.CoreV1().Services(vClusterNamespace).Get(ctx, translatedName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(hostSvc.Spec.Ports).To(HaveLen(1))
						g.Expect(hostSvc.Spec.Ports[0].Name).To(Equal("custom-port"))
						g.Expect(hostSvc.Spec.Ports[0].Port).To(Equal(int32(8080)))
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By("waiting for Endpoint to appear on host with correct address and port", func() {
					Eventually(func(g Gomega) {
						//nolint:staticcheck
						hostEP, err := hostClient.CoreV1().Endpoints(vClusterNamespace).Get(ctx, translatedName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(hostEP.Subsets).To(HaveLen(1))
						g.Expect(hostEP.Subsets[0].Addresses).To(HaveLen(1))
						g.Expect(hostEP.Subsets[0].Addresses[0].IP).To(Equal("1.1.1.1"))
						g.Expect(hostEP.Subsets[0].Ports).To(HaveLen(1))
						g.Expect(hostEP.Subsets[0].Ports[0].Port).To(Equal(int32(5000)))
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By("waiting for EndpointSlice to appear on host with correct content", func() {
					Eventually(func(g Gomega) {
						slices, err := hostClient.DiscoveryV1().EndpointSlices(vClusterNamespace).List(ctx, metav1.ListOptions{
							LabelSelector: fmt.Sprintf("kubernetes.io/service-name=%s", translatedName),
						})
						g.Expect(err).To(Succeed())
						g.Expect(slices.Items).To(HaveLen(1))
						g.Expect(slices.Items[0].Endpoints).NotTo(BeEmpty())
						g.Expect(slices.Items[0].Endpoints[0].Addresses).To(ConsistOf("1.1.1.1"))
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By("deleting Service in vcluster and verifying host resources are cleaned up", func() {
					Expect(vClusterClient.CoreV1().Services(svcNS).Delete(ctx, svcName, metav1.DeleteOptions{})).To(Succeed())

					Eventually(func(g Gomega) {
						_, err := hostClient.CoreV1().Services(vClusterNamespace).Get(ctx, translatedName, metav1.GetOptions{})
						g.Expect(kerrors.IsNotFound(err)).To(BeTrue(), "host service should be deleted")
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())

					Eventually(func(g Gomega) {
						//nolint:staticcheck
						_, err := hostClient.CoreV1().Endpoints(vClusterNamespace).Get(ctx, translatedName, metav1.GetOptions{})
						g.Expect(kerrors.IsNotFound(err)).To(BeTrue(), "host endpoint should be deleted")
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())

					Eventually(func(g Gomega) {
						slices, err := hostClient.DiscoveryV1().EndpointSlices(vClusterNamespace).List(ctx, metav1.ListOptions{
							LabelSelector: fmt.Sprintf("kubernetes.io/service-name=%s", translatedName),
						})
						g.Expect(err).To(Succeed())
						g.Expect(slices.Items).To(BeEmpty(), "host EndpointSlice should be deleted")
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})
			})

			It("keeps the host EndpointSlice service-name label translated when the tenant relabels the slice", func(ctx context.Context) {
				// GHSA-3j6c-xf77-p979: a tenant must not be able to point its host EndpointSlice at an arbitrary host
				// Service by changing the service-name label after the slice was created.
				ns := "default"
				suffix := random.String(6)
				firstSvc := "eps-relabel-first-" + suffix
				secondSvc := "eps-relabel-second-" + suffix
				missingSvc := "eps-relabel-missing-" + suffix
				sliceName := "eps-relabel-" + suffix
				hostSliceName := translate.SingleNamespaceHostName(sliceName, ns, vClusterName)

				for _, name := range []string{firstSvc, secondSvc} {
					By("creating selectorless Service "+name+" in vcluster", func() {
						_, err := vClusterClient.CoreV1().Services(ns).Create(ctx, &corev1.Service{
							ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
							Spec: corev1.ServiceSpec{
								Ports: []corev1.ServicePort{{Name: "http", Port: 80, Protocol: corev1.ProtocolTCP}},
							},
						}, metav1.CreateOptions{})
						Expect(err).To(Succeed())
					})
					DeferCleanup(func(ctx context.Context) {
						err := vClusterClient.CoreV1().Services(ns).Delete(ctx, name, metav1.DeleteOptions{})
						if kerrors.IsNotFound(err) {
							return
						}
						Expect(err).To(Succeed())
					})
				}

				By("creating a tenant EndpointSlice for the first Service", func() {
					_, err := vClusterClient.DiscoveryV1().EndpointSlices(ns).Create(ctx, &discoveryv1.EndpointSlice{
						ObjectMeta: metav1.ObjectMeta{
							Name:      sliceName,
							Namespace: ns,
							Labels:    map[string]string{translate.K8sServiceNameLabel: firstSvc},
						},
						AddressType: discoveryv1.AddressTypeIPv4,
						Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{"1.1.1.1"}}},
						Ports:       []discoveryv1.EndpointPort{{Name: ptr.To("http"), Port: ptr.To(int32(80))}},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})
				DeferCleanup(func(ctx context.Context) {
					err := vClusterClient.DiscoveryV1().EndpointSlices(ns).Delete(ctx, sliceName, metav1.DeleteOptions{})
					if kerrors.IsNotFound(err) {
						return
					}
					Expect(err).To(Succeed())
				})

				expectHostServiceNameLabel(ctx, hostClient, vClusterNamespace, hostSliceName,
					translate.SingleNamespaceHostName(firstSvc, ns, vClusterName), firstSvc)

				By("relabelling the tenant EndpointSlice to the second Service", func() {
					Eventually(func(g Gomega) {
						slice, err := vClusterClient.DiscoveryV1().EndpointSlices(ns).Get(ctx, sliceName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						slice.Labels[translate.K8sServiceNameLabel] = secondSvc
						_, err = vClusterClient.DiscoveryV1().EndpointSlices(ns).Update(ctx, slice, metav1.UpdateOptions{})
						g.Expect(err).To(Succeed())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
				})

				expectHostServiceNameLabel(ctx, hostClient, vClusterNamespace, hostSliceName,
					translate.SingleNamespaceHostName(secondSvc, ns, vClusterName), secondSvc)

				By("relabelling the tenant EndpointSlice to a Service that does not exist", func() {
					Eventually(func(g Gomega) {
						slice, err := vClusterClient.DiscoveryV1().EndpointSlices(ns).Get(ctx, sliceName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						slice.Labels[translate.K8sServiceNameLabel] = missingSvc
						_, err = vClusterClient.DiscoveryV1().EndpointSlices(ns).Update(ctx, slice, metav1.UpdateOptions{})
						g.Expect(err).To(Succeed())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
				})

				// the slice is no longer synced, so its host copy must not stay attached to the last host Service
				By("waiting for the host EndpointSlice to be deleted", func() {
					Eventually(func(g Gomega) {
						_, err := hostClient.DiscoveryV1().EndpointSlices(vClusterNamespace).Get(ctx, hostSliceName, metav1.GetOptions{})
						g.Expect(kerrors.IsNotFound(err)).To(BeTrue(), "host EndpointSlice %s should be deleted, err: %v", hostSliceName, err)
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})
			})

			It("deletes the host EndpointSlice when the tenant deletes the Service it is labelled with", func(ctx context.Context) {
				// a host Service created later under the same name must not pick up the tenant's endpoints
				ns := "default"
				suffix := random.String(6)
				svcName := "eps-svc-delete-" + suffix
				sliceName := "eps-svc-delete-" + suffix
				hostSliceName := translate.SingleNamespaceHostName(sliceName, ns, vClusterName)

				By("creating a selectorless Service in vcluster", func() {
					_, err := vClusterClient.CoreV1().Services(ns).Create(ctx, &corev1.Service{
						ObjectMeta: metav1.ObjectMeta{Name: svcName, Namespace: ns},
						Spec: corev1.ServiceSpec{
							Ports: []corev1.ServicePort{{Name: "http", Port: 80, Protocol: corev1.ProtocolTCP}},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})
				DeferCleanup(func(ctx context.Context) {
					err := vClusterClient.CoreV1().Services(ns).Delete(ctx, svcName, metav1.DeleteOptions{})
					if kerrors.IsNotFound(err) {
						return
					}
					Expect(err).To(Succeed())
				})

				By("creating a tenant EndpointSlice for the Service", func() {
					_, err := vClusterClient.DiscoveryV1().EndpointSlices(ns).Create(ctx, &discoveryv1.EndpointSlice{
						ObjectMeta: metav1.ObjectMeta{
							Name:      sliceName,
							Namespace: ns,
							Labels:    map[string]string{translate.K8sServiceNameLabel: svcName},
						},
						AddressType: discoveryv1.AddressTypeIPv4,
						Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{"1.1.1.1"}}},
						Ports:       []discoveryv1.EndpointPort{{Name: ptr.To("http"), Port: ptr.To(int32(80))}},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})
				DeferCleanup(func(ctx context.Context) {
					err := vClusterClient.DiscoveryV1().EndpointSlices(ns).Delete(ctx, sliceName, metav1.DeleteOptions{})
					if kerrors.IsNotFound(err) {
						return
					}
					Expect(err).To(Succeed())
				})

				expectHostServiceNameLabel(ctx, hostClient, vClusterNamespace, hostSliceName,
					translate.SingleNamespaceHostName(svcName, ns, vClusterName), svcName)

				By("deleting the Service in vcluster", func() {
					Expect(vClusterClient.CoreV1().Services(ns).Delete(ctx, svcName, metav1.DeleteOptions{})).To(Succeed())
				})

				// the tenant EndpointSlice itself is not changed, so only the Service watch reconciles it
				By("waiting for the host EndpointSlice to be deleted", func() {
					Eventually(func(g Gomega) {
						_, err := hostClient.DiscoveryV1().EndpointSlices(vClusterNamespace).Get(ctx, hostSliceName, metav1.GetOptions{})
						g.Expect(kerrors.IsNotFound(err)).To(BeTrue(), "host EndpointSlice %s should be deleted, err: %v", hostSliceName, err)
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})
			})

			It("does not attach a tenant EndpointSlice labelled with the kubernetes service to the vCluster service", func(ctx context.Context) {
				// the services mapper maps default/kubernetes to the vCluster's own host service, so a tenant slice
				// pointing at it must not carry a service-name label on the host, or the host routes its traffic there
				ns := "default"
				sliceName := "eps-kubernetes-" + random.String(6)
				hostSliceName := translate.SingleNamespaceHostName(sliceName, ns, vClusterName)

				By("creating a tenant EndpointSlice for the kubernetes service", func() {
					_, err := vClusterClient.DiscoveryV1().EndpointSlices(ns).Create(ctx, &discoveryv1.EndpointSlice{
						ObjectMeta: metav1.ObjectMeta{
							Name:      sliceName,
							Namespace: ns,
							Labels:    map[string]string{translate.K8sServiceNameLabel: "kubernetes"},
						},
						AddressType: discoveryv1.AddressTypeIPv4,
						Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{"1.1.1.1"}}},
						Ports:       []discoveryv1.EndpointPort{{Name: ptr.To("https"), Port: ptr.To(int32(443))}},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})
				DeferCleanup(func(ctx context.Context) {
					err := vClusterClient.DiscoveryV1().EndpointSlices(ns).Delete(ctx, sliceName, metav1.DeleteOptions{})
					if kerrors.IsNotFound(err) {
						return
					}
					Expect(err).To(Succeed())
				})

				By("waiting for the host EndpointSlice and checking that it has no service-name label", func() {
					Eventually(func(g Gomega) {
						slice, err := hostClient.DiscoveryV1().EndpointSlices(vClusterNamespace).Get(ctx, hostSliceName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						if slice.Labels[translate.K8sServiceNameLabel] == vClusterName {
							StopTrying(fmt.Sprintf("host EndpointSlice %s is attached to the vCluster service %s", hostSliceName, vClusterName)).Now()
						}
						g.Expect(slice.Labels).NotTo(HaveKey(translate.K8sServiceNameLabel))
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By("checking that the host EndpointSlice stays without a service-name label", func() {
					Consistently(func(g Gomega) {
						slice, err := hostClient.DiscoveryV1().EndpointSlices(vClusterNamespace).Get(ctx, hostSliceName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(slice.Labels).NotTo(HaveKey(translate.K8sServiceNameLabel), "host EndpointSlice %s labels: %v", hostSliceName, slice.Labels)
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutShort).Should(Succeed())
				})
			})

			// -----------------------------------------------------------------------
			// Stale replicated service cleanup on vcluster start
			// -----------------------------------------------------------------------
			It("removes previously-replicated service not present in replication config on startup", func(ctx context.Context) {
				// The service "test-replicated-service-cleanup" is pre-deployed in the vcluster's
				// "default" namespace via experimental.deploy.vcluster.manifests in vcluster-servicesync.yaml.
				// It carries the "vcluster.loft.sh/controlled-by: vcluster" label but is NOT listed in
				// networking.replicateServices.fromHost, so vcluster should delete it on startup.

				By("confirming the stale service is removed from vcluster default namespace", func() {
					Eventually(func(g Gomega) {
						_, err := vClusterClient.CoreV1().Services("default").Get(ctx, "test-replicated-service-cleanup", metav1.GetOptions{})
						g.Expect(kerrors.IsNotFound(err)).To(BeTrue(), "stale replicated service should have been cleaned up")
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})
			})
		})
}

// expectHostServiceNameLabel waits until the service-name label of the host EndpointSlice equals the translated
// host Service name, and fails at once if the label ever holds the tenant's raw Service name.
func expectHostServiceNameLabel(ctx context.Context, hostClient kubernetes.Interface, hostNamespace, hostSliceName, want, raw string) {
	GinkgoHelper()
	By(fmt.Sprintf("waiting for host EndpointSlice %s to be labelled with host Service %s", hostSliceName, want), func() {
		Eventually(func(g Gomega) {
			slice, err := hostClient.DiscoveryV1().EndpointSlices(hostNamespace).Get(ctx, hostSliceName, metav1.GetOptions{})
			g.Expect(err).To(Succeed())
			got := slice.Labels[translate.K8sServiceNameLabel]
			if got == raw {
				StopTrying(fmt.Sprintf("host EndpointSlice %s carries the raw tenant Service name %q", hostSliceName, raw)).Now()
			}
			g.Expect(got).To(Equal(want))
		}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
	})
}

// endpointIPs extracts IP addresses from a slice of EndpointAddresses.
func endpointIPs(addrs []corev1.EndpointAddress) []string {
	GinkgoHelper()
	ips := make([]string, 0, len(addrs))
	for _, a := range addrs {
		ips = append(ips, a.IP)
	}
	sort.Strings(ips)
	return ips
}
