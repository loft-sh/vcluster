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

	podtranslate "github.com/loft-sh/vcluster/pkg/controllers/resources/pods/translate"
	"gotest.tools/assert"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	vaultVolume   = "vault-token"
	vaultAudience = "vault"
	vaultKey      = podtranslate.ServiceAccountTokenAnnotation + "ijklmnop"
)

// twoTokenObjects returns a virtual pod with two token volumes, the default
// token and a vault token, and the host objects of the pod. The host pod
// keeps the tokens in annotations or, in secret mode, in two keys of its
// token secret.
func twoTokenObjects(secretMode bool, defaultToken, vaultToken string) (*corev1.Pod, []runtime.Object) {
	vPod := virtualPod()
	vaultVolumeSource := vPod.Spec.Volumes[0].DeepCopy()
	vaultVolumeSource.Name = vaultVolume
	vaultVolumeSource.Projected.Sources[0].ServiceAccountToken.Path = "vault-token"
	vaultVolumeSource.Projected.Sources[0].ServiceAccountToken.Audience = vaultAudience
	vPod.Spec.Volumes = append(vPod.Spec.Volumes, *vaultVolumeSource)

	if secretMode {
		vaultSource := secretSource()
		vaultSource.Secret.Items[0] = corev1.KeyToPath{Key: vaultVolume, Path: "vault-token"}
		pPod := hostPod(secretSource(), nil)
		pPod.Spec.Volumes = append(pPod.Spec.Volumes, corev1.Volume{Name: vaultVolume, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{vaultSource}}}})
		secret := tokenSecretWith(defaultToken)
		secret.Data[vaultVolume] = []byte(vaultToken)
		return vPod, []runtime.Object{pPod, secret}
	}

	vaultSource := annotationSource()
	vaultSource.DownwardAPI.Items[0].Path = "vault-token"
	vaultSource.DownwardAPI.Items[0].FieldRef.FieldPath = "metadata.annotations['" + vaultKey + "']"
	pPod := hostPod(annotationSource(), map[string]string{tokenKey: defaultToken, vaultKey: vaultToken})
	pPod.Spec.Volumes = append(pPod.Spec.Volumes, corev1.Volume{Name: vaultVolume, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{vaultSource}}}})
	return vPod, []runtime.Object{pPod}
}

// storedTokens returns the default token and the vault token that the test
// pod of twoTokenObjects keeps.
func (f *fixture) storedTokens(t *testing.T, secretMode bool) (string, string) {
	t.Helper()
	if !secretMode {
		pod := &corev1.Pod{}
		assert.NilError(t, f.hostClient.Get(context.Background(), types.NamespacedName{Namespace: hostNamespace, Name: hostPod(annotationSource(), nil).Name}, pod))
		return pod.Annotations[tokenKey], pod.Annotations[vaultKey]
	}

	secret := &corev1.Secret{}
	assert.NilError(t, f.hostClient.Get(context.Background(), types.NamespacedName{Namespace: hostNamespace, Name: tokenSecret}, secret))
	return string(secret.Data[volumeName]), string(secret.Data[vaultVolume])
}

// isVaultRequest tells if request is for the vault token.
func isVaultRequest(request *authenticationv1.TokenRequest) bool {
	return len(request.Spec.Audiences) == 1 && request.Spec.Audiences[0] == vaultAudience
}

// countingClient is a host client that counts its patches and keeps the
// time left before the deadline of the context of each request.
type countingClient struct {
	client.Client
	patches   *int
	deadlines *[]time.Duration
}

func (c countingClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	c.recordDeadline(ctx)
	return c.Client.Get(ctx, key, obj, opts...)
}

func (c countingClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	*c.patches++
	c.recordDeadline(ctx)
	return c.Client.Patch(ctx, obj, patch, opts...)
}

// recordDeadline keeps the time left before the deadline of ctx. It keeps a
// negative time if ctx has no deadline.
func (c countingClient) recordDeadline(ctx context.Context) {
	left := time.Duration(-1)
	if deadline, ok := ctx.Deadline(); ok {
		left = time.Until(deadline)
	}
	*c.deadlines = append(*c.deadlines, left)
}

// podErrorClient is a host client that fails each read of a pod.
type podErrorClient struct {
	client.Client
}

