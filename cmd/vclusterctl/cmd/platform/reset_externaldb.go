package platform

import (
	"context"
	"errors"

	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	platformManagerContainer = "manager"
	// embeddedK8sEnvVar is set to "true" on the platform container when config.database.enabled is true.
	embeddedK8sEnvVar = "LOFT_EMBEDDED_K8S"
)

// externalDatabaseError explains why the command can't reset a password on a platform that uses an external database.
func externalDatabaseError() error {
	return errors.New("the platform is using an external database. " +
		"This command cannot reset the admin password for this installation. " +
		"See https://www.vcluster.com/docs/platform/administer/authentication/reset-admin-password for admin password recovery instructions. " +
		"Helm recovery requires Platform v4.12.2 or later")
}

// usesExternalDatabase tries namespace discovery only when the initial check fails
// and the user did not explicitly select a namespace. Discovery is best effort:
// namespace-scoped access is sufficient when the initial check succeeds.
func (cmd *PasswordCmd) usesExternalDatabase(ctx context.Context, client kubernetes.Interface, discoverNamespace func(context.Context) (string, error)) bool {
	if usesExternalDatabase(ctx, client, cmd.Namespace) {
		return true
	}

	// Only search other namespaces when the user hasn't selected one explicitly.
	if !cmd.namespaceExplicit {
		namespace, err := discoverNamespace(ctx)
		if err == nil && namespace != "" && namespace != cmd.Namespace {
			return usesExternalDatabase(ctx, client, namespace)
		}
	}
	return false
}

// usesExternalDatabase checks if a platform pod in the namespace runs with an external database.
func usesExternalDatabase(ctx context.Context, client kubernetes.Interface, namespace string) bool {
	pods, err := client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: "app=loft"})
	if err != nil {
		return false
	}

	return lo.ContainsBy(pods.Items, func(pod corev1.Pod) bool { return isExternalDatabasePod(&pod) })
}

func isExternalDatabasePod(pod *corev1.Pod) bool {
	container, ok := lo.Find(pod.Spec.Containers, func(container corev1.Container) bool { return container.Name == platformManagerContainer })
	if !ok {
		return false
	}

	env, ok := lo.Find(container.Env, func(env corev1.EnvVar) bool { return env.Name == embeddedK8sEnvVar })
	return ok && env.Value == "true"
}
