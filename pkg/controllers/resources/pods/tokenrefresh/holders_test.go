package tokenrefresh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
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
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// roundTripFunc is an http.RoundTripper that calls itself.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// tokenManager is a manager whose config sends each request to a fake API
// server that answers TokenRequests with token. The fake API server adds the
// audience to the token of a request that has one audience.
type tokenManager struct {
	ctrl.Manager
	token string
}

func (m tokenManager) GetConfig() *rest.Config {
	// JSON content lets the fake API server decode the request without protobuf.
	return &rest.Config{Host: "https://virtual-cluster.test", ContentConfig: rest.ContentConfig{ContentType: "application/json"}, Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		request := &authenticationv1.TokenRequest{}
		if err := json.NewDecoder(req.Body).Decode(request); err != nil {
			return nil, err
		}
		request.APIVersion = "authentication.k8s.io/v1"
		request.Kind = "TokenRequest"
		request.Status.Token = m.token
		if len(request.Spec.Audiences) == 1 {
			request.Status.Token += "-" + request.Spec.Audiences[0]
		}
		body, err := json.Marshal(request)
		if err != nil {
			return nil, err
		}
		return &http.Response{
			StatusCode: http.StatusCreated,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(body)),
			Request:    req,
		}, nil
	})}
}

// translatedPod returns the host pod that the pod translator makes from
// vPod, the name of the token secret and the host client.
func translatedPod(t *testing.T, vPod *corev1.Pod, useSecrets bool) (*corev1.Pod, string, client.Client) {
	t.Helper()
	pClient := testingutil.NewFakeClient(scheme.Scheme)
	vClient := testingutil.NewFakeClient(scheme.Scheme, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: vPod.Namespace}})
	vConfig := testingutil.NewFakeConfig()
	vConfig.Sync.ToHost.Pods.UseSecretsForSATokens = useSecrets
	registerCtx := syncertesting.NewFakeRegisterContext(vConfig, pClient, vClient)
	registerCtx.VirtualManager = tokenManager{Manager: registerCtx.VirtualManager, token: "translated-token"}

	translator, err := podtranslate.NewTranslator(registerCtx, events.NewFakeRecorder(10))
	assert.NilError(t, err)
	syncCtx := registerCtx.ToSyncContext("token-refresher-test")
	pPod, err := translator.Translate(syncCtx, vPod.DeepCopy(), nil, "10.96.0.10", "10.96.0.1")
	assert.NilError(t, err)

	return pPod, token.SecretNameFromPodName(syncCtx, vPod.Name, vPod.Namespace).Name, pClient
}

// TestFindHoldersInTranslatedPod makes sure that findHolders reads the token
// layout that the pod translator writes. A change of that layout must not
// stop the refresh without a failed test.
func TestFindHoldersInTranslatedPod(t *testing.T) {
	for _, useSecrets := range []bool{false, true} {
		name := "annotation mode"
		if useSecrets {
			name = "secret mode"
		}

		t.Run(name, func(t *testing.T) {
			vPod := virtualPod()
			pPod, secretName, _ := translatedPod(t, vPod, useSecrets)

			holders, unmatched := findHolders(pPod, vPod, secretName)
			assert.Equal(t, unmatched, 0)
			assert.Equal(t, len(holders), 1)
			assert.Equal(t, holders[0].source, vPod.Spec.Volumes[0].Projected.Sources[0].ServiceAccountToken)
			if useSecrets {
				assert.Equal(t, holders[0].secretName, secretName)
				assert.Equal(t, holders[0].secretKey, volumeName)
				return
			}
			assert.Equal(t, pPod.Annotations[holders[0].annotation], "translated-token")
		})
	}
}

