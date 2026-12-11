package servicemonitor

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/loft-sh/vcluster/config"
	vconfig "github.com/loft-sh/vcluster/pkg/config"
	"github.com/loft-sh/vcluster/pkg/util/kubeconfig"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	"gotest.tools/v3/assert"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func testReconciler(t *testing.T) *Reconciler {
	t.Helper()
	s := runtime.NewScheme()
	assert.NilError(t, corev1.AddToScheme(s))
	assert.NilError(t, rbacv1.AddToScheme(s))
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "host", UID: types.UID("service-uid"), Labels: map[string]string{"app": "vcluster", "chart": "vcluster-1.2.3", "release": "test", "heritage": "Helm", "vcluster.loft.sh/service": "true"}}}).WithInterceptorFuncs(interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		obj.SetUID(types.UID("uid-" + obj.GetName()))
		return c.Create(ctx, obj, opts...)
	}}).Build()
	r := &Reconciler{hostClient: c, config: &vconfig.VirtualClusterConfig{Name: "test", HostNamespace: "host"}, caData: func() ([]byte, error) { return []byte("ca"), nil }, ensureIdentity: func(context.Context) error { return nil }, token: func(context.Context, string) (string, error) { return "scoped-token", nil }}
	r.config.ControlPlane.ServiceMonitor.Enabled = true
	return r
}

func TestEndpoints(t *testing.T) {
	for _, tc := range []struct {
		name      string
		configure func(*config.Config)
		want      []string
	}{
		{"kine", func(*config.Config) {}, []string{"/metrics", "/metrics/controller-manager", "/metrics/syncer", "/metrics/kine"}},
		{"embedded", func(c *config.Config) { c.ControlPlane.BackingStore.Etcd.Embedded.Enabled = true }, []string{"/metrics", "/metrics/controller-manager", "/metrics/syncer", "/metrics/etcd"}},
		{"deployed", func(c *config.Config) { c.ControlPlane.BackingStore.Etcd.Deploy.Enabled = true }, []string{"/metrics", "/metrics/controller-manager", "/metrics/syncer"}},
		{"external", func(c *config.Config) { c.ControlPlane.BackingStore.Etcd.External.Enabled = true }, []string{"/metrics", "/metrics/controller-manager", "/metrics/syncer"}},
		{"scheduler", func(c *config.Config) { c.ControlPlane.Distro.K8S.Scheduler.Enabled = true }, []string{"/metrics", "/metrics/controller-manager", "/metrics/syncer", "/metrics/scheduler", "/metrics/kine"}},
		{"virtual scheduler", func(c *config.Config) { c.ControlPlane.Advanced.VirtualScheduler.Enabled = true }, []string{"/metrics", "/metrics/controller-manager", "/metrics/syncer", "/metrics/scheduler", "/metrics/kine"}}, //nolint:staticcheck // SA1019: handle the deprecated scheduler config for older charts
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := testReconciler(t)
			tc.configure(&r.config.Config)
			sm := r.buildServiceMonitor(map[string]string{"app": "vcluster", "chart": "vcluster-1.2.3", "release": "test", "heritage": "Helm"})
			endpoints, _, err := unstructured.NestedSlice(sm.Object, "spec", "endpoints")
			assert.NilError(t, err)
			var paths []string
			for _, e := range endpoints {
				ep := e.(map[string]interface{})
				relabelings := ep["relabelings"].([]interface{})
				name := ep["path"].(string)
				if name == "/metrics" {
					name = "apiserver"
				} else {
					name = strings.TrimPrefix(name, "/metrics/")
				}
				assert.DeepEqual(t, relabelings, []interface{}{map[string]interface{}{"action": "replace", "targetLabel": "endpoint", "replacement": name}})
				paths = append(paths, ep["path"].(string))
				assert.DeepEqual(t, "30s", ep["interval"])
				assert.DeepEqual(t, map[string]interface{}{"type": "Bearer", "credentials": map[string]interface{}{"name": "vc-test-metrics", "key": "token"}}, ep["authorization"])
				assert.DeepEqual(t, map[string]interface{}{"ca": map[string]interface{}{"secret": map[string]interface{}{"name": "vc-test-metrics", "key": "certificate-authority"}}}, ep["tlsConfig"])
			}
			assert.DeepEqual(t, tc.want, paths)
		})
	}
}

