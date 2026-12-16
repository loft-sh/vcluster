package platform

import (
	"context"
	"errors"
	"testing"

	"gotest.tools/v3/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

const testNamespace = "vcluster-platform"

var externalDatabaseEnv = corev1.EnvVar{Name: embeddedK8sEnvVar, Value: "true"}

func platformPod(name, container string, env ...corev1.EnvVar) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace, Labels: map[string]string{"app": "loft"}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: container, Env: env}}},
	}
}

func TestUsesExternalDatabase(t *testing.T) {
	otherApp := platformPod("other", platformManagerContainer, externalDatabaseEnv)
	otherApp.Labels = map[string]string{"app": "other"}

	tests := []struct {
		name string
		pods []*corev1.Pod
		want bool
	}{
		{name: "no pods", want: false},
		{name: "default install", pods: []*corev1.Pod{platformPod("loft-a", platformManagerContainer)}, want: false},
		{name: "external database", pods: []*corev1.Pod{platformPod("loft-a", platformManagerContainer, externalDatabaseEnv)}, want: true},
		{name: "embedded disabled", pods: []*corev1.Pod{platformPod("loft-a", platformManagerContainer, corev1.EnvVar{Name: embeddedK8sEnvVar, Value: "false"})}, want: false},
		{name: "env from a reference", pods: []*corev1.Pod{platformPod("loft-a", platformManagerContainer, corev1.EnvVar{Name: embeddedK8sEnvVar, ValueFrom: &corev1.EnvVarSource{}})}, want: false},
		{name: "env on another container", pods: []*corev1.Pod{platformPod("loft-a", "other", externalDatabaseEnv)}, want: false},
		{name: "pod of another app", pods: []*corev1.Pod{otherApp}, want: false},
		{name: "one external database pod of two", pods: []*corev1.Pod{platformPod("loft-a", platformManagerContainer), platformPod("loft-b", platformManagerContainer, externalDatabaseEnv)}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := fake.NewSimpleClientset()
			for _, pod := range tt.pods {
				_, err := client.CoreV1().Pods(testNamespace).Create(context.Background(), pod, metav1.CreateOptions{})
				assert.NilError(t, err)
			}

			assert.Equal(t, usesExternalDatabase(context.Background(), client, testNamespace), tt.want)
		})
	}
}

func TestUsesExternalDatabaseListError(t *testing.T) {
	client := fake.NewSimpleClientset()
	client.PrependReactor("list", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("forbidden")
	})

	assert.Equal(t, usesExternalDatabase(context.Background(), client, testNamespace), false)
}

func TestExternalDatabaseError(t *testing.T) {
	err := externalDatabaseError()
	assert.ErrorContains(t, err, "is using an external database")
	assert.ErrorContains(t, err, "This command cannot reset the admin password")
	assert.ErrorContains(t, err, "https://www.vcluster.com/docs/platform/administer/authentication/reset-admin-password for admin password recovery instructions")
	assert.ErrorContains(t, err, "v4.12.2 or later")
}

func TestPasswordCmdExternalDatabaseNamespaceFallback(t *testing.T) {
	tests := []struct {
		name          string
		namespace     string
		explicit      bool
		podNamespace  string
		discovered    string
		discoveryErr  error
		want          bool
		wantDiscovery bool
		wantPodLists  int
	}{
		{name: "default namespace needs no discovery", namespace: testNamespace, podNamespace: testNamespace, want: true, wantPodLists: 1},
		{name: "legacy namespace", namespace: testNamespace, podNamespace: "loft", discovered: "loft", want: true, wantDiscovery: true, wantPodLists: 2},
		{name: "custom namespace", namespace: testNamespace, podNamespace: "custom", discovered: "custom", want: true, wantDiscovery: true, wantPodLists: 2},
		{name: "explicit default namespace", namespace: testNamespace, explicit: true, podNamespace: "loft", discovered: "loft", wantPodLists: 1},
		{name: "explicit custom namespace", namespace: "custom", explicit: true, podNamespace: "custom", want: true, wantPodLists: 1},
		{name: "explicit missing namespace", namespace: "missing", explicit: true, podNamespace: "loft", discovered: "loft", wantPodLists: 1},
		{name: "discovery forbidden", namespace: testNamespace, discoveryErr: errors.New("forbidden"), wantDiscovery: true, wantPodLists: 1},
		{name: "empty discovery result", namespace: testNamespace, wantDiscovery: true, wantPodLists: 1},
		{name: "same namespace discovered", namespace: testNamespace, discovered: testNamespace, wantDiscovery: true, wantPodLists: 1},
		{name: "discovered namespace has no external database", namespace: testNamespace, discovered: "loft", wantDiscovery: true, wantPodLists: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := fake.NewSimpleClientset()
			if tt.podNamespace != "" {
				pod := platformPod("loft", platformManagerContainer, externalDatabaseEnv)
				pod.Namespace = tt.podNamespace
				_, err := client.CoreV1().Pods(pod.Namespace).Create(context.Background(), pod, metav1.CreateOptions{})
				assert.NilError(t, err)
			}
			client.ClearActions()

			cmd := &PasswordCmd{Namespace: tt.namespace, namespaceExplicit: tt.explicit}
			discoveryCalled := false
			discover := func(context.Context) (string, error) {
				discoveryCalled = true
				return tt.discovered, tt.discoveryErr
			}
			assert.Equal(t, cmd.usesExternalDatabase(context.Background(), client, discover), tt.want)
			assert.Equal(t, discoveryCalled, tt.wantDiscovery)
			assert.Equal(t, len(client.Actions()), tt.wantPodLists)
			assert.Equal(t, cmd.Namespace, tt.namespace)
		})
	}
}
