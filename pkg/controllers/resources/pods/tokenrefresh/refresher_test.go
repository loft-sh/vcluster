package tokenrefresh

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/loft-sh/vcluster/pkg/config"
	"github.com/loft-sh/vcluster/pkg/controllers/resources/pods/token"
	podtranslate "github.com/loft-sh/vcluster/pkg/controllers/resources/pods/translate"
	"github.com/loft-sh/vcluster/pkg/scheme"
	syncertesting "github.com/loft-sh/vcluster/pkg/syncer/testing"
	testingutil "github.com/loft-sh/vcluster/pkg/util/testing"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	"gotest.tools/assert"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	podName       = "web"
	podNamespace  = "team"
	podUID        = types.UID("web-uid")
	hostPodUID    = types.UID("host-pod-uid")
	volumeName    = "kube-api-access-abcde"
	tokenKey      = podtranslate.ServiceAccountTokenAnnotation + "abcdefgh"
	tokenSecret   = "web-sa-token-x-team-x-suffix"
	tenYears      = 87600 * time.Hour
	hostNamespace = testingutil.DefaultTestTargetNamespace
)

// podLifetime is the token lifetime of the test projection. It is not
// token.InjectedExpirationSeconds, thus the refresher requests this lifetime.
const podLifetime = time.Duration(token.DefaultExpirationSeconds) * time.Second

var now = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