func TestReconcileOrderingAndRepair(t *testing.T) {
	ctx := context.Background()
	r := testReconciler(t)
	r.hostClient = interceptor.NewClient(r.hostClient.(client.WithWatch), interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		if _, ok := obj.(*unstructured.Unstructured); ok {
			s := &corev1.Secret{}
			assert.NilError(t, c.Get(ctx, client.ObjectKey{Namespace: "host", Name: "vc-test-metrics"}, s))
			assert.DeepEqual(t, "scoped-token", string(s.Data[kubeconfig.TokenSecretKey]))
			assert.DeepEqual(t, []byte("ca"), s.Data[kubeconfig.CADataSecretKey])
			assert.Assert(t, s.UID != "", "credentials must already be persisted when discovery is published")
			assert.DeepEqual(t, obj.GetOwnerReferences(), []metav1.OwnerReference{{APIVersion: "v1", Kind: "Secret", Name: s.Name, UID: s.UID}})
		}
		return c.Create(ctx, obj, opts...)
	}})
	assert.NilError(t, r.reconcile(ctx))
	sm := &unstructured.Unstructured{}
	sm.SetGroupVersionKind(serviceMonitorGVK)
	key := client.ObjectKey{Namespace: "host", Name: "vc-test"}
	assert.NilError(t, r.hostClient.Get(ctx, key, sm))
	s := &corev1.Secret{}
	assert.NilError(t, r.hostClient.Get(ctx, client.ObjectKey{Namespace: "host", Name: "vc-test-metrics"}, s))
	assert.Equal(t, len(s.Data), 2)
	assert.DeepEqual(t, []metav1.OwnerReference{{APIVersion: "v1", Kind: "Secret", Name: s.Name, UID: s.UID}}, sm.GetOwnerReferences())
	assert.DeepEqual(t, []metav1.OwnerReference{{APIVersion: "v1", Kind: "Service", Name: "test", UID: types.UID("service-uid")}}, s.OwnerReferences)
	sm.Object["spec"] = map[string]interface{}{"endpoints": []interface{}{}}
	assert.NilError(t, r.hostClient.Update(ctx, sm))
	assert.NilError(t, r.reconcile(ctx))
	assert.NilError(t, r.hostClient.Get(ctx, key, sm))
	ep, _, err := unstructured.NestedSlice(sm.Object, "spec", "endpoints")
	assert.NilError(t, err)
	assert.Equal(t, len(ep), 4)
	assert.NilError(t, r.hostClient.Delete(ctx, s))
	assert.NilError(t, r.reconcile(ctx))
	assert.NilError(t, r.hostClient.Delete(ctx, sm))
	assert.NilError(t, r.reconcile(ctx))
	assert.NilError(t, r.hostClient.Get(ctx, key, sm))
}

func TestNoMonitorWhenCredentialsFail(t *testing.T) {
	for _, tc := range []struct {
		name, token, ca, wantError string
		tokenErr, caErr            error
	}{
		{name: "token mint failure", tokenErr: errors.New("mint failed"), ca: "ca", wantError: "mint failed"},
		{name: "CA read failure", token: "scoped-token", caErr: errors.New("CA unavailable"), wantError: "read metrics CA: CA unavailable"},
		{name: "empty CA", token: "scoped-token", wantError: "metrics credentials are empty"},
		{name: "empty token", ca: "ca", wantError: "metrics credentials are empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := testReconciler(t)
			r.token = func(context.Context, string) (string, error) { return tc.token, tc.tokenErr }
			r.caData = func() ([]byte, error) { return []byte(tc.ca), tc.caErr }
			// Reject writes too: checking only final absence could miss a
			// transiently published monitor or incomplete credential Secret.
			r.hostClient = interceptor.NewClient(r.hostClient.(client.WithWatch), interceptor.Funcs{
				Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
					t.Fatal("failed credentials must not publish any resources")
					return nil
				},
				Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
					t.Fatal("failed credentials must not patch any resources")
					return nil
				},
			})
			ctx := context.Background()
			assert.ErrorContains(t, r.reconcile(ctx), tc.wantError)
			assert.Assert(t, kerrors.IsNotFound(r.hostClient.Get(ctx, client.ObjectKey{Namespace: "host", Name: r.secretName()}, &corev1.Secret{})))
			monitor := &unstructured.Unstructured{}
			monitor.SetGroupVersionKind(serviceMonitorGVK)
			assert.Assert(t, kerrors.IsNotFound(r.hostClient.Get(ctx, client.ObjectKey{Namespace: "host", Name: r.monitorName()}, monitor)))
		})
	}
}

