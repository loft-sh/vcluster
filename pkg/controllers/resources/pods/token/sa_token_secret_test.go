package token_test

import (
	"context"
	"errors"
	"testing"

	"github.com/loft-sh/vcluster/pkg/controllers/resources/pods/token"
	"github.com/loft-sh/vcluster/pkg/scheme"
	syncertesting "github.com/loft-sh/vcluster/pkg/syncer/testing"
	testingutil "github.com/loft-sh/vcluster/pkg/util/testing"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	"gotest.tools/assert"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	testHostPodUID = types.UID("host-pod-uid")
	testSecretUID  = types.UID("token-secret-uid")
	testServiceUID = types.UID("vcluster-service-uid")
)

var (
	hostPodRef  = metav1.OwnerReference{APIVersion: "v1", Kind: token.PodKind, Name: "web-x-team-x-suffix", UID: testHostPodUID}
	otherPodRef = metav1.OwnerReference{APIVersion: "v1", Kind: token.PodKind, Name: "other-x-team-x-suffix", UID: "other-host-pod-uid"}
	serviceRef  = metav1.OwnerReference{APIVersion: "v1", Kind: "Service", Name: "vcluster", UID: testServiceUID}

	// translatorAnnotations are the annotations of a secret that the
	// translator creates.
	translatorAnnotations = map[string]string{translate.SkipBackSyncInMultiNamespaceMode: "true"}

	// syncedAnnotations are the annotations of a host secret that the secret
	// syncer manages. The tenant set the skip annotation on the virtual
	// secret.
	syncedAnnotations = map[string]string{
		translate.SkipBackSyncInMultiNamespaceMode: "true",
		translate.NameAnnotation:                   "web-sa-token",
		translate.NamespaceAnnotation:              "team",
	}
)

// setGlobalOwner sets the vCluster service as the global owner of the
// vCluster for the test, or no global owner.
func setGlobalOwner(t *testing.T, enabled bool) {
	t.Helper()
	previous := translate.Owner
	t.Cleanup(func() { translate.Owner = previous })

	translate.Owner = nil
	if enabled {
		translate.Owner = &corev1.Service{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
			ObjectMeta: metav1.ObjectMeta{Name: "vcluster", Namespace: "test", UID: testServiceUID},
		}
	}
}

// secretStateCase is one relation of a token secret to a host pod.
type secretStateCase struct {
	name        string
	globalOwner bool
	// recorded is the secret UID that the host pod keeps. A host pod of an
	// earlier version keeps no UID.
	recorded types.UID
	owners   []metav1.OwnerReference
	// annotations are the annotations of the secret.
	annotations map[string]string
	want        token.SecretState
}

func (c secretStateCase) objects() (*corev1.Secret, *corev1.Pod) {
	pPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web-x-team-x-suffix", Namespace: "test", UID: testHostPodUID}}
	if c.recorded != "" {
		pPod.Annotations = map[string]string{token.SecretUIDAnnotation: string(c.recorded)}
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "web-sa-token-x-team-x-suffix", Namespace: "test", UID: testSecretUID, OwnerReferences: c.owners, Annotations: c.annotations}}
	return secret, pPod
}

