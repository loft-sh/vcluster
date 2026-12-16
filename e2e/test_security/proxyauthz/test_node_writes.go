package proxyauthz

import (
	"context"
	"fmt"
	"slices"

	"github.com/loft-sh/e2e-framework/pkg/setup/cluster"
	"github.com/loft-sh/vcluster/e2e/constants"
	"github.com/loft-sh/vcluster/e2e/labels"
	"github.com/loft-sh/vcluster/pkg/util/random"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/retry"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// NodeWriteAuthorizationSpec registers the spec.
// The vCluster must be configured with sync.fromHost.nodes.syncBackChanges=true.
// Only then does the proxy apply a node update or patch to the host node itself
// (pkg/server/filters/nodechanges.go), with a client that may change any node,
// so the proxy has to authorize the caller before it does.
func NodeWriteAuthorizationSpec() {
	Describe("Node write authorization in the vCluster proxy",
		labels.Security,
		func() {
			var (
				hostClient     kubernetes.Interface
				vClusterClient kubernetes.Interface
				vClusterConfig *rest.Config
				vClusterName   string
				anonClient     *kubernetes.Clientset

				suffix   string
				nodeName string

				// markerKey is the label key, the taint key and the extended
				// resource name the specs try to put on the node.
				markerKey string
			)

			cordonPatch := []byte(`{"spec":{"unschedulable":true}}`)

			BeforeEach(func(ctx context.Context) {
				hostClient = cluster.KubeClientFrom(ctx, constants.GetHostClusterName())
				Expect(hostClient).NotTo(BeNil())
				vClusterClient = cluster.CurrentKubeClientFrom(ctx)
				Expect(vClusterClient).NotTo(BeNil())
				vClusterName = cluster.CurrentClusterNameFrom(ctx)
				vClusterConfig = cluster.CurrentClusterFrom(ctx).KubernetesRestConfig()
				Expect(vClusterConfig).NotTo(BeNil())

				var err error
				anonClient, err = kubernetes.NewForConfig(rest.AnonymousClientConfig(vClusterConfig))
				Expect(err).To(Succeed())

				suffix = random.String(6)
				markerKey = "e2e.vcluster.com/node-write-" + suffix

				Eventually(func(g Gomega) {
					nodes, err := vClusterClient.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
					g.Expect(err).To(Succeed(), "failed to list virtual nodes")
					g.Expect(nodes.Items).NotTo(BeEmpty(), "no host node is synced into the virtual cluster")
					nodeName = nodes.Items[0].Name
				}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())

				// Every suite on this kind cluster schedules on the host node, so
				// a write that got through is taken back off it.
				DeferCleanup(func(ctx context.Context) {
					err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
						node, err := hostClient.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
						if err != nil {
							return err
						}
						node.Spec.Unschedulable = false
						node.Spec.Taints = slices.DeleteFunc(node.Spec.Taints, func(taint corev1.Taint) bool { return taint.Key == markerKey })
						delete(node.Labels, markerKey)
						// a write that is synced back copies all labels of the
						// virtual node, including the marker of this vCluster
						if node.Labels[translate.MarkerLabel] == vClusterName {
							delete(node.Labels, translate.MarkerLabel)
						}
						_, err = hostClient.CoreV1().Nodes().Update(ctx, node, metav1.UpdateOptions{})
						return err
					})
					Expect(err).To(Succeed(), "restore host node %s", nodeName)

					// Nodes().Update ignores status, so a capacity write that got through needs its own call.
					err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
						node, err := hostClient.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
						if err != nil {
							return err
						}
						resource := corev1.ResourceName(markerKey)
						_, inCapacity := node.Status.Capacity[resource]
						_, inAllocatable := node.Status.Allocatable[resource]
						if !inCapacity && !inAllocatable {
							return nil
						}
						delete(node.Status.Capacity, resource)
						delete(node.Status.Allocatable, resource)
						_, err = hostClient.CoreV1().Nodes().UpdateStatus(ctx, node, metav1.UpdateOptions{})
						return err
					})
					Expect(err).To(Succeed(), "restore the status of host node %s", nodeName)
				})

				hostNode, err := hostClient.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
				Expect(err).To(Succeed())
				Expect(hostNode.Spec.Unschedulable).To(BeFalse(), "host node %s must be schedulable before the spec starts", nodeName)
			})

			expectHostNodeStaysUnchanged := func(ctx context.Context) {
				GinkgoHelper()
				Consistently(func(g Gomega, ctx context.Context) {
					node, err := hostClient.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
					g.Expect(err).To(Succeed())
					g.Expect(node.Spec.Unschedulable).To(BeFalse(), "host node %s was cordoned", nodeName)
					g.Expect(node.Labels).NotTo(HaveKey(markerKey), "host node %s was labeled", nodeName)
					g.Expect(node.Spec.Taints).NotTo(ContainElement(HaveField("Key", markerKey)), "host node %s was tainted", nodeName)
					g.Expect(node.Status.Capacity).NotTo(HaveKey(corev1.ResourceName(markerKey)), "the capacity of host node %s was changed", nodeName)
				}).WithContext(ctx).
					WithPolling(constants.PollingInterval).
					WithTimeout(constants.PollingTimeoutVeryShort).
					Should(Succeed())
			}

			It("denies a node patch from a caller with no credentials", func(ctx context.Context) {
				patches := []struct {
					change string
					patch  string
				}{
					{change: "cordons the node", patch: string(cordonPatch)},
					{change: "labels the node", patch: fmt.Sprintf(`{"metadata":{"labels":{%q:"true"}}}`, markerKey)},
					// PreferNoSchedule keeps the host node usable if the patch does get through
					{change: "taints the node", patch: fmt.Sprintf(`{"spec":{"taints":[{"key":%q,"value":"true","effect":"PreferNoSchedule"}]}}`, markerKey)},
				}
				for _, p := range patches {
					By("sending a patch that "+p.change+" without credentials", func() {
						_, err := anonClient.CoreV1().Nodes().Patch(ctx, nodeName, types.MergePatchType, []byte(p.patch), metav1.PatchOptions{})
						expectForbidden(err, user.Anonymous, "patch", "nodes")
					})
				}

				By("verifying the host node did not change", func() {
					expectHostNodeStaysUnchanged(ctx)
				})
			})

			It("denies a node status patch from a caller with no credentials", func(ctx context.Context) {
				By("sending a status patch that adds capacity without credentials", func() {
					patch := fmt.Sprintf(`{"status":{"capacity":{%q:"1"}}}`, markerKey)
					_, err := anonClient.CoreV1().Nodes().Patch(ctx, nodeName, types.MergePatchType, []byte(patch), metav1.PatchOptions{}, "status")
					expectForbidden(err, user.Anonymous, "patch", "nodes/status")
				})

				By("verifying the status of the host node did not change", func() {
					expectHostNodeStaysUnchanged(ctx)
				})
			})

			Context("as a ServiceAccount", func() {
				var (
					nsName   string
					saName   string
					saUser   string
					saClient *kubernetes.Clientset
				)

				BeforeEach(func(ctx context.Context) {
					nsName = "node-write-authz-" + suffix
					saName = "node-writer-" + suffix
					saUser = "system:serviceaccount:" + nsName + ":" + saName

					createNamespace(ctx, vClusterClient, nsName)
					saClient = serviceAccountClient(ctx, vClusterClient, vClusterConfig, nsName, saName)
				})

				// grantOnNodes binds the ServiceAccount to a ClusterRole with the given rule.
				grantOnNodes := func(ctx context.Context, rule rbacv1.PolicyRule) {
					GinkgoHelper()
					// Cluster-scoped, so the name carries the spec's suffix.
					roleName := "node-write-authz-" + suffix

					_, err := vClusterClient.RbacV1().ClusterRoles().Create(ctx, &rbacv1.ClusterRole{
						ObjectMeta: metav1.ObjectMeta{Name: roleName},
						Rules:      []rbacv1.PolicyRule{rule},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
					DeferCleanup(func(ctx context.Context) {
						err := vClusterClient.RbacV1().ClusterRoles().Delete(ctx, roleName, metav1.DeleteOptions{})
						Expect(ctrlclient.IgnoreNotFound(err)).To(Succeed())
					})

					_, err = vClusterClient.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{
						ObjectMeta: metav1.ObjectMeta{Name: roleName},
						RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: roleName},
						Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: saName, Namespace: nsName}},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
					DeferCleanup(func(ctx context.Context) {
						err := vClusterClient.RbacV1().ClusterRoleBindings().Delete(ctx, roleName, metav1.DeleteOptions{})
						Expect(ctrlclient.IgnoreNotFound(err)).To(Succeed())
					})
				}

				It("denies a node patch from a ServiceAccount that can only get and list nodes", func(ctx context.Context) {
					By("granting the ServiceAccount get and list on nodes", func() {
						grantOnNodes(ctx, rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"nodes"}, Verbs: []string{"get", "list"}})

						// Reading the node first shows the token and the grant work,
						// so the denial below is about the patch and nothing else.
						Eventually(func(g Gomega) {
							_, err := saClient.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
							g.Expect(err).To(Succeed(), "%s should be able to get node %s", saUser, nodeName)
						}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutShort).Should(Succeed())
					})

					By("sending a patch that cordons the node as the ServiceAccount", func() {
						_, err := saClient.CoreV1().Nodes().Patch(ctx, nodeName, types.MergePatchType, cordonPatch, metav1.PatchOptions{})
						expectForbidden(err, saUser, "patch", "nodes")
					})

					By("verifying the host node did not change", func() {
						expectHostNodeStaysUnchanged(ctx)
					})
				})

				It("denies a node update from a ServiceAccount that can only get and list nodes", func(ctx context.Context) {
					var node *corev1.Node
					By("granting the ServiceAccount get and list on nodes", func() {
						grantOnNodes(ctx, rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"nodes"}, Verbs: []string{"get", "list"}})

						// Reading the node first shows the token and the grant work,
						// so the denial below is about the update and nothing else.
						Eventually(func(g Gomega) {
							var err error
							node, err = saClient.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
							g.Expect(err).To(Succeed(), "%s should be able to get node %s", saUser, nodeName)
						}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutShort).Should(Succeed())
					})

					By("sending an update that cordons the node as the ServiceAccount", func() {
						node.Spec.Unschedulable = true
						_, err := saClient.CoreV1().Nodes().Update(ctx, node, metav1.UpdateOptions{})
						expectForbidden(err, saUser, "update", "nodes")
					})

					By("verifying the host node did not change", func() {
						expectHostNodeStaysUnchanged(ctx)
					})
				})

				It("lets a ServiceAccount with patch permission on nodes cordon a node", func(ctx context.Context) {
					By("granting the ServiceAccount patch on nodes", func() {
						grantOnNodes(ctx, rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"nodes"}, Verbs: []string{"patch"}})
					})

					By("cordoning the node as the ServiceAccount", func() {
						// Polls for the grant to reach the authorizer. The proxy
						// caches only allow decisions, so earlier denials don't stick.
						Eventually(func(g Gomega) {
							_, err := saClient.CoreV1().Nodes().Patch(ctx, nodeName, types.MergePatchType, cordonPatch, metav1.PatchOptions{})
							g.Expect(err).To(Succeed(), "%s should be able to patch node %s", saUser, nodeName)
						}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutShort).Should(Succeed())
					})

					By("verifying the host node is cordoned", func() {
						Eventually(func(g Gomega) {
							node, err := hostClient.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
							g.Expect(err).To(Succeed())
							g.Expect(node.Spec.Unschedulable).To(BeTrue(), "host node %s should be cordoned", nodeName)
						}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutShort).Should(Succeed())
					})
				})

				It("rejects a node update whose body names another node than the URL", func(ctx context.Context) {
					// The ServiceAccount may update one node name only, and no node
					// has that name. The proxy authorizes the name in the URL, so a
					// body that names the real node must not reach that node.
					allowedName := "node-write-authz-allowed-" + suffix

					By("granting the ServiceAccount update on node name "+allowedName+" only", func() {
						grantOnNodes(ctx, rbacv1.PolicyRule{
							APIGroups:     []string{""},
							Resources:     []string{"nodes"},
							ResourceNames: []string{allowedName},
							Verbs:         []string{"update"},
						})
					})

					By("sending an update to the allowed name with the real node in the body", func() {
						node, err := vClusterClient.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
						Expect(err).To(Succeed())
						if node.Labels == nil {
							node.Labels = map[string]string{}
						}
						node.Labels[markerKey] = "true"

						// Polls for the grant to reach the authorizer: the request
						// is Forbidden until then.
						Eventually(func(g Gomega) {
							err := saClient.CoreV1().RESTClient().Put().Resource("nodes").Name(allowedName).Body(node).Do(ctx).Error()
							g.Expect(kerrors.IsBadRequest(err)).To(BeTrue(), "expected 400 Bad Request, got: %v", err)
							g.Expect(err).To(MatchError(ContainSubstring(
								fmt.Sprintf("the name of the object (%s) does not match the name on the URL (%s)", nodeName, allowedName))))
						}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutShort).Should(Succeed())
					})

					By("verifying the host node did not change", func() {
						expectHostNodeStaysUnchanged(ctx)
					})
				})
			})
		},
	)
}