func TestUnavailableMonitorAPI(t *testing.T) {
	for _, err := range []error{&meta.NoKindMatchError{GroupKind: serviceMonitorGVK.GroupKind()}, kerrors.NewForbidden(schema.GroupResource{Group: "monitoring.coreos.com", Resource: "servicemonitors"}, "vc-test", errors.New("denied"))} {
		r := testReconciler(t)
		r.hostClient = interceptor.NewClient(r.hostClient.(client.WithWatch), interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*unstructured.Unstructured); ok {
				return err
			}
			return c.Get(ctx, key, obj, opts...)
		}})
		_, reconcileErr := r.Reconcile(context.Background(), ctrl.Request{})
		if kerrors.IsForbidden(err) {
			assert.Assert(t, kerrors.IsForbidden(reconcileErr), "RBAC failures must reach controller-runtime for error reporting and retries")
		} else {
			assert.NilError(t, reconcileErr)
		}
	}
}

func TestIdentityRepairsPermissions(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	assert.NilError(t, corev1.AddToScheme(scheme))
	assert.NilError(t, rbacv1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	assert.NilError(t, ensureIdentity(ctx, c))
	role := &rbacv1.ClusterRole{}
	assert.NilError(t, c.Get(ctx, client.ObjectKey{Name: metricsRole}, role))
	assert.DeepEqual(t, role.Rules, []rbacv1.PolicyRule{{NonResourceURLs: []string{"/metrics", "/metrics/*"}, Verbs: []string{"get"}}})
	role.Rules = []rbacv1.PolicyRule{{APIGroups: []string{"*"}, Resources: []string{"*"}, Verbs: []string{"*"}}}
	role.AggregationRule = &rbacv1.AggregationRule{ClusterRoleSelectors: []metav1.LabelSelector{{MatchLabels: map[string]string{"rbac.authorization.k8s.io/aggregate-to-admin": "true"}}}}
	assert.NilError(t, c.Update(ctx, role))
	binding := &rbacv1.ClusterRoleBinding{}
	key := client.ObjectKey{Name: translate.SafeConcatName("vcluster", "sa", metricsAccount, metricsNamespace)}
	assert.NilError(t, c.Get(ctx, key, binding))
	binding.RoleRef.Name = "cluster-admin"
	binding.Subjects = nil
	assert.NilError(t, c.Update(ctx, binding))
	assert.NilError(t, ensureIdentity(ctx, c))
	assert.NilError(t, c.Get(ctx, client.ObjectKey{Name: metricsRole}, role))
	assert.DeepEqual(t, role.Rules, []rbacv1.PolicyRule{{NonResourceURLs: []string{"/metrics", "/metrics/*"}, Verbs: []string{"get"}}})
	assert.Assert(t, role.AggregationRule == nil, "aggregation rule must be removed so it cannot widen the scrape token")
	assert.NilError(t, c.Get(ctx, key, binding))
	assert.Equal(t, binding.RoleRef.Name, metricsRole)
	assert.DeepEqual(t, binding.Subjects, []rbacv1.Subject{{Kind: "ServiceAccount", Name: metricsAccount, Namespace: metricsNamespace}})
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: metricsAccount, Namespace: metricsNamespace}}
	assert.NilError(t, c.Delete(ctx, sa))
	assert.NilError(t, c.Delete(ctx, role))
	assert.NilError(t, c.Delete(ctx, binding))
	assert.NilError(t, ensureIdentity(ctx, c))
	assert.NilError(t, c.Get(ctx, client.ObjectKeyFromObject(sa), sa))
}