var secretStateCases = []secretStateCase{
	// A host pod that keeps the UID of its token secret.
	{name: "pod owns the secret whose UID it keeps", recorded: testSecretUID, owners: []metav1.OwnerReference{hostPodRef}, annotations: translatorAnnotations, want: token.SecretOwned},
	{name: "new secret without owner", recorded: testSecretUID, annotations: translatorAnnotations, want: token.SecretNew},
	{name: "new secret without owner and a global owner", globalOwner: true, recorded: testSecretUID, annotations: translatorAnnotations, want: token.SecretNew},
	{name: "new secret of the global owner", globalOwner: true, recorded: testSecretUID, owners: []metav1.OwnerReference{serviceRef}, annotations: translatorAnnotations, want: token.SecretNew},
	{name: "new secret of the global owner and another pod", globalOwner: true, recorded: testSecretUID, owners: []metav1.OwnerReference{serviceRef, otherPodRef}, annotations: translatorAnnotations, want: token.SecretForeign},
	{name: "secret of the pod and another pod", recorded: testSecretUID, owners: []metav1.OwnerReference{otherPodRef, hostPodRef}, annotations: translatorAnnotations, want: token.SecretForeign},
	{name: "secret of the pod and the global owner", globalOwner: true, recorded: testSecretUID, owners: []metav1.OwnerReference{serviceRef, hostPodRef}, annotations: translatorAnnotations, want: token.SecretForeign},
	{name: "secret of another pod", recorded: testSecretUID, owners: []metav1.OwnerReference{otherPodRef}, annotations: translatorAnnotations, want: token.SecretForeign},
	{name: "secret of a service that is not the global owner", recorded: testSecretUID, owners: []metav1.OwnerReference{serviceRef}, annotations: translatorAnnotations, want: token.SecretForeign},
	{name: "pod owns a secret with a different UID", recorded: "other-secret-uid", owners: []metav1.OwnerReference{hostPodRef}, annotations: translatorAnnotations, want: token.SecretForeign},
	{name: "secret with a different UID without owner", recorded: "other-secret-uid", annotations: translatorAnnotations, want: token.SecretForeign},
	{name: "secret with a different UID of the global owner", globalOwner: true, recorded: "other-secret-uid", owners: []metav1.OwnerReference{serviceRef}, annotations: translatorAnnotations, want: token.SecretForeign},

	// The UID does not replace the annotations of the translator. An earlier
	// version syncs the UID annotation of the host pod from the virtual pod.
	// The first case is also the token secret of the pod after the secret
	// syncer started to manage it for a virtual secret with the same name.
	{name: "pod owns a synced secret whose UID it keeps", recorded: testSecretUID, owners: []metav1.OwnerReference{hostPodRef}, annotations: syncedAnnotations, want: token.SecretForeign},
	{name: "pod owns a secret without annotations whose UID it keeps", recorded: testSecretUID, owners: []metav1.OwnerReference{hostPodRef}, want: token.SecretForeign},
	{name: "synced secret without owner whose UID the pod keeps", recorded: testSecretUID, annotations: syncedAnnotations, want: token.SecretForeign},
	{name: "synced secret of the global owner whose UID the pod keeps", globalOwner: true, recorded: testSecretUID, owners: []metav1.OwnerReference{serviceRef}, annotations: syncedAnnotations, want: token.SecretForeign},
	{name: "secret without owner and without annotations whose UID the pod keeps", recorded: testSecretUID, want: token.SecretForeign},
	{name: "secret of the global owner without annotations whose UID the pod keeps", globalOwner: true, recorded: testSecretUID, owners: []metav1.OwnerReference{serviceRef}, want: token.SecretForeign},

	// A host pod that keeps no UID: a pod of an earlier version, or a pod
	// without a token secret. The owners and the annotations identify the
	// secret.
	{name: "earlier pod owns the secret", owners: []metav1.OwnerReference{hostPodRef}, annotations: translatorAnnotations, want: token.SecretOwned},
	{name: "earlier pod owns the secret and a global owner", globalOwner: true, owners: []metav1.OwnerReference{hostPodRef}, annotations: translatorAnnotations, want: token.SecretOwned},
	{name: "earlier pod and a new secret of the global owner", globalOwner: true, owners: []metav1.OwnerReference{serviceRef}, annotations: translatorAnnotations, want: token.SecretNew},
	{name: "earlier pod and a new secret without owner", annotations: translatorAnnotations, want: token.SecretNew},

	// An earlier version did not identify the secret before it set the pod
	// as an owner. The secret can be one that the secret syncer manages for
	// a tenant.
	{name: "earlier pod owns a synced secret", owners: []metav1.OwnerReference{hostPodRef}, annotations: syncedAnnotations, want: token.SecretForeign},
	{name: "earlier pod owns a synced secret and a global owner", globalOwner: true, owners: []metav1.OwnerReference{hostPodRef}, annotations: syncedAnnotations, want: token.SecretForeign},
	{name: "earlier pod owns a secret with an empty name annotation", owners: []metav1.OwnerReference{hostPodRef}, annotations: map[string]string{translate.SkipBackSyncInMultiNamespaceMode: "true", translate.NameAnnotation: ""}, want: token.SecretForeign},
	{name: "earlier pod owns a synced secret without the skip annotation", owners: []metav1.OwnerReference{hostPodRef}, annotations: map[string]string{translate.NameAnnotation: "web-sa-token"}, want: token.SecretForeign},
	{name: "earlier pod owns a secret without annotations", owners: []metav1.OwnerReference{hostPodRef}, want: token.SecretForeign},
	{name: "earlier pod owns a secret with a disabled skip annotation", owners: []metav1.OwnerReference{hostPodRef}, annotations: map[string]string{translate.SkipBackSyncInMultiNamespaceMode: "false"}, want: token.SecretForeign},

	// A secret of the secret syncer has the global owner too.
	{name: "earlier pod and a synced secret of the global owner", globalOwner: true, owners: []metav1.OwnerReference{serviceRef}, annotations: syncedAnnotations, want: token.SecretForeign},
	{name: "earlier pod and a synced secret without owner", annotations: syncedAnnotations, want: token.SecretForeign},
	{name: "earlier pod and a secret of the global owner without annotations", globalOwner: true, owners: []metav1.OwnerReference{serviceRef}, want: token.SecretForeign},
	{name: "earlier pod and a secret without owner and without annotations", want: token.SecretForeign},
	{name: "earlier pod and a secret of the global owner with a disabled skip annotation", globalOwner: true, owners: []metav1.OwnerReference{serviceRef}, annotations: map[string]string{translate.SkipBackSyncInMultiNamespaceMode: "false"}, want: token.SecretForeign},

	// The owners are not the owners that the owner mode gives.
	{name: "earlier pod and a new secret without owner and a global owner", globalOwner: true, annotations: translatorAnnotations, want: token.SecretForeign},
	{name: "earlier pod and a secret of a service that is not the global owner", owners: []metav1.OwnerReference{serviceRef}, annotations: translatorAnnotations, want: token.SecretForeign},
	{name: "earlier pod and a secret of another service", globalOwner: true, owners: []metav1.OwnerReference{{APIVersion: "v1", Kind: "Service", Name: "other", UID: "other-service-uid"}}, annotations: translatorAnnotations, want: token.SecretForeign},
	{name: "earlier pod and a secret of the pod and another pod", owners: []metav1.OwnerReference{hostPodRef, otherPodRef}, annotations: translatorAnnotations, want: token.SecretForeign},
	{name: "earlier pod and a secret of the pod and the global owner", globalOwner: true, owners: []metav1.OwnerReference{serviceRef, hostPodRef}, annotations: translatorAnnotations, want: token.SecretForeign},
	{name: "earlier pod and a secret of the global owner and another pod", globalOwner: true, owners: []metav1.OwnerReference{serviceRef, otherPodRef}, annotations: translatorAnnotations, want: token.SecretForeign},
	{name: "earlier pod and a secret of another pod", owners: []metav1.OwnerReference{otherPodRef}, annotations: translatorAnnotations, want: token.SecretForeign},
	{name: "earlier pod and a secret of an object of another kind with the UID of the pod", owners: []metav1.OwnerReference{{APIVersion: "v1", Kind: "ConfigMap", Name: "web", UID: testHostPodUID}}, annotations: translatorAnnotations, want: token.SecretForeign},
}

