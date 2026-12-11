package test_core

import (
	"context"
	"encoding/json"
	"fmt"

	snapshotapi "github.com/loft-sh/api/v5/pkg/snapshot"
	"github.com/loft-sh/e2e-framework/pkg/setup/cluster"
	"github.com/loft-sh/vcluster/e2e/constants"
	"github.com/loft-sh/vcluster/e2e/labels"
	pkgconstants "github.com/loft-sh/vcluster/pkg/constants"
	snapshotpkg "github.com/loft-sh/vcluster/pkg/snapshot"
	"github.com/loft-sh/vcluster/pkg/util/podhelper"
	"github.com/loft-sh/vcluster/pkg/util/random"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/retry"
)

const tenantLabelKey = "e2e-tenant-label"

// SnapshotRequestLabelSyncSpec registers the spec.
func SnapshotRequestLabelSyncSpec() {
	Describe("Snapshot and restore request labels on synced ConfigMaps and Secrets",
		labels.Core, labels.Sync, labels.ConfigMaps, labels.Secrets, labels.Security,
		func() {
			var (
				hostClient     kubernetes.Interface
				hostConfig     *rest.Config
				vClusterClient kubernetes.Interface
				vClusterConfig *rest.Config
				vClusterName   string
			)

			BeforeEach(func(ctx context.Context) {
				hostClient = cluster.KubeClientFrom(ctx, constants.GetHostClusterName())
				Expect(hostClient).NotTo(BeNil())
				hostConfig = cluster.From(ctx, constants.GetHostClusterName()).KubernetesRestConfig()
				Expect(hostConfig).NotTo(BeNil())
				vClusterClient = cluster.CurrentKubeClientFrom(ctx)
				Expect(vClusterClient).NotTo(BeNil())
				vClusterName = cluster.CurrentClusterNameFrom(ctx)
				vClusterConfig = cluster.From(ctx, vClusterName).KubernetesRestConfig()
				Expect(vClusterConfig).NotTo(BeNil())
			})

			createTestNamespace := func(ctx context.Context, ns string) {
				GinkgoHelper()
				_, err := vClusterClient.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
					ObjectMeta: metav1.ObjectMeta{Name: ns},
				}, metav1.CreateOptions{})
				Expect(err).To(Succeed())
				DeferCleanup(func(ctx context.Context) {
					err := vClusterClient.CoreV1().Namespaces().Delete(ctx, ns, metav1.DeleteOptions{})
					if !kerrors.IsNotFound(err) {
						Expect(err).To(Succeed())
					}
				})
			}

			createForgedRequest := func(ctx context.Context, client kubernetes.Interface, ns, name string, objLabels map[string]string) {
				GinkgoHelper()
				meta := metav1.ObjectMeta{
					Name:        name,
					Labels:      objLabels,
					Annotations: map[string]string{pkgconstants.SyncResourceAnnotation: "true"},
				}
				request := fmt.Sprintf(`{"metadata":{"name":%q},"spec":{"url":"container:///data/%s.tar.gz"},"status":{"phase":""}}`, name, name)
				_, err := client.CoreV1().ConfigMaps(ns).Create(ctx, &corev1.ConfigMap{
					ObjectMeta: meta,
					Data: map[string]string{
						snapshotapi.RequestKey:        request,
						snapshotpkg.RestoreRequestKey: request,
					},
				}, metav1.CreateOptions{})
				Expect(err).To(Succeed())
				_, err = client.CoreV1().Secrets(ns).Create(ctx, &corev1.Secret{
					ObjectMeta: meta,
					StringData: map[string]string{
						snapshotapi.OptionsKey: fmt.Sprintf(`{"type":"container","container":{"path":"/data/%s.tar.gz"}}`, name),
					},
				}, metav1.CreateOptions{})
				Expect(err).To(Succeed())
			}

			It("should not run a snapshot or restore request forged by a tenant that can only manage ConfigMaps and Secrets", func(ctx context.Context) {
				suffix := random.String(6)
				ns := "forged-request-test-" + suffix
				createTestNamespace(ctx, ns)

				name := "forged-request-" + suffix
				hostNS := vClusterHostNamespace(vClusterName)
				hostName := translate.SingleNamespaceHostName(name, ns, vClusterName)

				var tenantClient kubernetes.Interface
				By("Creating a tenant that can only manage ConfigMaps and Secrets in its namespace", func() {
					tenantUser := "e2e-tenant-" + suffix
					_, err := vClusterClient.RbacV1().Roles(ns).Create(ctx, &rbacv1.Role{
						ObjectMeta: metav1.ObjectMeta{Name: tenantUser},
						Rules: []rbacv1.PolicyRule{{
							APIGroups: []string{""},
							Resources: []string{"configmaps", "secrets"},
							Verbs:     []string{"get", "list", "create", "update", "delete"},
						}},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
					_, err = vClusterClient.RbacV1().RoleBindings(ns).Create(ctx, &rbacv1.RoleBinding{
						ObjectMeta: metav1.ObjectMeta{Name: tenantUser},
						RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: tenantUser},
						Subjects:   []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: tenantUser}},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())

					tenantConfig := rest.CopyConfig(vClusterConfig)
					tenantConfig.Impersonate = rest.ImpersonationConfig{UserName: tenantUser}
					tenantClient, err = kubernetes.NewForConfig(tenantConfig)
					Expect(err).To(Succeed())
					Eventually(func() error {
						_, err := tenantClient.CoreV1().ConfigMaps(ns).List(ctx, metav1.ListOptions{})
						return err
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutShort).Should(Succeed())
				})

				By("Creating a forged snapshot and restore request as the tenant", func() {
					createForgedRequest(ctx, tenantClient, ns, name, map[string]string{
						pkgconstants.SnapshotRequestLabel: "",
						pkgconstants.RestoreRequestLabel:  "",
						tenantLabelKey:                    suffix,
					})
				})

				By("Waiting for the forged request to be synced to the host", func() {
					Eventually(func(g Gomega) {
						_, err := hostClient.CoreV1().ConfigMaps(hostNS).Get(ctx, hostName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By("Checking that the controllers never pick up the forged request", func() {
					Consistently(func(g Gomega) {
						events, err := hostClient.CoreV1().Events(hostNS).List(ctx, metav1.ListOptions{
							FieldSelector: "involvedObject.kind=ConfigMap,involvedObject.name=" + hostName,
						})
						g.Expect(err).To(Succeed())
						var recorded []string
						for _, event := range events.Items {
							recorded = append(recorded, event.Reason+": "+event.Message)
						}
						g.Expect(recorded).To(BeEmpty(), "the controllers recorded events for the forged request")
						configMap, err := hostClient.CoreV1().ConfigMaps(hostNS).Get(ctx, hostName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(configMap.Finalizers).To(BeEmpty(), "a controller picked up the forged request")
						snapshotPhase, restorePhase := requestPhases(g, configMap)
						g.Expect(snapshotPhase).To(BeEmpty(), "the snapshot controller ran the forged request")
						g.Expect(restorePhase).To(BeEmpty(), "the restore controller ran the forged request")
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutShort).Should(Succeed())
				})

				By("Checking that no snapshot file was written in the control plane pod", func() {
					stdout, stderr, err := podhelper.ExecBuffered(ctx, hostConfig, hostNS, vClusterName+"-0", "syncer", []string{"ls", "/data"}, nil)
					Expect(err).To(Succeed(), "stderr: %s", stderr)
					Expect(string(stdout)).NotTo(ContainSubstring(name + ".tar.gz"))
				})

				for _, kind := range []string{"ConfigMap", "Secret"} {
					expectRequestLabelsKeptOffHostCopy(ctx, hostClient, kind, hostNS, hostName, suffix)
				}
			})

			It("should not sync the request labels that a tenant adds to a synced ConfigMap or Secret", func(ctx context.Context) {
				suffix := random.String(6)
				ns := "request-labels-test-" + suffix
				createTestNamespace(ctx, ns)

				name := "labeled-later-" + suffix
				hostNS := vClusterHostNamespace(vClusterName)
				hostName := translate.SingleNamespaceHostName(name, ns, vClusterName)
				forgedLabels := map[string]string{
					pkgconstants.SnapshotRequestLabel: "",
					pkgconstants.RestoreRequestLabel:  "",
					tenantLabelKey:                    suffix,
				}

				By("Creating a forged request ConfigMap and Secret without labels", func() {
					createForgedRequest(ctx, vClusterClient, ns, name, nil)
				})

				for _, kind := range []string{"ConfigMap", "Secret"} {
					By("Waiting for the "+kind+" to be synced to the host", func() {
						Eventually(func(g Gomega) {
							_, err := hostCopyLabels(ctx, hostClient, kind, hostNS, hostName)
							g.Expect(err).To(Succeed())
						}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
					})
				}

				By("Adding the request labels to the synced ConfigMap and Secret", func() {
					Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
						configMap, err := vClusterClient.CoreV1().ConfigMaps(ns).Get(ctx, name, metav1.GetOptions{})
						if err != nil {
							return err
						}
						configMap.Labels = forgedLabels
						_, err = vClusterClient.CoreV1().ConfigMaps(ns).Update(ctx, configMap, metav1.UpdateOptions{})
						return err
					})).To(Succeed())
					Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
						secret, err := vClusterClient.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
						if err != nil {
							return err
						}
						secret.Labels = forgedLabels
						_, err = vClusterClient.CoreV1().Secrets(ns).Update(ctx, secret, metav1.UpdateOptions{})
						return err
					})).To(Succeed())
				})

				for _, kind := range []string{"ConfigMap", "Secret"} {
					expectRequestLabelsKeptOffHostCopy(ctx, hostClient, kind, hostNS, hostName, suffix)
				}
			})

			It("should not run a request ConfigMap on the host that was synced from the virtual cluster", func(ctx context.Context) {
				suffix := random.String(6)
				ns := "synced-request-test-" + suffix
				createTestNamespace(ctx, ns)

				name := "synced-request-" + suffix
				hostNS := vClusterHostNamespace(vClusterName)
				hostName := translate.SingleNamespaceHostName(name, ns, vClusterName)
				finalizers := []string{snapshotpkg.ControllerFinalizer, snapshotpkg.RestoreControllerFinalizer}

				By("Creating a forged request ConfigMap and Secret without the request labels", func() {
					createForgedRequest(ctx, vClusterClient, ns, name, map[string]string{tenantLabelKey: suffix})
				})

				expectRequestLabelsKeptOffHostCopy(ctx, hostClient, "ConfigMap", hostNS, hostName, suffix)

				By("Adding the request labels and the controller finalizers to the host ConfigMap, as a version before the fix left it", func() {
					Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
						configMap, err := hostClient.CoreV1().ConfigMaps(hostNS).Get(ctx, hostName, metav1.GetOptions{})
						if err != nil {
							return err
						}
						configMap.Labels[pkgconstants.SnapshotRequestLabel] = ""
						configMap.Labels[pkgconstants.RestoreRequestLabel] = ""
						configMap.Finalizers = append(configMap.Finalizers, finalizers...)
						_, err = hostClient.CoreV1().ConfigMaps(hostNS).Update(ctx, configMap, metav1.UpdateOptions{})
						return err
					})).To(Succeed())
				})

				By("Waiting for the controllers to remove their finalizers without running the request", func() {
					Eventually(func(g Gomega) {
						configMap, err := hostClient.CoreV1().ConfigMaps(hostNS).Get(ctx, hostName, metav1.GetOptions{})
						if kerrors.IsNotFound(err) {
							StopTrying("the controllers ran the synced request and deleted the host ConfigMap").Now()
						}
						g.Expect(err).To(Succeed())
						snapshotPhase, restorePhase := requestPhases(g, configMap)
						if snapshotPhase != "" || restorePhase != "" {
							StopTrying(fmt.Sprintf("the controllers ran the synced request, snapshot phase %q, restore phase %q", snapshotPhase, restorePhase)).Now()
						}
						g.Expect(configMap.Finalizers).NotTo(ContainElement(BeElementOf(finalizers)))
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By("Deleting the ConfigMap in the virtual cluster", func() {
					Expect(vClusterClient.CoreV1().ConfigMaps(ns).Delete(ctx, name, metav1.DeleteOptions{})).To(Succeed())
				})

				By("Waiting for the host ConfigMap to be deleted", func() {
					Eventually(func(g Gomega) {
						_, err := hostClient.CoreV1().ConfigMaps(hostNS).Get(ctx, hostName, metav1.GetOptions{})
						g.Expect(kerrors.IsNotFound(err)).To(BeTrue(), "host ConfigMap %s still exists, err: %v", hostName, err)
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})
			})
		},
	)
}

// expectRequestLabelsKeptOffHostCopy waits until the host copy carries the tenant's label, and fails as soon as it carries a request label.
func expectRequestLabelsKeptOffHostCopy(ctx context.Context, hostClient kubernetes.Interface, kind, hostNS, hostName, tenantValue string) {
	GinkgoHelper()
	By(fmt.Sprintf("Waiting for host %s %s to carry the tenant's label without the request labels", kind, hostName), func() {
		Eventually(func(g Gomega) {
			objLabels, err := hostCopyLabels(ctx, hostClient, kind, hostNS, hostName)
			g.Expect(err).To(Succeed())
			for _, requestLabel := range []string{pkgconstants.SnapshotRequestLabel, pkgconstants.RestoreRequestLabel} {
				if _, ok := objLabels[requestLabel]; ok {
					StopTrying(fmt.Sprintf("host %s %s carries the %s label: %v", kind, hostName, requestLabel, objLabels)).Now()
				}
			}
			g.Expect(objLabels).To(HaveKeyWithValue(tenantLabelKey, tenantValue))
		}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
	})
}

func requestPhases(g Gomega, configMap *corev1.ConfigMap) (snapshotapi.RequestPhase, snapshotapi.RequestPhase) {
	GinkgoHelper()
	snapshotRequest := snapshotapi.Request{}
	g.Expect(json.Unmarshal([]byte(configMap.Data[snapshotapi.RequestKey]), &snapshotRequest)).To(Succeed())
	restoreRequest := snapshotpkg.RestoreRequest{}
	g.Expect(json.Unmarshal([]byte(configMap.Data[snapshotpkg.RestoreRequestKey]), &restoreRequest)).To(Succeed())
	return snapshotRequest.Status.Phase, restoreRequest.Status.Phase
}

func hostCopyLabels(ctx context.Context, hostClient kubernetes.Interface, kind, hostNS, hostName string) (map[string]string, error) {
	switch kind {
	case "ConfigMap":
		configMap, err := hostClient.CoreV1().ConfigMaps(hostNS).Get(ctx, hostName, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return configMap.Labels, nil
	case "Secret":
		secret, err := hostClient.CoreV1().Secrets(hostNS).Get(ctx, hostName, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return secret.Labels, nil
	}
	return nil, fmt.Errorf("unsupported kind %s", kind)
}