func testMetricsToken(t *testing.T, issuedAt, expiresAt time.Time) string {
	t.Helper()
	payload, err := json.Marshal(map[string]int64{"iat": issuedAt.Unix(), "exp": expiresAt.Unix()})
	assert.NilError(t, err)
	return "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

func TestTokenValidationAndRemint(t *testing.T) {
	now := time.Unix(1800000000, 0)
	valid := testMetricsToken(t, now, now.Add(time.Hour))
	identity := "system:serviceaccount:kube-system:vcluster-metrics"
	for _, tc := range []struct {
		name, existing, user string
		authenticated        bool
		reviewErr            error
		wantMint             bool
	}{
		{name: "missing token", wantMint: true},
		{name: "valid token", existing: valid, user: identity, authenticated: true},
		{name: "nearly expired but authenticated", existing: testMetricsToken(t, now.Add(-50*time.Minute), now.Add(10*time.Minute)), user: identity, authenticated: true, wantMint: true},
		{name: "renewal boundary", existing: testMetricsToken(t, now.Add(-40*time.Minute), now.Add(20*time.Minute)), user: identity, authenticated: true, wantMint: true},
		{name: "outside renewal window", existing: testMetricsToken(t, now.Add(-39*time.Minute), now.Add(21*time.Minute)), user: identity, authenticated: true},
		{name: "expired", existing: testMetricsToken(t, now.Add(-time.Hour), now), wantMint: true},
		{name: "malformed token", existing: "not-a-jwt", user: identity, authenticated: true, wantMint: true},
		{name: "invalid payload", existing: "header.!.signature", user: identity, authenticated: true, wantMint: true},
		{name: "missing expiry", existing: "header.e30.signature", user: identity, authenticated: true, wantMint: true},
		{name: "deleted account or rotated key", existing: "invalid-token", wantMint: true},
		{name: "different authenticated identity", existing: "admin-token", user: "admin", authenticated: true, wantMint: true},
		{name: "review unavailable", existing: "old-token", reviewErr: errors.New("review unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := kubefake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: metricsNamespace}}, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: metricsAccount, Namespace: metricsNamespace}})
			k.PrependReactor("create", "tokenreviews", func(ktesting.Action) (bool, runtime.Object, error) {
				return true, &authenticationv1.TokenReview{Status: authenticationv1.TokenReviewStatus{Authenticated: tc.authenticated, User: authenticationv1.UserInfo{Username: tc.user}}}, tc.reviewErr
			})
			minted := false
			k.PrependReactor("create", "serviceaccounts", func(a ktesting.Action) (bool, runtime.Object, error) {
				if a.GetSubresource() != "token" {
					return false, nil, nil
				}
				minted = true
				request := a.(ktesting.CreateAction).GetObject().(*authenticationv1.TokenRequest)
				assert.Equal(t, *request.Spec.ExpirationSeconds, int64(3600))
				assert.DeepEqual(t, request.Spec.Audiences, []string{"https://kubernetes.default.svc.cluster.local", "https://kubernetes.default.svc", "https://kubernetes.default"})
				return true, &authenticationv1.TokenRequest{Status: authenticationv1.TokenRequestStatus{Token: "new-token"}}, nil
			})
			ctx := context.Background()
			r := testReconciler(t)
			secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: r.secretName(), Namespace: "host"}, Data: map[string][]byte{kubeconfig.TokenSecretKey: []byte(tc.existing)}}
			assert.NilError(t, r.hostClient.Create(ctx, secret))
			r.token = func(ctx context.Context, existing string) (string, error) {
				return ensureToken(ctx, k, existing, "", now)
			}
			_, err := r.Reconcile(ctx, ctrl.Request{})
			assert.NilError(t, r.hostClient.Get(ctx, client.ObjectKeyFromObject(secret), secret))
			token := string(secret.Data[kubeconfig.TokenSecretKey])
			if tc.reviewErr != nil {
				assert.ErrorContains(t, err, "review unavailable")
				assert.Assert(t, !minted)
				assert.Equal(t, token, tc.existing, "failed renewal must preserve the existing credential")
				return
			}
			assert.NilError(t, err)
			assert.Equal(t, minted, tc.wantMint)
			if tc.wantMint {
				assert.Equal(t, token, "new-token")
			} else {
				assert.Equal(t, token, tc.existing)
			}
		})
	}
}