func (c podErrorClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*corev1.Pod); ok {
		return errors.New("host API server is not available")
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

// TestReconcileRetriesHostPodReadError makes sure that the refresher tries a
// pod again after retryInterval when the read of the host pod fails. Only a
// host pod that does not exist stops the refresh. A stop after a failed read
// would end the token refresh of a pod that runs.
func TestReconcileRetriesHostPodReadError(t *testing.T) {
	dueToken := testToken(t, now.Add(-50*time.Minute), podLifetime)
	pPod := hostPod(annotationSource(), map[string]string{tokenKey: dueToken})
	f := newFixture(t, now.Add(-time.Hour), nil, []runtime.Object{pPod}, []runtime.Object{virtualPod()})
	hostClient := f.refresher.hostClient
	f.refresher.hostClient = podErrorClient{Client: hostClient}

	// reconcile fails the test if Reconcile returns an error to the queue.
	assert.Equal(t, f.reconcile(t), ctrl.Result{RequeueAfter: retryInterval})
	assert.Equal(t, f.attempts, 0)
	assert.Equal(t, f.annotationToken(t), dueToken)

	// The host API server answers again.
	f.refresher.hostClient = hostClient
	assert.Equal(t, f.reconcile(t).RequeueAfter, refreshAt(now).Sub(now))
	assert.Equal(t, f.attempts, 1)
	assert.Equal(t, f.annotationToken(t), f.requests[0].Status.Token)
}

// patchErrorClient is a host client whose patches fail with err.
type patchErrorClient struct {
	client.Client
	err     error
	patches *int
}

func (c patchErrorClient) Patch(context.Context, client.Object, client.Patch, ...client.PatchOption) error {
	*c.patches++
	return c.err
}

// TestRefreshRetriesWriteError makes sure that the refresher tries a pod
// again after retryInterval when a write of a new token fails. The error is
// not a conflict, thus the refresher does not read the objects again. Without
// the retry, the next reconcile is at the due time of the token that the
// refresher did not store.
func TestRefreshRetriesWriteError(t *testing.T) {
	dueToken := testToken(t, now.Add(-50*time.Minute), podLifetime)

	for _, secretMode := range []bool{false, true} {
		t.Run(map[bool]string{false: "annotation", true: "secret"}[secretMode], func(t *testing.T) {
			f := newFixture(t, now.Add(-time.Hour), nil, finishedPodObjects(corev1.PodRunning, secretMode, dueToken), []runtime.Object{virtualPod()})
			hostClient := f.refresher.hostClient
			patches := 0
			f.refresher.hostClient = patchErrorClient{Client: hostClient, err: kerrors.NewInternalError(errors.New("etcd is not available")), patches: &patches}

			assert.Equal(t, f.reconcile(t), ctrl.Result{RequeueAfter: retryInterval})
			assert.Equal(t, patches, 1)
			assert.Equal(t, f.attempts, 1)
			assert.Equal(t, f.storedToken(t, secretMode), dueToken)

			// The host API server accepts the write of the next reconcile.
			f.refresher.hostClient = hostClient
			assert.Equal(t, f.reconcile(t).RequeueAfter, refreshAt(now).Sub(now))
			assert.Equal(t, f.attempts, 2)
			assert.Equal(t, f.storedToken(t, secretMode), f.requests[1].Status.Token)
		})
	}
}

// TestRefreshIsolatesTokenFailures makes sure that a failed token request
// does not stop the other tokens of the pod. The refresher writes the tokens
// that it received and tries the failed token again after retryInterval. It
// does not replace the written tokens again.
func TestRefreshIsolatesTokenFailures(t *testing.T) {
	dueToken := testToken(t, now.Add(-50*time.Minute), podLifetime)
	errRequest := errors.New("virtual API server is not available")

	for _, secretMode := range []bool{false, true} {
		for _, failVault := range []bool{false, true} {
			name := "annotations"
			if secretMode {
				name = "secret"
			}
			if failVault {
				name += "/first token succeeds, second token fails"
			} else {
				name += "/first token fails, second token succeeds"
			}

			t.Run(name, func(t *testing.T) {
				vPod, objects := twoTokenObjects(secretMode, dueToken, dueToken)
				f := newFixture(t, now.Add(-time.Hour), nil, objects, []runtime.Object{vPod})
				f.tokenErrorFor = func(request *authenticationv1.TokenRequest) error {
					if isVaultRequest(request) == failVault {
						return errRequest
					}
					return nil
				}

				assert.Equal(t, f.reconcile(t).RequeueAfter, retryInterval)
				assert.Equal(t, f.attempts, 2)
				assert.Equal(t, len(f.requests), 1)
				written := f.requests[0].Status.Token
				defaultToken, vaultToken := f.storedTokens(t, secretMode)
				if failVault {
					assert.Equal(t, defaultToken, written)
					assert.Equal(t, vaultToken, dueToken)
				} else {
					assert.Equal(t, defaultToken, dueToken)
					assert.Equal(t, vaultToken, written)
				}

				// The next reconcile requests only the failed token.
				f.tokenErrorFor = nil
				f.refresher.now = func() time.Time { return now.Add(retryInterval) }
				result := f.reconcile(t)
				assert.Equal(t, f.attempts, 3)
				assert.Equal(t, len(f.requests), 2)
				assert.Equal(t, isVaultRequest(f.requests[1]), failVault)
				assert.Equal(t, result.RequeueAfter, refreshAt(now).Sub(now.Add(retryInterval)))

				defaultToken, vaultToken = f.storedTokens(t, secretMode)
				if failVault {
					assert.Equal(t, defaultToken, written)
					assert.Equal(t, vaultToken, f.requests[1].Status.Token)
				} else {
					assert.Equal(t, defaultToken, f.requests[1].Status.Token)
					assert.Equal(t, vaultToken, written)
				}
			})
		}
	}
}

// TestRequeueStartsAfterRefresh makes sure that the requeue time of a pod
// starts when the refresh ends. A slow token request must not move the next
// refresh or the next retry to a later time.
func TestRequeueStartsAfterRefresh(t *testing.T) {
	const requestTime = 9 * time.Second
	dueToken := testToken(t, now.Add(-50*time.Minute), podLifetime)

	// The vault token is due some seconds after the reconcile starts, and
	// before the token request for the default token ends.
	soonIssued := now.Add(now.Sub(refreshAt(now))).Add(5 * time.Second).Truncate(time.Second)
	soonDue := refreshAt(soonIssued)
	assert.Assert(t, soonDue.After(now) && soonDue.Before(now.Add(requestTime)), "the vault token must be due in the request time")

	testCases := []struct {
		name       string
		vaultToken string
		tokenError error
		want       time.Duration
	}{
		{
			name:       "next token is due after the refresh",
			vaultToken: testToken(t, now, podLifetime),
			want:       refreshAt(now).Sub(now.Add(requestTime)),
		},
		{
			name:       "next token became due in the refresh",
			vaultToken: testToken(t, soonIssued, podLifetime),
			want:       time.Second,
		},
		{
			name:       "token request fails",
			vaultToken: testToken(t, now, podLifetime),
			tokenError: errors.New("virtual API server is not available"),
			want:       retryInterval,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			vPod, objects := twoTokenObjects(false, dueToken, testCase.vaultToken)
			f := newFixture(t, now.Add(-time.Hour), nil, objects, []runtime.Object{vPod})
			f.tokenError = testCase.tokenError
			clock := now
			f.refresher.now = func() time.Time { return clock }
			prependTokenHook(f, func() { clock = clock.Add(requestTime) })

			assert.Equal(t, f.reconcile(t), ctrl.Result{RequeueAfter: testCase.want})
			assert.Equal(t, f.attempts, 1)
		})
	}
}

