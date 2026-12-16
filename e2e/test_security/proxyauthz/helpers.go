// Package proxyauthz contains tests for the authorization of the writes the
// vCluster proxy handles itself, with its own privileged clients, instead of
// passing them on to the virtual API server.
package proxyauthz

import (
	"context"
	"fmt"

	"github.com/loft-sh/vcluster/e2e/constants"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// expectForbidden checks that err is the 403 the authorizer writes when it
// denies the user the verb on the resource. A subresource is part of the
// resource, as in "nodes/status".
func expectForbidden(err error, username, verb, resource string) {
	GinkgoHelper()
	Expect(kerrors.IsForbidden(err)).To(BeTrue(), "expected 403 Forbidden, got: %v", err)
	Expect(err).To(MatchError(ContainSubstring(fmt.Sprintf("User %q cannot %s resource %q", username, verb, resource))),
		"the denial should name the user, the verb and the resource")
}

// createNamespace creates a namespace in the virtual cluster and removes it
// when the spec ends.
func createNamespace(ctx context.Context, vClusterClient kubernetes.Interface, name string) {
	GinkgoHelper()
	_, err := vClusterClient.CoreV1().Namespaces().Create(ctx,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}},
		metav1.CreateOptions{})
	Expect(err).To(Succeed())
	DeferCleanup(func(ctx context.Context) {
		err := vClusterClient.CoreV1().Namespaces().Delete(ctx, name, metav1.DeleteOptions{})
		Expect(ctrlclient.IgnoreNotFound(err)).To(Succeed())
	})
}

// serviceAccountClient creates a ServiceAccount in an existing namespace of the
// virtual cluster and returns a client that carries only a token of it. The
// ServiceAccount is removed with its namespace.
func serviceAccountClient(ctx context.Context, vClusterClient kubernetes.Interface, vClusterConfig *rest.Config, namespace, name string) *kubernetes.Clientset {
	GinkgoHelper()
	_, err := vClusterClient.CoreV1().ServiceAccounts(namespace).Create(ctx,
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}},
		metav1.CreateOptions{})
	Expect(err).To(Succeed())

	var token *authenticationv1.TokenRequest
	// The ServiceAccount is created moments earlier, so the TokenRequest can
	// race its propagation to the issuer.
	Eventually(func(g Gomega) {
		var err error
		token, err = vClusterClient.CoreV1().ServiceAccounts(namespace).CreateToken(ctx, name,
			&authenticationv1.TokenRequest{}, metav1.CreateOptions{})
		g.Expect(err).To(Succeed(), "minting a token for ServiceAccount %s/%s", namespace, name)
		g.Expect(token.Status.Token).NotTo(BeEmpty(), "token for ServiceAccount %s/%s came back empty", namespace, name)
	}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutShort).Should(Succeed())

	cfg := rest.AnonymousClientConfig(vClusterConfig)
	cfg.BearerToken = token.Status.Token
	clientset, err := kubernetes.NewForConfig(cfg)
	Expect(err).To(Succeed())
	return clientset
}