// A custom cluster domain changes the virtual API server issuer, so the token
// must name that issuer as its audience or every scrape is rejected.
func TestTokenAudiencesFollowClusterDomain(t *testing.T) {
	for _, tc := range []struct{ clusterDomain, want string }{
		{clusterDomain: "", want: "https://kubernetes.default.svc.cluster.local"},
		{clusterDomain: "tenant.example", want: "https://kubernetes.default.svc.tenant.example"},
	} {
		t.Run("domain "+tc.want, func(t *testing.T) {
			k := kubefake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: metricsNamespace}}, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: metricsAccount, Namespace: metricsNamespace}})
			var audiences []string
			k.PrependReactor("create", "serviceaccounts", func(a ktesting.Action) (bool, runtime.Object, error) {
				if a.GetSubresource() != "token" {
					return false, nil, nil
				}
				audiences = a.(ktesting.CreateAction).GetObject().(*authenticationv1.TokenRequest).Spec.Audiences
				return true, &authenticationv1.TokenRequest{Status: authenticationv1.TokenRequestStatus{Token: "new-token"}}, nil
			})
			token, err := ensureToken(context.Background(), k, "", tc.clusterDomain, time.Unix(1800000000, 0))
			assert.NilError(t, err)
			assert.Equal(t, token, "new-token")
			assert.DeepEqual(t, audiences, []string{tc.want, "https://kubernetes.default.svc", "https://kubernetes.default"})
		})
	}
}

func TestMetadataAndInterval(t *testing.T) {
	r := testReconciler(t)
	r.config.ControlPlane.ServiceMonitor.Interval = "45s"
	r.config.ControlPlane.ServiceMonitor.Labels = map[string]string{"release": "prometheus", "team": "infra"}
	r.config.ControlPlane.Advanced.GlobalMetadata.Annotations = map[string]string{"global": "yes", "precedence": "global"}
	r.config.ControlPlane.ServiceMonitor.Annotations = map[string]string{"precedence": "monitor"}
	sm := r.buildServiceMonitor(map[string]string{"app": "vcluster", "chart": "vcluster-1.2.3", "release": "test", "heritage": "Helm"})
	assert.Equal(t, sm.GetLabels()["release"], "prometheus")
	selector, _, err := unstructured.NestedStringMap(sm.Object, "spec", "selector", "matchLabels")
	assert.NilError(t, err)
	assert.DeepEqual(t, selector, map[string]string{"app": "vcluster", "release": "test", "vcluster.loft.sh/service": "true"})
	assert.Equal(t, sm.GetLabels()["chart"], "vcluster-1.2.3")
	assert.Equal(t, sm.GetLabels()["heritage"], "Helm")
	assert.Equal(t, sm.GetAnnotations()["global"], "yes")
	assert.Equal(t, sm.GetAnnotations()["precedence"], "monitor")
	endpoints, _, err := unstructured.NestedSlice(sm.Object, "spec", "endpoints")
	assert.NilError(t, err)
	for _, e := range endpoints {
		assert.Equal(t, e.(map[string]interface{})["interval"], "45s")
	}
}

func TestUnchangedMonitorDoesNotPatch(t *testing.T) {
	r := testReconciler(t)
	ctx := context.Background()
	assert.NilError(t, r.reconcile(ctx))
	patches := 0
	r.hostClient = interceptor.NewClient(r.hostClient.(client.WithWatch), interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		patches++
		return c.Patch(ctx, obj, patch, opts...)
	}})
	assert.NilError(t, r.reconcile(ctx))
	assert.Equal(t, patches, 0)
}

