package proxyauthz

import (
	"context"

	"github.com/loft-sh/e2e-framework/pkg/setup/cluster"
	"github.com/loft-sh/vcluster/e2e/constants"
	"github.com/loft-sh/vcluster/e2e/labels"
	"github.com/loft-sh/vcluster/pkg/util/random"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// ServiceWriteAuthorizationSpec registers the spec.
// The proxy handles a service create, and a service update that changes the
// type from ExternalName, itself (pkg/server/filters/service.go): it writes the
// host service first, with a client that may change any service of the
// vCluster, so the proxy has to authorize the caller before it does.
func ServiceWriteAuthorizationSpec() {
	Describe("Service write authorization in the vCluster proxy",
		labels.Security,
		func() {
			var (
				hostClient     kubernetes.Interface
				vClusterClient kubernetes.Interface
				vClusterConfig *rest.Config
				vClusterName   string
				anonClient     *kubernetes.Clientset

				suffix      string
				nsName      string
				svcName     string
				hostNS      string
				hostSvcName string
			)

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
				nsName = "service-write-authz-" + suffix
				svcName = "external-name-" + suffix
				hostNS = "vcluster-" + vClusterName
				hostSvcName = translate.SingleNamespaceHostName(svcName, nsName, vClusterName)

				createNamespace(ctx, vClusterClient, nsName)
			})

			// createExternalNameService creates an ExternalName service in the
			// virtual cluster, waits for its host service and returns the UID of
			// that host service.
			createExternalNameService := func(ctx context.Context) types.UID {
				GinkgoHelper()
				_, err := vClusterClient.CoreV1().Services(nsName).Create(ctx, &corev1.Service{
					ObjectMeta: metav1.ObjectMeta{Name: svcName},
					Spec: corev1.ServiceSpec{
						Type:         corev1.ServiceTypeExternalName,
						ExternalName: "example.com",
						Ports:        []corev1.ServicePort{{Name: "http", Port: 80, Protocol: corev1.ProtocolTCP}},
					},
				}, metav1.CreateOptions{})
				Expect(err).To(Succeed())

				var hostUID types.UID
				Eventually(func(g Gomega) {
					hostSvc, err := hostClient.CoreV1().Services(hostNS).Get(ctx, hostSvcName, metav1.GetOptions{})
					g.Expect(err).To(Succeed(), "host service %s/%s of %s/%s should exist", hostNS, hostSvcName, nsName, svcName)
					g.Expect(hostSvc.Spec.Type).To(Equal(corev1.ServiceTypeExternalName))
					hostUID = hostSvc.UID
				}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
				return hostUID
			}

			// switchToClusterIP changes a service the way a client does that
			// moves it off ExternalName.
			switchToClusterIP := func(svc *corev1.Service) {
				svc.Spec.Type = corev1.ServiceTypeClusterIP
				svc.Spec.ExternalName = ""
				svc.Spec.ClusterIP = ""
			}

			// The syncer creates a deleted host service again, as ExternalName,
			// so only the UID shows that the host service was never deleted.
			expectHostServiceStaysUntouched := func(ctx context.Context, hostUID types.UID) {
				GinkgoHelper()
				Consistently(func(g Gomega, ctx context.Context) {
					hostSvc, err := hostClient.CoreV1().Services(hostNS).Get(ctx, hostSvcName, metav1.GetOptions{})
					g.Expect(err).To(Succeed(), "host service %s/%s should still exist", hostNS, hostSvcName)
					g.Expect(hostSvc.Spec.Type).To(Equal(corev1.ServiceTypeExternalName), "host service %s/%s changed its type", hostNS, hostSvcName)
					g.Expect(hostSvc.UID).To(Equal(hostUID), "host service %s/%s was deleted and created again", hostNS, hostSvcName)
				}).WithContext(ctx).
					WithPolling(constants.PollingInterval).
					WithTimeout(constants.PollingTimeoutVeryShort).
					Should(Succeed())
			}

			It("denies a service create from a caller with no credentials", func(ctx context.Context) {
				name := "cluster-ip-" + suffix
				hostName := translate.SingleNamespaceHostName(name, nsName, vClusterName)

				// The proxy writes the host service before the virtual one and
				// removes it again when the virtual API server refuses, so the
				// 403 alone does not show that the proxy refused first. The watch
				// is opened before the create, so a host service that is written
				// and deleted again still shows up.
				watcher, err := hostClient.CoreV1().Services(hostNS).Watch(ctx, metav1.ListOptions{FieldSelector: "metadata.name=" + hostName})
				Expect(err).To(Succeed())
				DeferCleanup(watcher.Stop)

				By("sending the create without credentials", func() {
					_, err := anonClient.CoreV1().Services(nsName).Create(ctx, &corev1.Service{
						ObjectMeta: metav1.ObjectMeta{Name: name},
						Spec: corev1.ServiceSpec{
							Ports: []corev1.ServicePort{{Name: "http", Port: 80, Protocol: corev1.ProtocolTCP}},
						},
					}, metav1.CreateOptions{})
					expectForbidden(err, user.Anonymous, "create", "services")
				})

				By("verifying no host service was written for the denied create", func() {
					Consistently(watcher.ResultChan()).WithContext(ctx).
						WithPolling(constants.PollingInterval).
						WithTimeout(constants.PollingTimeoutVeryShort).
						ShouldNot(Receive(), "a host service %s/%s was written for the denied create", hostNS, hostName)
				})
			})

			It("lets a ServiceAccount with update permission on services change a service from ExternalName to ClusterIP", func(ctx context.Context) {
				saName := "service-writer-" + suffix
				saUser := "system:serviceaccount:" + nsName + ":" + saName
				saClient := serviceAccountClient(ctx, vClusterClient, vClusterConfig, nsName, saName)

				By("creating an ExternalName service and waiting for its host service", func() {
					createExternalNameService(ctx)
				})

				By("granting the ServiceAccount get and update on services", func() {
					// Both objects are removed with the namespace.
					_, err := vClusterClient.RbacV1().Roles(nsName).Create(ctx, &rbacv1.Role{
						ObjectMeta: metav1.ObjectMeta{Name: saName},
						Rules:      []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"services"}, Verbs: []string{"get", "update"}}},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
					_, err = vClusterClient.RbacV1().RoleBindings(nsName).Create(ctx, &rbacv1.RoleBinding{
						ObjectMeta: metav1.ObjectMeta{Name: saName},
						RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: saName},
						Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: saName, Namespace: nsName}},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				By("sending the update to ClusterIP as the ServiceAccount", func() {
					// Polls for the grant to reach the authorizer, and reads the
					// service again on each try so a stale version can't fail it.
					Eventually(func(g Gomega) {
						svc, err := saClient.CoreV1().Services(nsName).Get(ctx, svcName, metav1.GetOptions{})
						g.Expect(err).To(Succeed(), "%s should be able to get service %s/%s", saUser, nsName, svcName)
						switchToClusterIP(svc)
						_, err = saClient.CoreV1().Services(nsName).Update(ctx, svc, metav1.UpdateOptions{})
						g.Expect(err).To(Succeed(), "%s should be able to update service %s/%s", saUser, nsName, svcName)
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutShort).Should(Succeed())
				})

				By("verifying the host service is ClusterIP", func() {
					Eventually(func(g Gomega) {
						hostSvc, err := hostClient.CoreV1().Services(hostNS).Get(ctx, hostSvcName, metav1.GetOptions{})
						g.Expect(err).To(Succeed(), "host service %s/%s should exist", hostNS, hostSvcName)
						g.Expect(hostSvc.Spec.Type).To(Equal(corev1.ServiceTypeClusterIP), "host service %s/%s should be ClusterIP", hostNS, hostSvcName)
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutShort).Should(Succeed())
				})
			})

			It("denies a service update from ExternalName to ClusterIP from a caller with no credentials", func(ctx context.Context) {
				var hostUID types.UID
				By("creating an ExternalName service and waiting for its host service", func() {
					hostUID = createExternalNameService(ctx)
				})

				By("sending the update to ClusterIP without credentials", func() {
					svc, err := vClusterClient.CoreV1().Services(nsName).Get(ctx, svcName, metav1.GetOptions{})
					Expect(err).To(Succeed())
					switchToClusterIP(svc)
					_, err = anonClient.CoreV1().Services(nsName).Update(ctx, svc, metav1.UpdateOptions{})
					expectForbidden(err, user.Anonymous, "update", "services")
				})

				By("verifying the host service is still ExternalName and was not deleted", func() {
					expectHostServiceStaysUntouched(ctx, hostUID)
				})
			})

			It("denies a service update from ExternalName to ClusterIP from a ServiceAccount that can only get and list services", func(ctx context.Context) {
				saName := "service-reader-" + suffix
				saUser := "system:serviceaccount:" + nsName + ":" + saName
				saClient := serviceAccountClient(ctx, vClusterClient, vClusterConfig, nsName, saName)

				var hostUID types.UID
				By("creating an ExternalName service and waiting for its host service", func() {
					hostUID = createExternalNameService(ctx)
				})

				var svc *corev1.Service
				By("granting the ServiceAccount get and list on services", func() {
					// Both objects are removed with the namespace.
					_, err := vClusterClient.RbacV1().Roles(nsName).Create(ctx, &rbacv1.Role{
						ObjectMeta: metav1.ObjectMeta{Name: saName},
						Rules:      []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"services"}, Verbs: []string{"get", "list"}}},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
					_, err = vClusterClient.RbacV1().RoleBindings(nsName).Create(ctx, &rbacv1.RoleBinding{
						ObjectMeta: metav1.ObjectMeta{Name: saName},
						RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: saName},
						Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: saName, Namespace: nsName}},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())

					// Reading the service first shows the token and the grant work,
					// so the denial below is about the update and nothing else.
					Eventually(func(g Gomega) {
						var err error
						svc, err = saClient.CoreV1().Services(nsName).Get(ctx, svcName, metav1.GetOptions{})
						g.Expect(err).To(Succeed(), "%s should be able to get service %s/%s", saUser, nsName, svcName)
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutShort).Should(Succeed())
				})

				By("sending the update to ClusterIP as the ServiceAccount", func() {
					switchToClusterIP(svc)
					_, err := saClient.CoreV1().Services(nsName).Update(ctx, svc, metav1.UpdateOptions{})
					expectForbidden(err, saUser, "update", "services")
				})

				By("verifying the host service is still ExternalName and was not deleted", func() {
					expectHostServiceStaysUntouched(ctx, hostUID)
				})
			})
		},
	)
}