// TestRefreshTokenSecretOfTranslatedPod follows the token secret of a new
// pod from the pod translator to the first refresh. It uses the real
// translator and the real owner update of the pod syncer. The host pod keeps
// the UID of the secret that the translator created. Thus a different secret
// with the same name and the same owners does not get a token.
func TestRefreshTokenSecretOfTranslatedPod(t *testing.T) {
	for _, globalOwner := range []bool{false, true} {
		for _, replaced := range []bool{false, true} {
			name := map[bool]string{false: "no global owner", true: "global owner"}[globalOwner] + map[bool]string{false: "", true: "/secret replaced"}[replaced]
			t.Run(name, func(t *testing.T) {
				setGlobalOwner(t, nil)
				if globalOwner {
					setGlobalOwner(t, vclusterService())
				}
				ctx := context.Background()
				vPod := virtualPod()
				f := newFixture(t, now.Add(-time.Hour), func(vConfig *config.VirtualClusterConfig) {
					vConfig.Sync.ToHost.Pods.UseSecretsForSATokens = true
				}, nil, []runtime.Object{vPod, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: vPod.Namespace}}})
				host := f.hostClient.(*testingutil.FakeIndexClient)
				host.Client = testingutil.WithUIDs(host.Client)

				// The translator creates the token secret and the host pod.
				registerCtx := f.refresher.registerCtx
				registerCtx.VirtualManager = tokenManager{Manager: registerCtx.VirtualManager, token: testToken(t, now.Add(-50*time.Minute), podLifetime)}
				translator, err := podtranslate.NewTranslator(registerCtx, events.NewFakeRecorder(10))
				assert.NilError(t, err)
				syncCtx := registerCtx.ToSyncContext("token-refresher-test")
				pPod, err := translator.Translate(syncCtx, vPod.DeepCopy(), nil, "10.96.0.10", "10.96.0.1")
				assert.NilError(t, err)
				assert.NilError(t, host.Create(ctx, pPod))

				secretKey := token.SecretNameFromPodName(syncCtx, vPod.Name, vPod.Namespace)
				secret := &corev1.Secret{}
				assert.NilError(t, host.Get(ctx, secretKey, secret))
				assert.Assert(t, secret.UID != "")
				assert.Equal(t, pPod.Annotations[token.SecretUIDAnnotation], string(secret.UID))
				assert.DeepEqual(t, secret.OwnerReferences, translate.GetOwnerReference(nil))

				if replaced {
					// A different secret takes the name of the token secret.
					// It has the owners of a new token secret.
					assert.NilError(t, host.Delete(ctx, secret))
					secret = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: secretKey.Name, Namespace: secretKey.Namespace, OwnerReferences: translate.GetOwnerReference(nil)}}
					assert.NilError(t, host.Create(ctx, secret))
				}
				wantOwners := secret.OwnerReferences

				// The pod syncer did not set the host pod as owner yet.
				assert.Equal(t, f.reconcile(t), ctrl.Result{RequeueAfter: retryInterval})
				assert.Equal(t, f.attempts, 0)

				// The pod syncer finds the secret by its name in each sync.
				assert.NilError(t, host.Get(ctx, secretKey, secret))
				assert.NilError(t, token.SetPodAsOwner(ctx, pPod, host, secret))

				result := f.reconcile(t)
				assert.NilError(t, host.Get(ctx, secretKey, secret))
				if replaced {
					assert.Equal(t, result, ctrl.Result{RequeueAfter: retryInterval})
					assert.Equal(t, f.attempts, 0)
					assert.DeepEqual(t, secret.OwnerReferences, wantOwners)
					assert.Equal(t, len(secret.Data), 0)
					return
				}

				assert.Equal(t, result.RequeueAfter, refreshAt(now).Sub(now))
				assert.Equal(t, f.attempts, 1)
				assert.Equal(t, string(secret.Data[volumeName]), f.requests[0].Status.Token)
				assert.DeepEqual(t, secret.OwnerReferences, []metav1.OwnerReference{{APIVersion: "v1", Kind: token.PodKind, Name: pPod.Name, UID: pPod.UID}})
			})
		}
	}
}

// apiServerManager is a manager whose API reader reads from apiServer. The
// client of the manager is the cache, and the cache can show an older state.
type apiServerManager struct {
	ctrl.Manager
	apiServer client.Reader
}

func (m apiServerManager) GetAPIReader() client.Reader {
	return m.apiServer
}