// testToken returns an unsigned JWT that was issued at issued and expires
// after lifetime.
func testToken(t *testing.T, issued time.Time, lifetime time.Duration) string {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"iat": issued.Unix(), "exp": issued.Add(lifetime).Unix()})
	assert.NilError(t, err)
	return base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`)) + "." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

func virtualPod() *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: podName, Namespace: podNamespace, UID: podUID},
		Spec: corev1.PodSpec{
			ServiceAccountName: "builder",
			Volumes: []corev1.Volume{{
				Name: volumeName,
				VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
					Sources: []corev1.VolumeProjection{
						{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token", ExpirationSeconds: ptr.To(int64(podLifetime / time.Second))}},
						{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "kube-root-ca.crt"}}},
					},
				}},
			}},
		},
	}
}

// terminatingVirtualPod returns the virtual test pod in deletion. The fake
// client keeps such a pod only if it has a finalizer.
func terminatingVirtualPod() *corev1.Pod {
	pod := virtualPod()
	pod.DeletionTimestamp = ptr.To(metav1.NewTime(now))
	pod.Finalizers = []string{"test.vcluster.loft.sh/keep"}
	return pod
}

func hostPod(source corev1.VolumeProjection, annotations map[string]string) *corev1.Pod {
	name := translate.Default.HostName(nil, podName, podNamespace).Name
	podAnnotations := map[string]string{
		translate.NameAnnotation:          podName,
		translate.NamespaceAnnotation:     podNamespace,
		translate.KindAnnotation:          corev1.SchemeGroupVersion.WithKind("Pod").String(),
		translate.HostNameAnnotation:      name,
		translate.HostNamespaceAnnotation: hostNamespace,
		translate.UIDAnnotation:           string(podUID),
		podtranslate.UIDAnnotation:        string(podUID),
	}
	maps.Copy(podAnnotations, annotations)

	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   hostNamespace,
			UID:         hostPodUID,
			Annotations: podAnnotations,
			Labels: map[string]string{
				translate.MarkerLabel:    translate.VClusterName,
				translate.NamespaceLabel: podNamespace,
			},
		},
		Spec: corev1.PodSpec{
			Volumes: []corev1.Volume{{
				Name: volumeName,
				VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
					Sources: []corev1.VolumeProjection{
						source,
						{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "kube-root-ca.crt-x-team-x-suffix"}}},
					},
				}},
			}},
		},
	}
}

func annotationSource() corev1.VolumeProjection {
	return corev1.VolumeProjection{DownwardAPI: &corev1.DownwardAPIProjection{
		Items: []corev1.DownwardAPIVolumeFile{{
			Path:     "token",
			FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.annotations['" + tokenKey + "']"},
		}},
	}}
}

func secretSource() corev1.VolumeProjection {
	return corev1.VolumeProjection{Secret: &corev1.SecretProjection{
		LocalObjectReference: corev1.LocalObjectReference{Name: tokenSecret},
		Items:                []corev1.KeyToPath{{Key: volumeName, Path: "token"}},
	}}
}

// tokenSecretWith returns the token secret of the host test pod with value as
// its token. The secret has the annotations that the translator sets, and
// the host pod is its owner.
func tokenSecretWith(value string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            tokenSecret,
			Namespace:       hostNamespace,
			Annotations:     translatorAnnotations(),
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: "web-x-team-x-suffix", UID: hostPodUID}},
		},
		Data: map[string][]byte{volumeName: []byte(value), "other": []byte("keep")},
	}
}

type fixture struct {
	refresher     *Refresher
	hostClient    client.Client
	virtualClient client.Client
	requests      []*authenticationv1.TokenRequest
	tokenError    error

	// tokenErrorFor returns the error for one token request. A nil function
	// or a nil error gives a token.
	tokenErrorFor func(*authenticationv1.TokenRequest) error

	// attempts is the number of token requests. It includes the requests
	// that get tokenError.
	attempts int
}

// secretErrorClient is a host client that fails each read of a secret.
type secretErrorClient struct {
	client.Client
}

func (c secretErrorClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*corev1.Secret); ok {
		return errors.New("host API server is not available")
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func newFixture(t *testing.T, startedAt time.Time, configure func(*config.VirtualClusterConfig), hostObjects []runtime.Object, virtualObjects []runtime.Object) *fixture {
	t.Helper()
	f := &fixture{}
	pClient := testingutil.NewFakeClient(scheme.Scheme, hostObjects...)
	vClient := testingutil.NewFakeClient(scheme.Scheme, virtualObjects...)
	vConfig := testingutil.NewFakeConfig()
	if configure != nil {
		configure(vConfig)
	}
	registerCtx := syncertesting.NewFakeRegisterContext(vConfig, pClient, vClient)

	clientset := fake.NewClientset()
	clientset.PrependReactor("create", "serviceaccounts", func(action k8stesting.Action) (bool, runtime.Object, error) {
		f.attempts++
		if f.tokenError != nil {
			return true, nil, f.tokenError
		}
		request := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenRequest).DeepCopy()
		if f.tokenErrorFor != nil {
			if err := f.tokenErrorFor(request); err != nil {
				return true, nil, err
			}
		}
		f.requests = append(f.requests, request)
		request.Status.Token = testToken(t, now, time.Duration(*request.Spec.ExpirationSeconds)*time.Second)
		return true, request, nil
	})

	f.refresher = New(registerCtx, clientset)
	f.refresher.now = func() time.Time { return now }
	f.refresher.startedAt = startedAt
	f.hostClient = pClient
	f.virtualClient = vClient
	return f
}

func (f *fixture) reconcile(t *testing.T) ctrl.Result {
	t.Helper()
	name := translate.Default.HostName(nil, podName, podNamespace).Name
	result, err := f.refresher.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: hostNamespace, Name: name}})
	assert.NilError(t, err)
	return result
}

func (f *fixture) annotationToken(t *testing.T) string {
	t.Helper()
	pod := &corev1.Pod{}
	assert.NilError(t, f.hostClient.Get(context.Background(), types.NamespacedName{Namespace: hostNamespace, Name: translate.Default.HostName(nil, podName, podNamespace).Name}, pod))
	return pod.Annotations[tokenKey]
}

// storedToken returns the token that the test pod keeps in its annotation or,
// in secret mode, in its token secret. It returns an empty string if the
// secret does not exist.
func (f *fixture) storedToken(t *testing.T, secretMode bool) string {
	t.Helper()
	if !secretMode {
		return f.annotationToken(t)
	}

	secret := &corev1.Secret{}
	err := f.hostClient.Get(context.Background(), types.NamespacedName{Namespace: hostNamespace, Name: tokenSecret}, secret)
	assert.NilError(t, client.IgnoreNotFound(err))
	return string(secret.Data[volumeName])
}

// refreshAt returns the time when the refresher replaces a token of the test
// pod that it issued at issued.
func refreshAt(issued time.Time) time.Time {
	fraction := refreshFractionMin + refreshFractionSpread*uidShare(podUID)
	return issued.Add(time.Duration(float64(podLifetime) * fraction))
}

func TestRefreshAnnotationToken(t *testing.T) {
	legacyAt := now.Add(time.Duration(float64(legacySpread) * uidShare(podUID)))
	assert.Assert(t, legacyAt.After(now), "the test pod UID must not give a zero legacy delay")

	testCases := []struct {
		name         string
		token        string
		startedAt    time.Time
		configure    func(*config.VirtualClusterConfig)
		wantRefresh  bool
		wantRequeue  time.Duration
		wantLifetime time.Duration
	}{
		{
			name:        "ten year token after the spread window",
			token:       testToken(t, now.Add(-24*time.Hour), tenYears),
			startedAt:   now.Add(-time.Hour),
			wantRefresh: true,
			wantRequeue: refreshAt(now).Sub(now),
		},
		{
			name:        "ten year token in the spread window",
			token:       testToken(t, now.Add(-24*time.Hour), tenYears),
			startedAt:   now,
			wantRefresh: false,
			wantRequeue: legacyAt.Sub(now),
		},
		{
			name:        "token before its refresh time",
			token:       testToken(t, now.Add(-10*time.Minute), podLifetime),
			startedAt:   now.Add(-time.Hour),
			wantRefresh: false,
			wantRequeue: refreshAt(now.Add(-10 * time.Minute)).Sub(now),
		},
		{
			name:        "token after its refresh time",
			token:       testToken(t, now.Add(-50*time.Minute), podLifetime),
			startedAt:   now.Add(-time.Hour),
			wantRefresh: true,
			wantRequeue: refreshAt(now).Sub(now),
		},
		{
			name:        "missing token",
			token:       "",
			startedAt:   now.Add(-time.Hour),
			wantRefresh: true,
			wantRequeue: refreshAt(now).Sub(now),
		},
		{
			name:      "annotation pod after the switch to secrets",
			token:     testToken(t, now.Add(-24*time.Hour), tenYears),
			startedAt: now.Add(-time.Hour),
			configure: func(c *config.VirtualClusterConfig) {
				c.Sync.ToHost.Pods.UseSecretsForSATokens = true
			},
			wantRefresh: true,
			wantRequeue: refreshAt(now).Sub(now),
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			annotations := map[string]string{}
			if testCase.token != "" {
				annotations[tokenKey] = testCase.token
			}
			f := newFixture(t, testCase.startedAt, testCase.configure,
				[]runtime.Object{hostPod(annotationSource(), annotations)},
				[]runtime.Object{virtualPod()},
			)

			result := f.reconcile(t)
			assert.Equal(t, result.RequeueAfter, testCase.wantRequeue)

			if !testCase.wantRefresh {
				assert.Equal(t, len(f.requests), 0)
				assert.Equal(t, f.annotationToken(t), testCase.token)
				return
			}

			assert.Equal(t, len(f.requests), 1)
			request := f.requests[0]
			assert.Equal(t, *request.Spec.ExpirationSeconds, int64(podLifetime/time.Second))
			assert.DeepEqual(t, *request.Spec.BoundObjectRef, authenticationv1.BoundObjectReference{APIVersion: "v1", Kind: "Pod", Name: podName, UID: podUID})

			claims, err := token.ParseClaims(f.annotationToken(t))
			assert.NilError(t, err)
			assert.Equal(t, claims.Expiry.Sub(claims.IssuedAt), podLifetime)
		})
	}
}

// TestRefreshLegacyTokenDeadline makes sure that the legacy spread does not
// keep a legacy token past its own due time. The refresher replaces a legacy
// token at the legacy time of the pod or at the due time from its claims,
// whichever comes first.
func TestRefreshLegacyTokenDeadline(t *testing.T) {
	const shortLifetime = 600 * time.Second
	legacyAt := now.Add(time.Duration(float64(legacySpread) * uidShare(podUID)))
	assert.Assert(t, legacyAt.After(now), "the test pod UID must not give a zero legacy delay")

	testCases := []struct {
		name        string
		token       string
		lifetime    time.Duration
		wantRefresh bool
		wantRequeue time.Duration
	}{
		{
			// The projection requests ten minutes. The token of an older
			// version has one hour, thus it is a legacy token.
			name:        "legacy token with sixty seconds left",
			token:       testToken(t, now.Add(-59*time.Minute), time.Hour),
			lifetime:    shortLifetime,
			wantRefresh: true,
			wantRequeue: 6 * time.Minute,
		},
		{
			name:        "expired legacy token",
			token:       testToken(t, now.Add(-65*time.Minute), time.Hour),
			lifetime:    shortLifetime,
			wantRefresh: true,
			wantRequeue: 6 * time.Minute,
		},
		{
			name:        "ten year token keeps the legacy spread",
			token:       testToken(t, now.Add(-24*time.Hour), tenYears),
			lifetime:    podLifetime,
			wantRequeue: legacyAt.Sub(now),
		},
		{
			// An API server with a maximum token lifetime of one day gave the
			// ten year request of an older version one day.
			name:        "legacy token that the API server made shorter and expires soon",
			token:       testToken(t, now.Add(-23*time.Hour-55*time.Minute), 24*time.Hour),
			lifetime:    podLifetime,
			wantRefresh: true,
			wantRequeue: refreshAt(now).Sub(now),
		},
		{
			name:        "legacy token that the API server made shorter keeps the legacy spread",
			token:       testToken(t, now.Add(-time.Hour), 24*time.Hour),
			lifetime:    podLifetime,
			wantRequeue: legacyAt.Sub(now),
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			vPod := virtualPod()
			vPod.Spec.Volumes[0].Projected.Sources[0].ServiceAccountToken.ExpirationSeconds = ptr.To(int64(testCase.lifetime / time.Second))
			f := newFixture(t, now, nil,
				[]runtime.Object{hostPod(annotationSource(), map[string]string{tokenKey: testCase.token})},
				[]runtime.Object{vPod},
			)

			result := f.reconcile(t)
			assert.Equal(t, result.RequeueAfter, testCase.wantRequeue)
			if !testCase.wantRefresh {
				assert.Equal(t, f.attempts, 0)
				assert.Equal(t, f.annotationToken(t), testCase.token)
				return
			}

			assert.Equal(t, f.attempts, 1)
			assert.Equal(t, *f.requests[0].Spec.ExpirationSeconds, int64(testCase.lifetime/time.Second))
			assert.Equal(t, f.annotationToken(t), f.requests[0].Status.Token)
		})
	}
}

// TestRefreshInjectedVolumeToken makes sure that the token of the injected
// kube-api-access volume lives one day. The refresher replaces it after 70
// to 80 percent of one day, and a one day token is not a legacy token.
func TestRefreshInjectedVolumeToken(t *testing.T) {
	const day = 24 * time.Hour
	dueAt := func(issued time.Time) time.Time {
		return issued.Add(time.Duration(float64(day) * refreshFraction(podUID)))
	}

	testCases := []struct {
		name        string
		token       string
		wantRefresh bool
		wantRequeue time.Duration
	}{
		{
			name:        "ten year token after the spread window",
			token:       testToken(t, now.Add(-24*time.Hour), tenYears),
			wantRefresh: true,
			wantRequeue: dueAt(now).Sub(now),
		},
		{
			name:        "one day token before its refresh time",
			token:       testToken(t, now.Add(-10*time.Hour), day),
			wantRefresh: false,
			wantRequeue: dueAt(now.Add(-10 * time.Hour)).Sub(now),
		},
		{
			name:        "one day token after its refresh time",
			token:       testToken(t, now.Add(-20*time.Hour), day),
			wantRefresh: true,
			wantRequeue: dueAt(now).Sub(now),
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			vPod := virtualPod()
			vPod.Spec.Volumes[0].Projected.Sources[0].ServiceAccountToken.ExpirationSeconds = ptr.To(token.InjectedExpirationSeconds)
			f := newFixture(t, now.Add(-time.Hour), nil,
				[]runtime.Object{hostPod(annotationSource(), map[string]string{tokenKey: testCase.token})},
				[]runtime.Object{vPod},
			)

			assert.Equal(t, f.reconcile(t).RequeueAfter, testCase.wantRequeue)
			if !testCase.wantRefresh {
				assert.Equal(t, f.attempts, 0)
				assert.Equal(t, f.annotationToken(t), testCase.token)
				return
			}

			assert.Equal(t, f.attempts, 1)
			assert.Equal(t, *f.requests[0].Spec.ExpirationSeconds, int64(day/time.Second))
			claims, err := token.ParseClaims(f.annotationToken(t))
			assert.NilError(t, err)
			assert.Equal(t, claims.Expiry.Sub(claims.IssuedAt), day)
		})
	}
}

func TestRefreshSecretToken(t *testing.T) {
	t.Run("ten year token", func(t *testing.T) {
		f := newFixture(t, now.Add(-time.Hour), nil,
			[]runtime.Object{hostPod(secretSource(), nil), tokenSecretWith(testToken(t, now.Add(-24*time.Hour), tenYears))},
			[]runtime.Object{virtualPod()},
		)

		result := f.reconcile(t)
		assert.Equal(t, result.RequeueAfter, refreshAt(now).Sub(now))
		assert.Equal(t, len(f.requests), 1)

		secret := &corev1.Secret{}
		assert.NilError(t, f.hostClient.Get(context.Background(), types.NamespacedName{Namespace: hostNamespace, Name: tokenSecret}, secret))
		claims, err := token.ParseClaims(string(secret.Data[volumeName]))
		assert.NilError(t, err)
		assert.Equal(t, claims.Expiry.Sub(claims.IssuedAt), podLifetime)
		assert.Equal(t, string(secret.Data["other"]), "keep")
		assert.DeepEqual(t, secret.OwnerReferences, tokenSecretWith("").OwnerReferences)
	})

	t.Run("missing secret", func(t *testing.T) {
		f := newFixture(t, now.Add(-time.Hour), nil,
			[]runtime.Object{hostPod(secretSource(), nil)},
			[]runtime.Object{virtualPod()},
		)

		// The refresher cannot replace the token. It tries the pod again.
		result := f.reconcile(t)
		assert.Equal(t, result, ctrl.Result{RequeueAfter: retryInterval})
		assert.Equal(t, len(f.requests), 0)

		// A new secret has a token that is due. The refresher replaces it.
		assert.NilError(t, f.hostClient.Create(context.Background(), tokenSecretWith(testToken(t, now.Add(-50*time.Minute), podLifetime))))
		result = f.reconcile(t)
		assert.Equal(t, result.RequeueAfter, refreshAt(now).Sub(now))
		assert.Equal(t, len(f.requests), 1)

		secret := &corev1.Secret{}
		assert.NilError(t, f.hostClient.Get(context.Background(), types.NamespacedName{Namespace: hostNamespace, Name: tokenSecret}, secret))
		claims, err := token.ParseClaims(string(secret.Data[volumeName]))
		assert.NilError(t, err)
		assert.Assert(t, claims.IssuedAt.Equal(now), "the secret must hold the new token, got a token from %s", claims.IssuedAt)
	})
}

// TestRefreshSharedSecretKey uses a pod with two token projections in one
// volume. The translator writes the tokens of one volume to one secret key,
// thus the key holds the token of the last projection.
func TestRefreshSharedSecretKey(t *testing.T) {
	const shortLifetime = 10 * time.Minute

	testCases := []struct {
		name        string
		issued      time.Time
		wantRefresh bool
	}{
		{name: "token before its refresh time", issued: now.Add(-10 * time.Minute)},
		{name: "token after its refresh time", issued: now.Add(-50 * time.Minute), wantRefresh: true},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			vPod := virtualPod()
			volume := vPod.Spec.Volumes[0].Projected
			volume.Sources[0].ServiceAccountToken.ExpirationSeconds = ptr.To(int64(shortLifetime / time.Second))
			volume.Sources = append(volume.Sources, corev1.VolumeProjection{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
				Path:              "vault-token",
				Audience:          "vault",
				ExpirationSeconds: ptr.To(int64(podLifetime / time.Second)),
			}})

			vaultSource := secretSource()
			vaultSource.Secret.Items[0].Path = "vault-token"
			pPod := hostPod(secretSource(), nil)
			pPod.Spec.Volumes[0].Projected.Sources = append(pPod.Spec.Volumes[0].Projected.Sources, vaultSource)

			f := newFixture(t, now.Add(-time.Hour), nil,
				[]runtime.Object{pPod, tokenSecretWith(testToken(t, testCase.issued, podLifetime))},
				[]runtime.Object{vPod},
			)

			result := f.reconcile(t)
			if !testCase.wantRefresh {
				// The refresher must not request a token for the first
				// projection. That token would replace the token of the last
				// projection.
				assert.Equal(t, result.RequeueAfter, refreshAt(testCase.issued).Sub(now))
				assert.Equal(t, len(f.requests), 0)
				return
			}

			assert.Equal(t, result.RequeueAfter, refreshAt(now).Sub(now))
			assert.Equal(t, len(f.requests), 1)
			assert.DeepEqual(t, f.requests[0].Spec.Audiences, []string{"vault"})
			assert.Equal(t, *f.requests[0].Spec.ExpirationSeconds, int64(podLifetime/time.Second))
		})
	}
}

// TestReconcilePodPhase makes sure that the refresher keeps the tokens of a
// pod current only while the containers of the pod can run.
func TestReconcilePodPhase(t *testing.T) {
	dueToken := testToken(t, now.Add(-50*time.Minute), podLifetime)

	testCases := []struct {
		phase       corev1.PodPhase
		wantRefresh bool
	}{
		{phase: corev1.PodPending, wantRefresh: true},
		{phase: corev1.PodRunning, wantRefresh: true},
		{phase: corev1.PodUnknown, wantRefresh: true},
		{phase: corev1.PodSucceeded},
		{phase: corev1.PodFailed},
	}

	for _, testCase := range testCases {
		t.Run(string(testCase.phase), func(t *testing.T) {
			pPod := hostPod(annotationSource(), map[string]string{tokenKey: dueToken})
			pPod.Status.Phase = testCase.phase
			f := newFixture(t, now.Add(-time.Hour), nil, []runtime.Object{pPod}, []runtime.Object{virtualPod()})

			result := f.reconcile(t)
			if !testCase.wantRefresh {
				// The containers of this pod do not start again, thus the
				// refresher does not requeue the pod.
				assert.Equal(t, result, ctrl.Result{})
				assert.Equal(t, len(f.requests), 0)
				assert.Equal(t, f.annotationToken(t), dueToken)
				return
			}

			assert.Equal(t, result.RequeueAfter, refreshAt(now).Sub(now))
			assert.Equal(t, len(f.requests), 1)
		})
	}
}

// TestReconcileFinishedPod makes sure that the refresher replaces the legacy
// token of a pod in a terminal phase one time. A legacy token stays valid
// while the virtual pod exists, thus the refresher must not keep it.
func TestReconcileFinishedPod(t *testing.T) {
	legacyToken := testToken(t, now.Add(-24*time.Hour), tenYears)
	legacyAt := now.Add(time.Duration(float64(legacySpread) * uidShare(podUID)))

	testCases := []struct {
		name        string
		secretMode  bool
		token       string
		startedAt   time.Time
		tokenError  error
		wantRefresh bool
		wantResult  ctrl.Result
	}{
		{
			name:        "ten year token after the spread window",
			token:       legacyToken,
			startedAt:   now.Add(-time.Hour),
			wantRefresh: true,
		},
		{
			name:       "ten year token in the spread window",
			token:      legacyToken,
			startedAt:  now,
			wantResult: ctrl.Result{RequeueAfter: legacyAt.Sub(now)},
		},
		{
			name:       "ten year token and a token error",
			token:      legacyToken,
			startedAt:  now.Add(-time.Hour),
			tokenError: errors.New("virtual API server is not available"),
			wantResult: ctrl.Result{RequeueAfter: retryInterval},
		},
		{
			// The API server refuses the token of a service account that
			// does not exist, thus the refresher stops.
			name:       "ten year token and no service account",
			token:      legacyToken,
			startedAt:  now.Add(-time.Hour),
			tokenError: kerrors.NewNotFound(corev1.Resource("serviceaccounts"), "builder"),
		},
		{
			name:      "missing token",
			startedAt: now.Add(-time.Hour),
		},
		{
			name:        "ten year token in a secret",
			secretMode:  true,
			token:       legacyToken,
			startedAt:   now.Add(-time.Hour),
			wantRefresh: true,
		},
		{
			name:       "missing secret",
			secretMode: true,
			startedAt:  now.Add(-time.Hour),
		},
	}

	for _, phase := range []corev1.PodPhase{corev1.PodSucceeded, corev1.PodFailed} {
		for _, testCase := range testCases {
			t.Run(string(phase)+"/"+testCase.name, func(t *testing.T) {
				f := newFixture(t, testCase.startedAt, nil, finishedPodObjects(phase, testCase.secretMode, testCase.token), []runtime.Object{virtualPod()})
				f.tokenError = testCase.tokenError

				result := f.reconcile(t)
				assert.Equal(t, result, testCase.wantResult)
				if !testCase.wantRefresh {
					wantAttempts := 0
					if testCase.tokenError != nil {
						wantAttempts = 1
					}
					assert.Equal(t, f.attempts, wantAttempts)
					assert.Equal(t, f.storedToken(t, testCase.secretMode), testCase.token)
					return
				}

				assert.Equal(t, f.attempts, 1)
				claims, err := token.ParseClaims(f.storedToken(t, testCase.secretMode))
				assert.NilError(t, err)
				assert.Equal(t, claims.Expiry.Sub(claims.IssuedAt), podLifetime)

				// The new token is not a legacy token, thus the refresher
				// does not replace it again.
				assert.Equal(t, f.reconcile(t), ctrl.Result{})
				assert.Equal(t, f.attempts, 1)
			})
		}
	}
}

// TestReconcileFinishedPodWithTwoTokens makes sure that the refresher
// replaces only the legacy token of a pod in a terminal phase.
func TestReconcileFinishedPodWithTwoTokens(t *testing.T) {
	const vaultKey = podtranslate.ServiceAccountTokenAnnotation + "ijklmnop"
	legacyToken := testToken(t, now.Add(-24*time.Hour), tenYears)
	dueToken := testToken(t, now.Add(-50*time.Minute), podLifetime)

	for _, phase := range []corev1.PodPhase{corev1.PodSucceeded, corev1.PodFailed} {
		t.Run(string(phase), func(t *testing.T) {
			vPod := virtualPod()
			volume := vPod.Spec.Volumes[0].Projected
			volume.Sources = append(volume.Sources, corev1.VolumeProjection{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
				Path:              "vault-token",
				Audience:          "vault",
				ExpirationSeconds: ptr.To(int64(podLifetime / time.Second)),
			}})

			vaultSource := annotationSource()
			vaultSource.DownwardAPI.Items[0].Path = "vault-token"
			vaultSource.DownwardAPI.Items[0].FieldRef.FieldPath = "metadata.annotations['" + vaultKey + "']"
			pPod := hostPod(annotationSource(), map[string]string{tokenKey: legacyToken, vaultKey: dueToken})
			pPod.Spec.Volumes[0].Projected.Sources = append(pPod.Spec.Volumes[0].Projected.Sources, vaultSource)
			pPod.Status.Phase = phase
			f := newFixture(t, now.Add(-time.Hour), nil, []runtime.Object{pPod}, []runtime.Object{vPod})

			assert.Equal(t, f.reconcile(t), ctrl.Result{})
			assert.Equal(t, f.attempts, 1)
			assert.Assert(t, len(f.requests[0].Spec.Audiences) > 1, "the request must be for the default token, got audiences %v", f.requests[0].Spec.Audiences)

			pod := &corev1.Pod{}
			assert.NilError(t, f.hostClient.Get(context.Background(), client.ObjectKeyFromObject(pPod), pod))
			claims, err := token.ParseClaims(pod.Annotations[tokenKey])
			assert.NilError(t, err)
			assert.Equal(t, claims.Expiry.Sub(claims.IssuedAt), podLifetime)
			assert.Equal(t, pod.Annotations[vaultKey], dueToken)
		})
	}
}

// TestReconcileFinishedPodInSpreadWindow makes sure that the requeue of a
// finished pod in the spread window leads to the replacement of its legacy
// token.
func TestReconcileFinishedPodInSpreadWindow(t *testing.T) {
	legacyToken := testToken(t, now.Add(-24*time.Hour), tenYears)
	f := newFixture(t, now, nil, finishedPodObjects(corev1.PodSucceeded, false, legacyToken), []runtime.Object{virtualPod()})

	result := f.reconcile(t)
	assert.Assert(t, result.RequeueAfter > 0)
	assert.Equal(t, f.attempts, 0)

	// The work queue starts the next reconcile after RequeueAfter. This is
	// the legacy time of the pod.
	f.refresher.now = func() time.Time { return now.Add(result.RequeueAfter) }
	assert.Equal(t, f.reconcile(t), ctrl.Result{})
	assert.Equal(t, f.attempts, 1)
	claims, err := token.ParseClaims(f.annotationToken(t))
	assert.NilError(t, err)
	assert.Equal(t, claims.Expiry.Sub(claims.IssuedAt), podLifetime)
}

// TestReconcileFinishedPodWithoutVirtualPod makes sure that the refresher
// stops for a finished pod that has no usable virtual pod. The refresher must
// not request a token for a different virtual pod or for one in deletion.
func TestReconcileFinishedPodWithoutVirtualPod(t *testing.T) {
	legacyToken := testToken(t, now.Add(-24*time.Hour), tenYears)
	otherPod := virtualPod()
	otherPod.UID = "other-uid"

	testCases := []struct {
		name           string
		virtualObjects []runtime.Object
	}{
		{name: "virtual pod is not in the cache"},
		{name: "host pod belongs to another virtual pod", virtualObjects: []runtime.Object{otherPod}},
		{name: "virtual pod is in deletion", virtualObjects: []runtime.Object{terminatingVirtualPod()}},
	}

	for _, phase := range []corev1.PodPhase{corev1.PodSucceeded, corev1.PodFailed} {
		for _, testCase := range testCases {
			t.Run(string(phase)+"/"+testCase.name, func(t *testing.T) {
				f := newFixture(t, now.Add(-time.Hour), nil, finishedPodObjects(phase, false, legacyToken), testCase.virtualObjects)

				assert.Equal(t, f.reconcile(t), ctrl.Result{})
				assert.Equal(t, f.attempts, 0)
				assert.Equal(t, f.annotationToken(t), legacyToken)
			})
		}
	}
}

// TestReconcileFinishedPodRetriesSecretError makes sure that the refresher
// tries a finished pod again if it cannot read the token secret. A stop
// would keep a legacy token in the secret.
func TestReconcileFinishedPodRetriesSecretError(t *testing.T) {
	legacyToken := testToken(t, now.Add(-24*time.Hour), tenYears)
	f := newFixture(t, now.Add(-time.Hour), nil, finishedPodObjects(corev1.PodSucceeded, true, legacyToken), []runtime.Object{virtualPod()})
	f.refresher.hostClient = secretErrorClient{Client: f.refresher.hostClient}

	assert.Equal(t, f.reconcile(t), ctrl.Result{RequeueAfter: retryInterval})
	assert.Equal(t, f.attempts, 0)
	assert.Equal(t, f.storedToken(t, true), legacyToken)
}

// finishedPodObjects returns the host objects of a test pod in phase. The pod
// keeps token in an annotation or, in secret mode, in its token secret. An
// empty token gives a pod without the annotation or without the secret.
func finishedPodObjects(phase corev1.PodPhase, secretMode bool, token string) []runtime.Object {
	source, annotations := annotationSource(), map[string]string{}
	var objects []runtime.Object
	switch {
	case secretMode && token != "":
		source, objects = secretSource(), append(objects, tokenSecretWith(token))
	case secretMode:
		source = secretSource()
	case token != "":
		annotations[tokenKey] = token
	}

	pPod := hostPod(source, annotations)
	pPod.Status.Phase = phase
	return append(objects, pPod)
}

func TestReconcileWithoutRefresh(t *testing.T) {
	legacyToken := testToken(t, now.Add(-24*time.Hour), tenYears)
	otherPod := virtualPod()
	otherPod.UID = "other-uid"
	noTokenPod := virtualPod()
	noTokenPod.Spec.Volumes[0].Projected.Sources[0] = corev1.VolumeProjection{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "settings"}}}

	testCases := []struct {
		name           string
		virtualObjects []runtime.Object
		wantResult     ctrl.Result
	}{
		{
			name:       "virtual pod is not in the cache",
			wantResult: ctrl.Result{RequeueAfter: retryInterval},
		},
		{
			name:           "host pod belongs to another virtual pod",
			virtualObjects: []runtime.Object{otherPod},
			wantResult:     ctrl.Result{RequeueAfter: retryInterval},
		},
		{
			name:           "virtual pod is in deletion",
			virtualObjects: []runtime.Object{terminatingVirtualPod()},
			wantResult:     ctrl.Result{RequeueAfter: retryInterval},
		},
		{
			name:           "virtual pod has no token projection",
			virtualObjects: []runtime.Object{noTokenPod},
			wantResult:     ctrl.Result{},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			f := newFixture(t, now.Add(-time.Hour), nil,
				[]runtime.Object{hostPod(annotationSource(), map[string]string{tokenKey: legacyToken})},
				testCase.virtualObjects,
			)

			result := f.reconcile(t)
			assert.Equal(t, result, testCase.wantResult)
			assert.Equal(t, len(f.requests), 0)
			assert.Equal(t, f.annotationToken(t), legacyToken)
		})
	}
}

// TestReconcileRetriesTokenError makes sure that the refresher tries a pod
// that is not finished again after each token error. A new service account
// with the same name can give a token to the containers of the pod.
func TestReconcileRetriesTokenError(t *testing.T) {
	legacyToken := testToken(t, now.Add(-24*time.Hour), tenYears)

	testCases := []struct {
		name       string
		tokenError error
	}{
		{name: "virtual API server is not available", tokenError: errors.New("virtual API server is not available")},
		{name: "service account does not exist", tokenError: kerrors.NewNotFound(corev1.Resource("serviceaccounts"), "builder")},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			f := newFixture(t, now.Add(-time.Hour), nil,
				[]runtime.Object{hostPod(annotationSource(), map[string]string{tokenKey: legacyToken})},
				[]runtime.Object{virtualPod()},
			)
			f.tokenError = testCase.tokenError

			result := f.reconcile(t)
			assert.Equal(t, result, ctrl.Result{RequeueAfter: retryInterval})
			assert.Equal(t, f.attempts, 1)
			assert.Equal(t, f.annotationToken(t), legacyToken)
		})
	}
}

func TestReconcileMissingHostPod(t *testing.T) {
	f := newFixture(t, now.Add(-time.Hour), nil, nil, []runtime.Object{virtualPod()})

	result := f.reconcile(t)
	assert.Equal(t, result, ctrl.Result{})
	assert.Equal(t, len(f.requests), 0)
}

func TestIsCandidate(t *testing.T) {
	pClient := testingutil.NewFakeClient(scheme.Scheme)
	vClient := testingutil.NewFakeClient(scheme.Scheme)
	syncCtx := syncertesting.NewFakeRegisterContext(testingutil.NewFakeConfig(), pClient, vClient).ToSyncContext("token-refresher-test")

	withoutVolumes := hostPod(annotationSource(), nil)
	withoutVolumes.Spec.Volumes = nil
	otherNamespace := hostPod(annotationSource(), nil)
	otherNamespace.Namespace = "other"
	notManaged := hostPod(annotationSource(), nil)
	delete(notManaged.Labels, translate.MarkerLabel)

	testCases := []struct {
		name string
		obj  client.Object
		want bool
	}{
		{name: "synced pod with a projected volume", obj: hostPod(annotationSource(), nil), want: true},
		{name: "synced pod without a projected volume", obj: withoutVolumes},
		{name: "pod in another host namespace", obj: otherNamespace},
		{name: "pod that the vCluster does not manage", obj: notManaged},
		{name: "object that is not a pod", obj: tokenSecretWith("")},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			assert.Equal(t, IsCandidate(syncCtx, testCase.obj), testCase.want)
		})
	}
}