// TestRefreshKeepsPatchesTogether makes sure that the refresher writes the
// tokens of a pod with one patch: to the annotations of the host pod or to
// its token secret.
func TestRefreshKeepsPatchesTogether(t *testing.T) {
	dueToken := testToken(t, now.Add(-50*time.Minute), podLifetime)

	for _, secretMode := range []bool{false, true} {
		t.Run(map[bool]string{false: "annotations", true: "secret"}[secretMode], func(t *testing.T) {
			vPod, objects := twoTokenObjects(secretMode, dueToken, dueToken)
			f := newFixture(t, now.Add(-time.Hour), nil, objects, []runtime.Object{vPod})
			patches := 0
			f.refresher.hostClient = countingClient{Client: f.refresher.hostClient, patches: &patches, deadlines: &[]time.Duration{}}

			assert.Equal(t, f.reconcile(t).RequeueAfter, refreshAt(now).Sub(now))
			assert.Equal(t, len(f.requests), 2)
			assert.Equal(t, patches, 1)
			defaultToken, vaultToken := f.storedTokens(t, secretMode)
			assert.Assert(t, defaultToken != dueToken && vaultToken != dueToken, "both tokens must be new")
		})
	}
}

// TestRequestsHaveTimeouts makes sure that each API request of the refresher
// has a deadline. A request without a deadline can stop a worker for good.
func TestRequestsHaveTimeouts(t *testing.T) {
	f := newFixture(t, now.Add(-time.Hour), nil,
		[]runtime.Object{hostPod(secretSource(), nil), tokenSecretWith(testToken(t, now.Add(-50*time.Minute), podLifetime))},
		[]runtime.Object{virtualPod()},
	)
	patches := 0
	var hostDeadlines []time.Duration
	f.refresher.hostClient = countingClient{Client: f.refresher.hostClient, patches: &patches, deadlines: &hostDeadlines}

	tokenDeadline := time.Duration(-1)
	f.refresher.tokenClient = kubernetes.NewForConfigOrDie(&rest.Config{
		Host:          "https://virtual-cluster.test",
		ContentConfig: rest.ContentConfig{ContentType: "application/json"},
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if deadline, ok := req.Context().Deadline(); ok {
				tokenDeadline = time.Until(deadline)
			}
			request := &authenticationv1.TokenRequest{}
			if err := json.NewDecoder(req.Body).Decode(request); err != nil {
				return nil, err
			}
			request.APIVersion = "authentication.k8s.io/v1"
			request.Kind = "TokenRequest"
			request.Status.Token = testToken(t, now, time.Duration(ptr.Deref(request.Spec.ExpirationSeconds, 0))*time.Second)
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
		}),
	})

	assert.Equal(t, f.reconcile(t).RequeueAfter, refreshAt(now).Sub(now))
	assert.Equal(t, patches, 1)
	assert.Assert(t, tokenDeadline > 0 && tokenDeadline <= requestTimeout, "token request deadline in %s", tokenDeadline)
	// The reads of the host pod and the secret, and the patch of the secret.
	assert.Equal(t, len(hostDeadlines), 3)
	for _, left := range hostDeadlines {
		assert.Assert(t, left > 0 && left <= requestTimeout, "host request deadline in %s", left)
	}
}