// TestRefreshAfterSecondTranslation makes sure that a host pod keeps its
// token secret when the syncer translates its virtual pod again. The syncer
// does this when its cache does not show the host pod yet. A new secret
// would not have the UID that the host pod keeps, thus the pod would never
// get a new token.
func TestRefreshAfterSecondTranslation(t *testing.T) {
	setGlobalOwner(t, nil)
	ctx := context.Background()
	vPod := virtualPod()
	f := newFixture(t, now.Add(-time.Hour), func(vConfig *config.VirtualClusterConfig) {
		vConfig.Sync.ToHost.Pods.UseSecretsForSATokens = true
	}, nil, []runtime.Object{vPod, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: vPod.Namespace}}})
	host := f.hostClient.(*testingutil.FakeIndexClient)
	host.Client = testingutil.WithUIDs(host.Client)

	// The cache is the host client of the fixture. The API server has the
	// host pod before the cache shows it.
	apiServer := testingutil.NewFakeClient(scheme.Scheme)
	registerCtx := f.refresher.registerCtx
	registerCtx.VirtualManager = tokenManager{Manager: registerCtx.VirtualManager, token: testToken(t, now.Add(-50*time.Minute), podLifetime)}
	registerCtx.HostManager = apiServerManager{Manager: registerCtx.HostManager, apiServer: apiServer}
	translator, err := podtranslate.NewTranslator(registerCtx, events.NewFakeRecorder(10))
	assert.NilError(t, err)
	syncCtx := registerCtx.ToSyncContext("token-refresher-test")
	pPod, err := translator.Translate(syncCtx, vPod.DeepCopy(), nil, "10.96.0.10", "10.96.0.1")
	assert.NilError(t, err)
	assert.NilError(t, apiServer.Create(ctx, pPod.DeepCopy()))

	secretKey := token.SecretNameFromPodName(syncCtx, vPod.Name, vPod.Namespace)
	secret := &corev1.Secret{}
	assert.NilError(t, host.Get(ctx, secretKey, secret))
	firstUID := secret.UID

	// The second translation finds the host pod on the API server. The
	// cache does not show the host pod.
	assert.Assert(t, kerrors.IsNotFound(host.Get(ctx, client.ObjectKeyFromObject(pPod), &corev1.Pod{})))
	_, err = translator.Translate(syncCtx, vPod.DeepCopy(), nil, "10.96.0.10", "10.96.0.1")
	assert.Assert(t, errors.Is(err, token.ErrHostPodExists), "error: %v", err)
	assert.NilError(t, host.Get(ctx, secretKey, secret))
	assert.Equal(t, secret.UID, firstUID)
	assert.Equal(t, pPod.Annotations[token.SecretUIDAnnotation], string(firstUID))

	// The cache shows the host pod, and the pod syncer runs its sync.
	assert.NilError(t, host.Create(ctx, pPod))
	assert.NilError(t, token.SetPodAsOwner(ctx, pPod, host, secret))
	result := f.reconcile(t)
	assert.Equal(t, result.RequeueAfter, refreshAt(now).Sub(now))
	assert.Equal(t, f.attempts, 1)
	assert.NilError(t, host.Get(ctx, secretKey, secret))
	assert.Equal(t, string(secret.Data[volumeName]), f.requests[0].Status.Token)
}

// TestFindHoldersWithSharedSecretKey makes sure that findHolders gives the
// projection whose token the pod translator stores. In secret mode, the pod
// translator writes the tokens of all token projections of a volume to one
// secret key.
func TestFindHoldersWithSharedSecretKey(t *testing.T) {
	vPod := virtualPod()
	volume := vPod.Spec.Volumes[0].Projected
	volume.Sources[0].ServiceAccountToken.Audience = "api"
	volume.Sources = append(volume.Sources, corev1.VolumeProjection{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "vault-token", Audience: "vault"}})

	pPod, secretName, hostClient := translatedPod(t, vPod, true)

	holders, unmatched := findHolders(pPod, vPod, secretName)
	assert.Equal(t, unmatched, 0)
	assert.Equal(t, len(holders), 1)
	assert.Equal(t, holders[0].secretKey, volumeName)

	secret := &corev1.Secret{}
	assert.NilError(t, hostClient.Get(context.Background(), types.NamespacedName{Namespace: pPod.Namespace, Name: secretName}, secret))
	assert.Equal(t, secret.StringData[volumeName], "translated-token-"+holders[0].source.Audience)
}