func TestSecretWriteFailureDoesNotPublishMonitor(t *testing.T) {
	r := testReconciler(t)
	r.hostClient = interceptor.NewClient(r.hostClient.(client.WithWatch), interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		if _, ok := obj.(*corev1.Secret); ok {
			return errors.New("secret write failed")
		}
		return c.Create(ctx, obj, opts...)
	}})
	ctx := context.Background()
	assert.ErrorContains(t, r.reconcile(ctx), "secret write failed")
	sm := &unstructured.Unstructured{}
	sm.SetGroupVersionKind(serviceMonitorGVK)
	assert.Assert(t, kerrors.IsNotFound(r.hostClient.Get(ctx, client.ObjectKey{Namespace: "host", Name: "vc-test"}, sm)))
}

func TestDisableRemovesManagedIdentityBeforeCredentials(t *testing.T) {
	ctx := context.Background()
	r := testReconciler(t)
	r.virtualClient = fake.NewClientBuilder().WithScheme(r.hostClient.Scheme()).Build()
	r.ensureIdentity = func(ctx context.Context) error { return ensureIdentity(ctx, r.virtualClient) }
	assert.NilError(t, r.reconcile(ctx))
	r.config.ControlPlane.ServiceMonitor.Enabled = false
	r.ensureIdentity = func(context.Context) error { return errors.New("disabled controller must not create identity") }
	r.hostClient = interceptor.NewClient(r.hostClient.(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*unstructured.Unstructured); ok {
				t.Fatal("disabled cleanup must not access the ServiceMonitor API")
			}
			return c.Get(ctx, key, obj, opts...)
		},
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, ok := obj.(*corev1.Secret); ok {
				assert.Assert(t, kerrors.IsNotFound(r.virtualClient.Get(ctx, client.ObjectKey{Name: metricsAccount, Namespace: metricsNamespace}, &corev1.ServiceAccount{})))
			}
			return c.Delete(ctx, obj, opts...)
		},
	})
	assert.NilError(t, r.reconcile(ctx))
	assert.NilError(t, r.reconcile(ctx))
	assert.Assert(t, kerrors.IsNotFound(r.hostClient.Get(ctx, client.ObjectKey{Name: r.secretName(), Namespace: r.config.HostNamespace}, &corev1.Secret{})))
	assert.Assert(t, kerrors.IsNotFound(r.virtualClient.Get(ctx, client.ObjectKey{Name: metricsRole}, &rbacv1.ClusterRole{})))
	assert.Assert(t, kerrors.IsNotFound(r.virtualClient.Get(ctx, client.ObjectKey{Name: translate.SafeConcatName("vcluster", "sa", metricsAccount, metricsNamespace)}, &rbacv1.ClusterRoleBinding{})))
}

func TestDisabledPreservesUnmanagedObjects(t *testing.T) {
	r := testReconciler(t)
	r.config.ControlPlane.ServiceMonitor.Enabled = false
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: metricsAccount, Namespace: metricsNamespace}}
	r.virtualClient = fake.NewClientBuilder().WithScheme(r.hostClient.Scheme()).WithObjects(sa).Build()
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: r.secretName(), Namespace: r.config.HostNamespace}}
	assert.NilError(t, r.hostClient.Create(context.Background(), secret))
	assert.NilError(t, r.reconcile(context.Background()))
	assert.NilError(t, r.virtualClient.Get(context.Background(), client.ObjectKeyFromObject(sa), sa))
	assert.NilError(t, r.hostClient.Get(context.Background(), client.ObjectKeyFromObject(secret), secret))
}

func TestDisabledRetriesRevocationFailure(t *testing.T) {
	ctx := context.Background()
	r := testReconciler(t)
	base := fake.NewClientBuilder().WithScheme(r.hostClient.Scheme()).Build()
	r.virtualClient = base
	r.ensureIdentity = func(ctx context.Context) error { return ensureIdentity(ctx, base) }
	assert.NilError(t, r.reconcile(ctx))
	r.config.ControlPlane.ServiceMonitor.Enabled = false
	r.virtualClient = interceptor.NewClient(base, interceptor.Funcs{Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
		return errors.New("revocation failed")
	}})
	assert.ErrorContains(t, r.reconcile(ctx), "revocation failed")
	secret := &corev1.Secret{}
	assert.NilError(t, r.hostClient.Get(ctx, client.ObjectKey{Name: r.secretName(), Namespace: r.config.HostNamespace}, secret))
	r.virtualClient = base
	assert.NilError(t, r.reconcile(ctx))
	assert.Assert(t, kerrors.IsNotFound(r.hostClient.Get(ctx, client.ObjectKeyFromObject(secret), secret)))
}