func TestCheckSecret(t *testing.T) {
	for _, testCase := range secretStateCases {
		t.Run(testCase.name, func(t *testing.T) {
			setGlobalOwner(t, testCase.globalOwner)
			secret, pPod := testCase.objects()
			assert.Equal(t, token.CheckSecret(secret, pPod), testCase.want)
		})
	}
}

// updateCounter is a client that counts its updates.
type updateCounter struct {
	client.Client
	updates *int
}

func (c updateCounter) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	*c.updates++
	return c.Client.Update(ctx, obj, opts...)
}

// TestSetPodAsOwner makes sure that the pod syncer sets a host pod as owner
// only of the new token secret of this pod. It must not change a secret that
// only has the name of the token secret.
func TestSetPodAsOwner(t *testing.T) {
	for _, testCase := range secretStateCases {
		t.Run(testCase.name, func(t *testing.T) {
			setGlobalOwner(t, testCase.globalOwner)
			secret, pPod := testCase.objects()
			updates := 0
			pClient := updateCounter{Client: testingutil.NewFakeClient(scheme.Scheme, secret.DeepCopy()), updates: &updates}

			current := &corev1.Secret{}
			assert.NilError(t, pClient.Get(context.Background(), client.ObjectKeyFromObject(secret), current))
			assert.NilError(t, token.SetPodAsOwner(context.Background(), pPod, pClient, current))

			stored := &corev1.Secret{}
			assert.NilError(t, pClient.Get(context.Background(), client.ObjectKeyFromObject(secret), stored))
			if testCase.want != token.SecretNew {
				assert.Equal(t, updates, 0)
				assert.DeepEqual(t, stored.OwnerReferences, testCase.owners)
				return
			}

			assert.Equal(t, updates, 1)
			assert.DeepEqual(t, stored.OwnerReferences, []metav1.OwnerReference{hostPodRef})
			assert.Equal(t, token.CheckSecret(stored, pPod), token.SecretOwned)
		})
	}
}