// TestFindHoldersAfterPatch makes sure that findHolders finds the projection
// of each token when a translate patch changes the host pod volumes.
func TestFindHoldersAfterPatch(t *testing.T) {
	configMapSource := corev1.VolumeProjection{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "patched"}}}
	userSecretSource := corev1.VolumeProjection{Secret: &corev1.SecretProjection{
		LocalObjectReference: corev1.LocalObjectReference{Name: "user-secret"},
		Items:                []corev1.KeyToPath{{Key: volumeName, Path: "token"}},
	}}

	testCases := []struct {
		name          string
		useSecrets    bool
		patch         func(pPod *corev1.Pod)
		wantHolders   int
		wantUnmatched int
	}{
		{
			name: "source added before the token",
			patch: func(pPod *corev1.Pod) {
				sources := pPod.Spec.Volumes[0].Projected.Sources
				pPod.Spec.Volumes[0].Projected.Sources = append([]corev1.VolumeProjection{configMapSource}, sources...)
			},
			wantHolders: 1,
		},
		{
			name:       "sources in reverse order in secret mode",
			useSecrets: true,
			patch: func(pPod *corev1.Pod) {
				sources := pPod.Spec.Volumes[0].Projected.Sources
				for i, j := 0, len(sources)-1; i < j; i, j = i+1, j-1 {
					sources[i], sources[j] = sources[j], sources[i]
				}
			},
			wantHolders: 1,
		},
		{
			name: "host volume with a new name",
			patch: func(pPod *corev1.Pod) {
				pPod.Spec.Volumes[0].Name = "renamed"
			},
			wantUnmatched: 1,
		},
		{
			name: "user secret with the same key and path",
			patch: func(pPod *corev1.Pod) {
				pPod.Spec.Volumes[0].Projected.Sources[0] = userSecretSource
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			vPod := virtualPod()
			pPod, secretName, _ := translatedPod(t, vPod, testCase.useSecrets)
			testCase.patch(pPod)

			holders, unmatched := findHolders(pPod, vPod, secretName)
			assert.Equal(t, len(holders), testCase.wantHolders)
			assert.Equal(t, unmatched, testCase.wantUnmatched)
			for _, h := range holders {
				assert.Equal(t, h.source, vPod.Spec.Volumes[0].Projected.Sources[0].ServiceAccountToken)
			}
		})
	}
}

// TestRefreshTwoTokens makes sure that the refresher replaces only the tokens
// that are due, in one patch, and requeues the pod for the earliest token.
func TestRefreshTwoTokens(t *testing.T) {
	const (
		vaultVolume   = "vault-token"
		vaultKey      = podtranslate.ServiceAccountTokenAnnotation + "vaultkey"
		vaultLifetime = 2 * time.Hour
	)
	fraction := refreshFractionMin + refreshFractionSpread*uidShare(podUID)
	vaultRefreshAt := func(issued time.Time) time.Time {
		return issued.Add(time.Duration(float64(vaultLifetime) * fraction))
	}

	vPod := virtualPod()
	vPod.Spec.Volumes = append(vPod.Spec.Volumes, corev1.Volume{
		Name: vaultVolume,
		VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
			Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
				Audience: "vault", Path: "vault", ExpirationSeconds: ptr.To(int64(vaultLifetime / time.Second)),
			}}},
		}},
	})

	testCases := []struct {
		name        string
		apiToken    string
		vaultToken  string
		wantAPI     bool
		wantVault   bool
		wantRequeue time.Duration
	}{
		{
			name:        "one token due",
			apiToken:    testToken(t, now.Add(-50*time.Minute), podLifetime),
			vaultToken:  testToken(t, now.Add(-time.Hour), vaultLifetime),
			wantAPI:     true,
			wantRequeue: vaultRefreshAt(now.Add(-time.Hour)).Sub(now),
		},
		{
			name:        "both tokens due",
			apiToken:    testToken(t, now.Add(-50*time.Minute), podLifetime),
			vaultToken:  testToken(t, now.Add(-110*time.Minute), vaultLifetime),
			wantAPI:     true,
			wantVault:   true,
			wantRequeue: refreshAt(now).Sub(now),
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			pPod := hostPod(annotationSource(), map[string]string{tokenKey: testCase.apiToken, vaultKey: testCase.vaultToken})
			pPod.Spec.Volumes = append(pPod.Spec.Volumes, corev1.Volume{
				Name: vaultVolume,
				VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
					Sources: []corev1.VolumeProjection{{DownwardAPI: &corev1.DownwardAPIProjection{
						Items: []corev1.DownwardAPIVolumeFile{{
							Path:     "vault",
							FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.annotations['" + vaultKey + "']"},
						}},
					}}},
				}},
			})
			f := newFixture(t, now.Add(-time.Hour), nil, []runtime.Object{pPod}, []runtime.Object{vPod})

			result := f.reconcile(t)
			assert.Equal(t, result.RequeueAfter, testCase.wantRequeue)

			got := &corev1.Pod{}
			assert.NilError(t, f.hostClient.Get(context.Background(), client.ObjectKeyFromObject(pPod), got))
			assert.Equal(t, got.Annotations[tokenKey] != testCase.apiToken, testCase.wantAPI)
			assert.Equal(t, got.Annotations[vaultKey] != testCase.vaultToken, testCase.wantVault)

			wantRequests := 0
			for _, want := range []bool{testCase.wantAPI, testCase.wantVault} {
				if want {
					wantRequests++
				}
			}
			assert.Equal(t, len(f.requests), wantRequests)
			if testCase.wantVault {
				assert.DeepEqual(t, f.requests[len(f.requests)-1].Spec.Audiences, []string{"vault"})
			}
		})
	}
}