// A missing CRD must not prevent a later reconcile from publishing a monitor.
func TestMonitorAppearsAfterAPIBecomesAvailable(t *testing.T) {
	ctx := context.Background()
	r := testReconciler(t)
	available := false
	monitorCreates := 0
	r.hostClient = interceptor.NewClient(r.hostClient.(client.WithWatch), interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		if _, ok := obj.(*unstructured.Unstructured); ok {
			monitorCreates++
		}
		return c.Create(ctx, obj, opts...)
	}, Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(*unstructured.Unstructured); ok && !available {
			return &meta.NoKindMatchError{GroupKind: serviceMonitorGVK.GroupKind()}
		}
		return c.Get(ctx, key, obj, opts...)
	}})
	result, err := r.Reconcile(ctx, ctrl.Request{})
	assert.NilError(t, err)
	assert.Assert(t, result.RequeueAfter > 0)
	assert.Equal(t, monitorCreates, 0)
	secret := &corev1.Secret{}
	assert.NilError(t, r.hostClient.Get(ctx, client.ObjectKey{Namespace: "host", Name: r.secretName()}, secret))
	token := string(secret.Data[kubeconfig.TokenSecretKey])
	available = true
	_, err = r.Reconcile(ctx, ctrl.Request{})
	assert.NilError(t, err)
	assert.Equal(t, monitorCreates, 1)
	monitor := &unstructured.Unstructured{}
	monitor.SetGroupVersionKind(serviceMonitorGVK)
	assert.NilError(t, r.hostClient.Get(ctx, client.ObjectKey{Namespace: "host", Name: r.monitorName()}, monitor))
	assert.DeepEqual(t, monitor.GetOwnerReferences(), []metav1.OwnerReference{{APIVersion: "v1", Kind: "Secret", Name: secret.Name, UID: secret.UID}})
	assert.NilError(t, r.hostClient.Get(ctx, client.ObjectKeyFromObject(secret), secret))
	assert.Equal(t, string(secret.Data[kubeconfig.TokenSecretKey]), token)
}

// Metrics credentials belong to the control plane, even when synced tenant
// resources deliberately outlive it (setOwner=false or namespace sync).
func TestMetricsSecretOwnership(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		setOwner, namespaceSync bool
	}{
		{name: "default", setOwner: true},
		{name: "setOwner disabled"},
		{name: "namespace sync", setOwner: true, namespaceSync: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := testReconciler(t)
			r.config.Experimental.SyncSettings.SetOwner = tc.setOwner
			r.config.Sync.ToHost.Namespaces.Enabled = tc.namespaceSync
			previousOwner := translate.Owner
			translate.Owner = nil
			t.Cleanup(func() { translate.Owner = previousOwner })
			if tc.setOwner && !tc.namespaceSync {
				translate.Owner = &corev1.Service{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"}, ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "host", UID: types.UID("service-uid")}}
			}
			ctx := context.Background()
			assert.NilError(t, r.reconcile(ctx))
			secret := &corev1.Secret{}
			key := client.ObjectKey{Namespace: "host", Name: r.secretName()}
			assert.NilError(t, r.hostClient.Get(ctx, key, secret))
			wantOwner := []metav1.OwnerReference{{APIVersion: "v1", Kind: "Service", Name: "test", UID: types.UID("service-uid")}}
			assert.DeepEqual(t, secret.OwnerReferences, wantOwner)
			uid := secret.UID
			// Upgrade an existing credential Secret left unowned by older code.
			secret.OwnerReferences = nil
			assert.NilError(t, r.hostClient.Update(ctx, secret))
			assert.NilError(t, r.reconcile(ctx))
			assert.NilError(t, r.hostClient.Get(ctx, key, secret))
			assert.Equal(t, secret.UID, uid)
			assert.DeepEqual(t, secret.OwnerReferences, wantOwner)
			assert.Equal(t, string(secret.Data[kubeconfig.TokenSecretKey]), "scoped-token")
		})
	}
}