// failingUpdateClient is a client whose updates fail.
type failingUpdateClient struct {
	client.Client
	err error
}

func (c failingUpdateClient) Update(context.Context, client.Object, ...client.UpdateOption) error {
	return c.err
}

func TestSetPodAsOwnerReturnsUpdateError(t *testing.T) {
	setGlobalOwner(t, true)
	secret, pPod := secretStateCase{owners: []metav1.OwnerReference{serviceRef}, annotations: translatorAnnotations}.objects()
	updateErr := errors.New("host API server is not available")
	pClient := failingUpdateClient{Client: testingutil.NewFakeClient(scheme.Scheme, secret.DeepCopy()), err: updateErr}

	assert.Assert(t, errors.Is(token.SetPodAsOwner(context.Background(), pPod, pClient, secret), updateErr))
}

// TestSATokenSecret makes sure that the translator gets the token secret
// that it created, with the UID that the API server gave it. The secret
// replaces a secret that has the same name.
func TestSATokenSecret(t *testing.T) {
	for _, globalOwner := range []bool{false, true} {
		t.Run(map[bool]string{false: "no global owner", true: "global owner"}[globalOwner], func(t *testing.T) {
			setGlobalOwner(t, globalOwner)
			pClient := testingutil.NewFakeClient(scheme.Scheme)
			pClient.Client = testingutil.WithUIDs(pClient.Client)
			syncCtx := syncertesting.NewFakeRegisterContext(testingutil.NewFakeConfig(), pClient, testingutil.NewFakeClient(scheme.Scheme)).ToSyncContext("token-secret-test")
			vPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team", UID: "web-uid"}}

			pPod := types.NamespacedName{Namespace: testingutil.DefaultTestTargetNamespace, Name: "web-x-team-x-suffix"}
			first, err := token.SATokenSecret(syncCtx, pClient, pClient, vPod, pPod, map[string]string{"kube-api-access-abcde": "first-token"})
			assert.NilError(t, err)
			assert.Assert(t, first.UID != "")
			assert.Equal(t, client.ObjectKeyFromObject(first), token.SecretNameFromPodName(syncCtx, vPod.Name, vPod.Namespace))
			assert.DeepEqual(t, first.OwnerReferences, translate.GetOwnerReference(nil))
			assert.Equal(t, len(first.OwnerReferences) == 1, globalOwner)

			second, err := token.SATokenSecret(syncCtx, pClient, pClient, vPod, pPod, map[string]string{"kube-api-access-abcde": "second-token"})
			assert.NilError(t, err)
			assert.Assert(t, second.UID != "" && second.UID != first.UID)

			stored := &corev1.Secret{}
			assert.NilError(t, pClient.Get(syncCtx, client.ObjectKeyFromObject(second), stored))
			assert.Equal(t, stored.UID, second.UID)
			assert.Equal(t, stored.StringData["kube-api-access-abcde"]+string(stored.Data["kube-api-access-abcde"]), "second-token")
		})
	}
}

// hostPodReader is a reader of the host API server. It has the pod, or it
// returns err for each pod.
type hostPodReader struct {
	client.Reader
	pod *corev1.Pod
	err error
}

func (r hostPodReader) Get(_ context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	if r.err != nil {
		return r.err
	}
	if r.pod == nil || client.ObjectKeyFromObject(r.pod) != key {
		return kerrors.NewNotFound(corev1.Resource("pods"), key.Name)
	}
	r.pod.DeepCopyInto(obj.(*corev1.Pod))
	return nil
}

// TestSATokenSecretKeepsSecretOfHostPod makes sure that the translator does
// not replace the token secret of a host pod that exists. The cache of the
// syncer can be late, thus the syncer can translate a virtual pod again
// after it created the host pod. This host pod keeps the UID of its token
// secret. A new secret would never get a token from the refresher.
func TestSATokenSecretKeepsSecretOfHostPod(t *testing.T) {
	readErr := errors.New("host API server is not available")
	pPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web-x-team-x-suffix", Namespace: testingutil.DefaultTestTargetNamespace, UID: testHostPodUID}}

	testCases := []struct {
		name         string
		reader       hostPodReader
		existing     bool
		wantErr      error
		wantReplaced bool
	}{
		{name: "host pod exists", reader: hostPodReader{pod: pPod}, existing: true, wantErr: token.ErrHostPodExists},
		{name: "host pod read fails", reader: hostPodReader{err: readErr}, existing: true, wantErr: readErr},
		{name: "no host pod", existing: true, wantReplaced: true},
		{name: "host pod with another name", reader: hostPodReader{pod: &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: pPod.Namespace}}}, existing: true, wantReplaced: true},
		// The syncer reads the host pod only before it deletes a secret.
		{name: "no secret and the host pod read fails", reader: hostPodReader{err: readErr}, wantReplaced: true},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			setGlobalOwner(t, false)
			pClient := testingutil.NewFakeClient(scheme.Scheme)
			pClient.Client = testingutil.WithUIDs(pClient.Client)
			syncCtx := syncertesting.NewFakeRegisterContext(testingutil.NewFakeConfig(), pClient, testingutil.NewFakeClient(scheme.Scheme)).ToSyncContext("token-secret-test")
			vPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team", UID: "web-uid"}}
			secretKey := token.SecretNameFromPodName(syncCtx, vPod.Name, vPod.Namespace)

			var firstUID types.UID
			if testCase.existing {
				first, err := token.SATokenSecret(syncCtx, pClient, hostPodReader{}, vPod, client.ObjectKeyFromObject(pPod), map[string]string{"kube-api-access-abcde": "first-token"})
				assert.NilError(t, err)
				firstUID = first.UID
			}

			second, err := token.SATokenSecret(syncCtx, pClient, testCase.reader, vPod, client.ObjectKeyFromObject(pPod), map[string]string{"kube-api-access-abcde": "second-token"})
			stored := &corev1.Secret{}
			assert.NilError(t, pClient.Get(syncCtx, secretKey, stored))
			storedToken := stored.StringData["kube-api-access-abcde"] + string(stored.Data["kube-api-access-abcde"])
			if !testCase.wantReplaced {
				assert.Assert(t, errors.Is(err, testCase.wantErr), "error: %v", err)
				assert.Assert(t, second == nil)
				assert.Equal(t, stored.UID, firstUID)
				assert.Equal(t, storedToken, "first-token")
				return
			}

			assert.NilError(t, err)
			assert.Assert(t, second.UID != "" && second.UID != firstUID)
			assert.Equal(t, stored.UID, second.UID)
			assert.Equal(t, storedToken, "second-token")
		})
	}
}
