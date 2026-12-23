package tokenrefresh

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/loft-sh/vcluster/pkg/controllers/resources/pods/token"
	podtranslate "github.com/loft-sh/vcluster/pkg/controllers/resources/pods/translate"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	"gotest.tools/assert"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	vclusterServiceUID = types.UID("vcluster-service-uid")
	tokenSecretUID     = types.UID("token-secret-uid")
)

// recordedHostPod returns the host test pod in secret mode. The pod keeps
// secretUID as the UID of its token secret, as the translator sets it.
func recordedHostPod(secretUID types.UID) *corev1.Pod {
	return hostPod(secretSource(), map[string]string{token.SecretUIDAnnotation: string(secretUID)})
}

// setGlobalOwner sets owner as the global owner of the vCluster for the test.
func setGlobalOwner(t *testing.T, owner client.Object) {
	t.Helper()
	previous := translate.Owner
	translate.Owner = owner
	t.Cleanup(func() { translate.Owner = previous })
}

// vclusterService returns the vCluster service that SetGlobalOwner loads.
func vclusterService() *corev1.Service {
	return &corev1.Service{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: metav1.ObjectMeta{Name: "vcluster", Namespace: hostNamespace, UID: vclusterServiceUID},
	}
}

// translatorAnnotations returns the annotations of a secret that the
// translator creates.
func translatorAnnotations() map[string]string {
	return map[string]string{translate.SkipBackSyncInMultiNamespaceMode: "true"}
}

// syncedAnnotations returns the annotations of a host secret that the secret
// syncer manages for a virtual secret with the name of the token secret. The
// tenant set the skip annotation on the virtual secret.
func syncedAnnotations() map[string]string {
	return map[string]string{
		translate.SkipBackSyncInMultiNamespaceMode: "true",
		translate.NameAnnotation:                   "web-sa-token",
		translate.NamespaceAnnotation:              "team",
	}
}

func serviceOwner() metav1.OwnerReference {
	return metav1.OwnerReference{APIVersion: "v1", Kind: "Service", Name: "vcluster", UID: vclusterServiceUID}
}

func podOwner(uid types.UID) metav1.OwnerReference {
	return metav1.OwnerReference{APIVersion: "v1", Kind: token.PodKind, Name: "web-x-team-x-suffix", UID: uid}
}

// prependTokenHook calls hook one time, at the first token request. The
// fixture then answers the request.
func prependTokenHook(f *fixture, hook func()) {
	called := false
	f.refresher.tokenClient.(*fake.Clientset).PrependReactor("create", "serviceaccounts", func(k8stesting.Action) (bool, runtime.Object, error) {
		if !called {
			called = true
			hook()
		}
		return false, nil, nil
	})
}

// TestReconcileChecksCanonicalUID makes sure that the refresher matches a
// host pod to its virtual pod with the object UID annotation of the generic
// syncer. The translator can copy the pod UID annotation from an annotation
// of the virtual pod, thus that annotation can match a different pod.
func TestReconcileChecksCanonicalUID(t *testing.T) {
	dueToken := testToken(t, now.Add(-50*time.Minute), podLifetime)

	testCases := []struct {
		name           string
		objectUID      string
		podUID         string
		virtualPodUID  string
		wantRefresh    bool
		wantRequeueFor time.Duration
	}{
		{
			name:        "object UID matches",
			objectUID:   string(podUID),
			podUID:      string(podUID),
			wantRefresh: true,
		},
		{
			// The old host pod belongs to a deleted virtual pod. The new
			// virtual pod has the same name and the copied pod UID annotation.
			name:           "object UID of another virtual pod and a copied pod UID annotation",
			objectUID:      "old-virtual-uid",
			podUID:         "copied-uid",
			virtualPodUID:  "copied-uid",
			wantRequeueFor: retryInterval,
		},
		{
			name:           "object UID of another virtual pod",
			objectUID:      "old-virtual-uid",
			podUID:         string(podUID),
			wantRequeueFor: retryInterval,
		},
		{
			name:        "host pod without object UID uses the pod UID annotation",
			podUID:      string(podUID),
			wantRefresh: true,
		},
		{
			name:           "host pod without object UID and a pod UID of another virtual pod",
			podUID:         "old-virtual-uid",
			wantRequeueFor: retryInterval,
		},
		{
			// The virtual pod has a copy of the pod UID annotation of the
			// host pod, but it is a different virtual pod.
			name:           "host pod without object UID and a copied pod UID annotation",
			podUID:         "copied-uid",
			virtualPodUID:  "copied-uid",
			wantRequeueFor: retryInterval,
		},
		{
			// No annotation tells which virtual pod the host pod belongs to.
			name:           "host pod without object UID and without pod UID annotation",
			wantRequeueFor: retryInterval,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			pPod := hostPod(annotationSource(), map[string]string{tokenKey: dueToken, podtranslate.UIDAnnotation: testCase.podUID})
			if testCase.podUID == "" {
				delete(pPod.Annotations, podtranslate.UIDAnnotation)
			}
			if testCase.objectUID == "" {
				delete(pPod.Annotations, translate.UIDAnnotation)
			} else {
				pPod.Annotations[translate.UIDAnnotation] = testCase.objectUID
			}
			vPod := virtualPod()
			if testCase.virtualPodUID != "" {
				vPod.Annotations = map[string]string{podtranslate.UIDAnnotation: testCase.virtualPodUID}
			}
			f := newFixture(t, now.Add(-time.Hour), nil, []runtime.Object{pPod}, []runtime.Object{vPod})

			result := f.reconcile(t)
			if !testCase.wantRefresh {
				assert.Equal(t, result, ctrl.Result{RequeueAfter: testCase.wantRequeueFor})
				assert.Equal(t, f.attempts, 0)
				assert.Equal(t, f.annotationToken(t), dueToken)
				return
			}

			assert.Equal(t, result.RequeueAfter, refreshAt(now).Sub(now))
			assert.Equal(t, f.attempts, 1)
			assert.Equal(t, f.annotationToken(t), f.requests[0].Status.Token)
		})
	}
}

// TestReconcileChecksManagement makes sure that the refresher checks on each
// reconcile that the vCluster manages the host pod. A create event can come
// before a change that the vCluster does not accept.
func TestReconcileChecksManagement(t *testing.T) {
	dueToken := testToken(t, now.Add(-50*time.Minute), podLifetime)
	pPod := hostPod(annotationSource(), map[string]string{tokenKey: dueToken})
	delete(pPod.Labels, translate.MarkerLabel)
	f := newFixture(t, now.Add(-time.Hour), nil, []runtime.Object{pPod}, []runtime.Object{virtualPod()})

	assert.Equal(t, f.reconcile(t), ctrl.Result{})
	assert.Equal(t, f.attempts, 0)
	assert.Equal(t, f.annotationToken(t), dueToken)
}

// secretAccessCase is the access that a test expects to a token secret.
type secretAccessCase int

const (
	// owned: the host pod owns the secret. The refresher reads and writes it.
	owned secretAccessCase = iota
	// handoff: the pod syncer did not set the host pod as owner yet. The
	// refresher reads the token, but it does not write a new token.
	handoff
	// foreign: the secret belongs to another object. The refresher does not
	// use its token.
	foreign
)

// TestRefreshChecksSecretOwner makes sure that the refresher writes a token
// only to the verified token secret of the host pod. TestCheckSecret in the
// token package has all cases of the check.
func TestRefreshChecksSecretOwner(t *testing.T) {
	testCases := []struct {
		name        string
		globalOwner bool
		// recorded is the secret UID that the host pod keeps. A host pod of
		// an earlier version keeps no UID.
		recorded types.UID
		owners   []metav1.OwnerReference
		// annotations are the annotations of the secret.
		annotations map[string]string
		access      secretAccessCase
	}{
		{name: "host pod of an earlier version owns the secret", owners: []metav1.OwnerReference{podOwner(hostPodUID)}, annotations: translatorAnnotations(), access: owned},
		{name: "host pod owns the secret whose UID it keeps", recorded: tokenSecretUID, owners: []metav1.OwnerReference{podOwner(hostPodUID)}, annotations: translatorAnnotations(), access: owned},
		{name: "vCluster service owns the new secret of a host pod of an earlier version", globalOwner: true, owners: []metav1.OwnerReference{serviceOwner()}, annotations: translatorAnnotations(), access: handoff},
		{name: "new secret without owner of a host pod of an earlier version", annotations: translatorAnnotations(), access: handoff},
		{name: "secret without owner whose UID the host pod keeps", recorded: tokenSecretUID, annotations: translatorAnnotations(), access: handoff},
		{name: "host pod owns a secret with a different UID", recorded: "other-secret-uid", owners: []metav1.OwnerReference{podOwner(hostPodUID)}, annotations: translatorAnnotations(), access: foreign},
		{name: "secret without owner with a different UID", recorded: "other-secret-uid", annotations: translatorAnnotations(), access: foreign},
		// An earlier version did not identify the secret before it set the
		// host pod as an owner. The secret can be one that the secret syncer
		// manages.
		{name: "host pod of an earlier version owns a synced secret", owners: []metav1.OwnerReference{podOwner(hostPodUID)}, annotations: syncedAnnotations(), access: foreign},
		{name: "host pod of an earlier version owns a synced secret and the vCluster has a global owner", globalOwner: true, owners: []metav1.OwnerReference{podOwner(hostPodUID)}, annotations: syncedAnnotations(), access: foreign},
		{name: "host pod of an earlier version owns a secret without the annotations of the translator", owners: []metav1.OwnerReference{podOwner(hostPodUID)}, access: foreign},
		// This is also the token secret of the pod after the secret syncer
		// started to manage it for a virtual secret with the same name. The
		// secret syncer copies a new token to the virtual secret.
		{name: "host pod owns a synced secret whose UID it keeps", recorded: tokenSecretUID, owners: []metav1.OwnerReference{podOwner(hostPodUID)}, annotations: syncedAnnotations(), access: foreign},
		{name: "host pod owns a secret without the annotations of the translator whose UID it keeps", recorded: tokenSecretUID, owners: []metav1.OwnerReference{podOwner(hostPodUID)}, access: foreign},
		{name: "vCluster service owns a synced secret whose UID the host pod keeps", globalOwner: true, recorded: tokenSecretUID, owners: []metav1.OwnerReference{serviceOwner()}, annotations: syncedAnnotations(), access: foreign},
		{name: "secret without owner and without annotations whose UID the host pod keeps", recorded: tokenSecretUID, access: foreign},
		{name: "vCluster service owns a synced secret", globalOwner: true, owners: []metav1.OwnerReference{serviceOwner()}, annotations: syncedAnnotations(), access: foreign},
		{name: "vCluster service owns a secret without the annotations of the translator", globalOwner: true, owners: []metav1.OwnerReference{serviceOwner()}, access: foreign},
		{name: "synced secret without owner and a host pod of an earlier version", annotations: syncedAnnotations(), access: foreign},
		{name: "secret without owner and without annotations and a host pod of an earlier version", access: foreign},
		{name: "host pod and the vCluster service own the secret", globalOwner: true, owners: []metav1.OwnerReference{serviceOwner(), podOwner(hostPodUID)}, annotations: translatorAnnotations(), access: foreign},
		{name: "host pod and another pod own the secret", owners: []metav1.OwnerReference{podOwner("other-host-pod-uid"), podOwner(hostPodUID)}, annotations: translatorAnnotations(), access: foreign},
		{name: "another pod owns the secret", owners: []metav1.OwnerReference{podOwner("other-host-pod-uid")}, annotations: translatorAnnotations(), access: foreign},
		{name: "another pod owns the secret and the vCluster has a global owner", globalOwner: true, owners: []metav1.OwnerReference{podOwner("other-host-pod-uid")}, annotations: translatorAnnotations(), access: foreign},
		{name: "object of another kind with the UID of the host pod owns the secret", owners: []metav1.OwnerReference{{APIVersion: "v1", Kind: "ConfigMap", Name: "web", UID: hostPodUID}}, annotations: translatorAnnotations(), access: foreign},
		{name: "new secret without owner of a host pod of an earlier version and a global owner", globalOwner: true, annotations: translatorAnnotations(), access: foreign},
		{name: "another service owns the secret", globalOwner: true, owners: []metav1.OwnerReference{{APIVersion: "v1", Kind: "Service", Name: "other", UID: "other-service-uid"}}, annotations: translatorAnnotations(), access: foreign},
	}

	for _, testCase := range testCases {
		for _, issued := range []time.Time{now.Add(-50 * time.Minute), now.Add(-10 * time.Minute)} {
			due := !now.Before(refreshAt(issued))
			t.Run(testCase.name+map[bool]string{true: "/token due", false: "/token not due"}[due], func(t *testing.T) {
				if testCase.globalOwner {
					setGlobalOwner(t, vclusterService())
				}
				current := testToken(t, issued, podLifetime)
				secret := tokenSecretWith(current)
				secret.UID = tokenSecretUID
				secret.OwnerReferences = testCase.owners
				secret.Annotations = testCase.annotations
				f := newFixture(t, now.Add(-time.Hour), nil, []runtime.Object{recordedHostPod(testCase.recorded), secret}, []runtime.Object{virtualPod()})

				result := f.reconcile(t)
				switch {
				case testCase.access == foreign:
					// The refresher does not trust the token of the secret.
					assert.Equal(t, result, ctrl.Result{RequeueAfter: retryInterval})
				case !due:
					assert.Equal(t, result, ctrl.Result{RequeueAfter: refreshAt(issued).Sub(now)})
				case testCase.access == handoff:
					assert.Equal(t, result, ctrl.Result{RequeueAfter: retryInterval})
				default:
					assert.Equal(t, result.RequeueAfter, refreshAt(now).Sub(now))
					assert.Equal(t, f.attempts, 1)
					assert.Equal(t, f.storedToken(t, true), f.requests[0].Status.Token)
					return
				}
				assert.Equal(t, f.attempts, 0)
				assert.Equal(t, f.storedToken(t, true), current)
			})
		}
	}
}

// TestRefreshMissingSecretReplacedByUnrelatedSecret makes sure that the
// refresher does not write a token to a secret that takes the place of a
// missing token secret. The owner update of the pod syncer runs between the
// reconciles. It must not make the host pod the owner of such a secret.
func TestRefreshMissingSecretReplacedByUnrelatedSecret(t *testing.T) {
	dueToken := testToken(t, now.Add(-50*time.Minute), podLifetime)

	testCases := []struct {
		name        string
		globalOwner bool
		recorded    types.UID
		owners      []metav1.OwnerReference
		// annotations are the annotations of the secret.
		annotations map[string]string
	}{
		{name: "secret of another pod", owners: []metav1.OwnerReference{podOwner("other-host-pod-uid")}, annotations: translatorAnnotations()},
		{name: "secret of the host pod and another pod", owners: []metav1.OwnerReference{podOwner("other-host-pod-uid"), podOwner(hostPodUID)}, annotations: translatorAnnotations()},
		{name: "secret without owner and a global owner", globalOwner: true, annotations: translatorAnnotations()},
		{name: "secret without owner and no global owner"},
		{name: "synced secret without owner and no global owner", annotations: syncedAnnotations()},
		{name: "synced secret of the vCluster service", globalOwner: true, owners: []metav1.OwnerReference{serviceOwner()}, annotations: syncedAnnotations()},
		{name: "secret of the vCluster service without the annotations of the translator", globalOwner: true, owners: []metav1.OwnerReference{serviceOwner()}},
		{name: "synced secret of the host pod", owners: []metav1.OwnerReference{podOwner(hostPodUID)}, annotations: syncedAnnotations()},
		{name: "secret of the host pod without the annotations of the translator", owners: []metav1.OwnerReference{podOwner(hostPodUID)}},
		{name: "secret without owner and a host pod that keeps the UID of the missing secret", recorded: tokenSecretUID, annotations: translatorAnnotations()},
		{name: "secret of the vCluster service and a host pod that keeps the UID of the missing secret", globalOwner: true, recorded: tokenSecretUID, owners: []metav1.OwnerReference{serviceOwner()}, annotations: translatorAnnotations()},
		{name: "secret of the host pod and a host pod that keeps the UID of the missing secret", recorded: tokenSecretUID, owners: []metav1.OwnerReference{podOwner(hostPodUID)}, annotations: translatorAnnotations()},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			if testCase.globalOwner {
				setGlobalOwner(t, vclusterService())
			}
			pPod := recordedHostPod(testCase.recorded)
			f := newFixture(t, now.Add(-time.Hour), nil, []runtime.Object{pPod}, []runtime.Object{virtualPod()})
			assert.Equal(t, f.reconcile(t), ctrl.Result{RequeueAfter: retryInterval})

			secret := tokenSecretWith(dueToken)
			secret.UID = "replacement-secret-uid"
			secret.OwnerReferences = testCase.owners
			secret.Annotations = testCase.annotations
			assert.NilError(t, f.hostClient.Create(context.Background(), secret))

			// The pod syncer finds the secret by its name in each sync.
			current := &corev1.Secret{}
			assert.NilError(t, f.hostClient.Get(context.Background(), client.ObjectKeyFromObject(secret), current))
			assert.NilError(t, token.SetPodAsOwner(context.Background(), pPod, f.hostClient, current))

			f.refresher.now = func() time.Time { return now.Add(retryInterval) }
			assert.Equal(t, f.reconcile(t), ctrl.Result{RequeueAfter: retryInterval})
			assert.Equal(t, f.attempts, 0)
			assert.Equal(t, f.storedToken(t, true), dueToken)
			assert.NilError(t, f.hostClient.Get(context.Background(), client.ObjectKeyFromObject(secret), current))
			assert.DeepEqual(t, current.OwnerReferences, testCase.owners)
		})
	}
}

// earlierSetPodAsOwner is the owner update of the pod syncer in the versions
// before the token refresh. It does not identify the secret. It replaces the
// global owner with the host pod, or it adds the host pod to the owners.
func earlierSetPodAsOwner(ctx context.Context, pPod *corev1.Pod, pClient client.Client, secret *corev1.Secret) error {
	podOwnerReference := metav1.OwnerReference{
		APIVersion: corev1.SchemeGroupVersion.Version,
		Kind:       token.PodKind,
		Name:       pPod.GetName(),
		UID:        pPod.GetUID(),
	}

	if translate.Owner != nil {
		for i, owner := range secret.OwnerReferences {
			if owner.UID == translate.Owner.GetUID() {
				secret.OwnerReferences[i] = podOwnerReference
				break
			}
		}
	} else {
		for _, owner := range secret.OwnerReferences {
			if equality.Semantic.DeepEqual(owner, podOwnerReference) {
				return nil
			}
		}
		secret.OwnerReferences = append(secret.OwnerReferences, podOwnerReference)
	}

	return pClient.Update(ctx, secret)
}

// TestRefreshSecretAdoptedByEarlierVersion makes sure that the refresher
// does not write a token to a secret of a tenant that an earlier version
// gave to the host pod. A virtual secret with the name <pod>-sa-token has the
// host name of the token secret of the pod. The earlier pod syncer set the
// host pod as owner of such a synced secret. The host pod of an earlier
// version keeps no secret UID, thus only the secret tells what it is.
func TestRefreshSecretAdoptedByEarlierVersion(t *testing.T) {
	legacyToken := testToken(t, now.Add(-24*time.Hour), tenYears)

	testCases := []struct {
		name        string
		globalOwner bool
		// tenant tells that the secret syncer made the secret for a virtual
		// secret. Else the translator of the earlier version made it.
		tenant bool
		// tokenKey tells that the secret of the tenant has the key in which
		// the host pod expects its token.
		tokenKey bool
	}{
		{name: "secret of a tenant and a global owner", globalOwner: true, tenant: true},
		{name: "secret of a tenant and no global owner", tenant: true},
		{name: "secret of a tenant with the token key and a global owner", globalOwner: true, tenant: true, tokenKey: true},
		{name: "secret of a tenant with the token key and no global owner", tenant: true, tokenKey: true},
		{name: "token secret and a global owner", globalOwner: true},
		{name: "token secret and no global owner"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			if testCase.globalOwner {
				setGlobalOwner(t, vclusterService())
			}

			secret := tokenSecretWith(legacyToken)
			secret.OwnerReferences = translate.GetOwnerReference(nil)
			if testCase.tenant {
				// The secret syncer gives the host secret this metadata. The
				// tenant can set each annotation of the virtual secret.
				vSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
					Name:        podName + "-sa-token",
					Namespace:   podNamespace,
					UID:         "virtual-secret-uid",
					Annotations: translatorAnnotations(),
				}}
				secret = translate.HostMetadata(vSecret, types.NamespacedName{Namespace: hostNamespace, Name: tokenSecret})
				assert.Equal(t, secret.Annotations[translate.NameAnnotation], vSecret.Name)
				secret.Data = map[string][]byte{"password": []byte("of-the-tenant")}
				if testCase.tokenKey {
					secret.Data[volumeName] = []byte(legacyToken)
				}
			}
			secret.UID = tokenSecretUID
			assert.Equal(t, len(secret.OwnerReferences) == 1, testCase.globalOwner)
			before := maps.Clone(secret.Data)

			pPod := hostPod(secretSource(), nil)
			f := newFixture(t, now.Add(-time.Hour), nil, []runtime.Object{pPod, secret}, []runtime.Object{virtualPod()})
			ctx := context.Background()
			key := client.ObjectKeyFromObject(secret)
			assert.Equal(t, translate.Default.HostName(nil, podName+"-sa-token", podNamespace), key)

			// The pod syncer of the earlier version syncs the pod.
			current := &corev1.Secret{}
			assert.NilError(t, f.hostClient.Get(ctx, key, current))
			assert.NilError(t, earlierSetPodAsOwner(ctx, pPod, f.hostClient, current))
			assert.NilError(t, f.hostClient.Get(ctx, key, current))
			assert.DeepEqual(t, current.OwnerReferences, []metav1.OwnerReference{podOwner(hostPodUID)})

			// After the upgrade, the pod syncer and the refresher find the
			// secret by its name.
			assert.NilError(t, token.SetPodAsOwner(ctx, pPod, f.hostClient, current))
			result := f.reconcile(t)
			assert.NilError(t, f.hostClient.Get(ctx, key, current))
			if testCase.tenant {
				assert.Equal(t, result, ctrl.Result{RequeueAfter: retryInterval})
				assert.Equal(t, f.attempts, 0)
				assert.DeepEqual(t, current.Data, before)
				return
			}

			assert.Equal(t, result.RequeueAfter, refreshAt(now).Sub(now))
			assert.Equal(t, f.attempts, 1)
			assert.Equal(t, string(current.Data[volumeName]), f.requests[0].Status.Token)
			assert.DeepEqual(t, current.OwnerReferences, []metav1.OwnerReference{podOwner(hostPodUID)})
		})
	}
}

// TestRefreshSecretOwnerHandoff follows a new token secret from the
// translator to the pod syncer. The translator creates the secret with the
// vCluster service as owner, or with no owner if the vCluster has no global
// owner. The pod syncer then sets the host pod as owner. The refresher waits
// for this change before it writes a token.
func TestRefreshSecretOwnerHandoff(t *testing.T) {
	testCases := []struct {
		name        string
		globalOwner bool
		recorded    types.UID
	}{
		{name: "vCluster service owns the new secret", globalOwner: true, recorded: tokenSecretUID},
		{name: "vCluster service owns the new secret of a host pod of an earlier version", globalOwner: true},
		{name: "new secret without owner", recorded: tokenSecretUID},
		{name: "new secret without owner of a host pod of an earlier version"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			if testCase.globalOwner {
				setGlobalOwner(t, vclusterService())
			}
			issued := now.Add(-10 * time.Minute)
			firstToken := testToken(t, issued, podLifetime)
			secret := tokenSecretWith(firstToken)
			secret.UID = tokenSecretUID
			secret.OwnerReferences = translate.GetOwnerReference(nil)
			secret.Annotations = translatorAnnotations()
			assert.Equal(t, len(secret.OwnerReferences) == 1, testCase.globalOwner)
			pPod := recordedHostPod(testCase.recorded)
			f := newFixture(t, now.Add(-time.Hour), nil, []runtime.Object{pPod, secret}, []runtime.Object{virtualPod()})

			// The token is not due. The refresher reads it and requeues the
			// pod for its due time.
			assert.Equal(t, f.reconcile(t), ctrl.Result{RequeueAfter: refreshAt(issued).Sub(now)})
			assert.Equal(t, f.attempts, 0)

			// The token is due, and the pod syncer did not move the secret
			// yet. The refresher does not write and tries again.
			dueAt := refreshAt(issued)
			f.refresher.now = func() time.Time { return dueAt }
			assert.Equal(t, f.reconcile(t), ctrl.Result{RequeueAfter: retryInterval})
			assert.Equal(t, f.attempts, 0)
			assert.Equal(t, f.storedToken(t, true), firstToken)

			// The pod syncer sets the host pod as owner of the secret.
			current := &corev1.Secret{}
			assert.NilError(t, f.hostClient.Get(context.Background(), client.ObjectKeyFromObject(secret), current))
			assert.NilError(t, token.SetPodAsOwner(context.Background(), pPod, f.hostClient, current))

			result := f.reconcile(t)
			assert.Equal(t, result.RequeueAfter, refreshAt(now).Sub(dueAt))
			assert.Equal(t, f.attempts, 1)
			assert.NilError(t, f.hostClient.Get(context.Background(), client.ObjectKeyFromObject(secret), current))
			assert.Equal(t, string(current.Data[volumeName]), f.requests[0].Status.Token)
			assert.DeepEqual(t, current.OwnerReferences, []metav1.OwnerReference{{APIVersion: "v1", Kind: token.PodKind, Name: pPod.Name, UID: hostPodUID}})
		})
	}
}

// TestFinishedPodSecretOwnerHandoff makes sure that the refresher tries a
// finished pod again while its new token secret waits for the pod syncer.
// Only pod events start a reconcile, thus the owner update of the secret
// does not start one. A stop would keep the legacy token in the secret.
func TestFinishedPodSecretOwnerHandoff(t *testing.T) {
	legacyToken := testToken(t, now.Add(-24*time.Hour), tenYears)

	testCases := []struct {
		name        string
		globalOwner bool
		recorded    types.UID
	}{
		{name: "vCluster service owns the new secret", globalOwner: true},
		{name: "new secret without owner", recorded: tokenSecretUID},
		{name: "new secret without owner of a host pod of an earlier version"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			if testCase.globalOwner {
				setGlobalOwner(t, vclusterService())
			}
			secret := tokenSecretWith(legacyToken)
			secret.UID = tokenSecretUID
			secret.OwnerReferences = translate.GetOwnerReference(nil)
			secret.Annotations = translatorAnnotations()
			pPod := recordedHostPod(testCase.recorded)
			pPod.Status.Phase = corev1.PodSucceeded
			f := newFixture(t, now.Add(-time.Hour), nil, []runtime.Object{pPod, secret}, []runtime.Object{virtualPod()})

			assert.Equal(t, f.reconcile(t), ctrl.Result{RequeueAfter: retryInterval})
			assert.Equal(t, f.attempts, 0)
			assert.Equal(t, f.storedToken(t, true), legacyToken)

			// The pod syncer sets the host pod as owner of the secret.
			current := &corev1.Secret{}
			assert.NilError(t, f.hostClient.Get(context.Background(), client.ObjectKeyFromObject(secret), current))
			assert.NilError(t, token.SetPodAsOwner(context.Background(), pPod, f.hostClient, current))

			// The refresher replaces the legacy token one time and stops.
			assert.Equal(t, f.reconcile(t), ctrl.Result{})
			assert.Equal(t, f.attempts, 1)
			assert.Equal(t, f.storedToken(t, true), f.requests[0].Status.Token)
			assert.Equal(t, f.reconcile(t), ctrl.Result{})
			assert.Equal(t, f.attempts, 1)
		})
	}
}

// TestFinishedPodWithUnrelatedSecret makes sure that the refresher stops for
// a finished pod whose token secret is not verified. The refresher does not
// write to such a secret, and a later reconcile gives the same result.
func TestFinishedPodWithUnrelatedSecret(t *testing.T) {
	legacyToken := testToken(t, now.Add(-24*time.Hour), tenYears)

	testCases := []struct {
		name        string
		globalOwner bool
		owners      []metav1.OwnerReference
		// annotations are the annotations of the secret.
		annotations map[string]string
	}{
		{name: "secret of another pod", owners: []metav1.OwnerReference{podOwner("other-host-pod-uid")}, annotations: translatorAnnotations()},
		{name: "secret without owner"},
		{name: "synced secret without owner", annotations: syncedAnnotations()},
		{name: "synced secret of the vCluster service", globalOwner: true, owners: []metav1.OwnerReference{serviceOwner()}, annotations: syncedAnnotations()},
		{name: "synced secret of the host pod", owners: []metav1.OwnerReference{podOwner(hostPodUID)}, annotations: syncedAnnotations()},
		{name: "secret of the host pod without the annotations of the translator", owners: []metav1.OwnerReference{podOwner(hostPodUID)}},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			if testCase.globalOwner {
				setGlobalOwner(t, vclusterService())
			}
			secret := tokenSecretWith(legacyToken)
			secret.OwnerReferences = testCase.owners
			secret.Annotations = testCase.annotations
			pPod := hostPod(secretSource(), nil)
			pPod.Status.Phase = corev1.PodSucceeded
			f := newFixture(t, now.Add(-time.Hour), nil, []runtime.Object{pPod, secret}, []runtime.Object{virtualPod()})

			assert.Equal(t, f.reconcile(t), ctrl.Result{})
			assert.Equal(t, f.attempts, 0)
			assert.Equal(t, f.storedToken(t, true), legacyToken)
		})
	}
}

// TestRefreshSecretReplacedDuringTokenRequest makes sure that the refresher
// writes a token only to the token secret that it read and checked. It
// replaces the secret while the token request runs.
func TestRefreshSecretReplacedDuringTokenRequest(t *testing.T) {
	dueToken := testToken(t, now.Add(-50*time.Minute), podLifetime)

	testCases := []struct {
		name   string
		owners []metav1.OwnerReference
	}{
		{name: "secret of another pod", owners: []metav1.OwnerReference{podOwner("other-host-pod-uid")}},
		{name: "secret without owner"},
		{name: "secret with a different UID and the host pod as owner", owners: []metav1.OwnerReference{podOwner(hostPodUID)}},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			original := tokenSecretWith(dueToken)
			original.UID = tokenSecretUID
			f := newFixture(t, now.Add(-time.Hour), nil, []runtime.Object{recordedHostPod(tokenSecretUID), original}, []runtime.Object{virtualPod()})
			replacement := tokenSecretWith("unrelated-data")
			replacement.UID = "replacement-secret-uid"
			replacement.OwnerReferences = testCase.owners
			prependTokenHook(f, func() {
				assert.NilError(t, f.hostClient.Delete(context.Background(), original))
				assert.NilError(t, f.hostClient.Create(context.Background(), replacement))
			})

			assert.Equal(t, f.reconcile(t), ctrl.Result{RequeueAfter: retryInterval})
			assert.Equal(t, f.attempts, 1)
			got := &corev1.Secret{}
			assert.NilError(t, f.hostClient.Get(context.Background(), client.ObjectKeyFromObject(original), got))
			assert.DeepEqual(t, got.OwnerReferences, testCase.owners)
			assert.Equal(t, string(got.Data[volumeName]), "unrelated-data")
		})
	}
}

// TestRefreshHostPodReplacedDuringTokenRequest makes sure that the refresher
// does not write the token of the old virtual pod to a new host pod with the
// same name. It replaces the host pod and the virtual pod while the token
// request runs.
func TestRefreshHostPodReplacedDuringTokenRequest(t *testing.T) {
	dueToken := testToken(t, now.Add(-50*time.Minute), podLifetime)
	newToken := testToken(t, now, podLifetime)

	testCases := []struct {
		name       string
		secretMode bool
	}{
		{name: "annotation"},
		{name: "secret", secretMode: true},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			objects := finishedPodObjects(corev1.PodRunning, testCase.secretMode, dueToken)
			f := newFixture(t, now.Add(-time.Hour), nil, objects, []runtime.Object{virtualPod()})
			prependTokenHook(f, func() {
				// The pod syncer deletes the old pods. A new virtual pod with
				// the same name gets a new host pod and a new token secret.
				for _, obj := range objects {
					assert.NilError(t, f.hostClient.Delete(context.Background(), obj.(client.Object)))
				}
				assert.NilError(t, f.virtualClient.Delete(context.Background(), virtualPod()))
				vPod := virtualPod()
				vPod.UID = "new-virtual-uid"
				assert.NilError(t, f.virtualClient.Create(context.Background(), vPod))

				for _, obj := range finishedPodObjects(corev1.PodRunning, testCase.secretMode, newToken) {
					obj := obj.(client.Object)
					obj.SetResourceVersion("")
					if pod, ok := obj.(*corev1.Pod); ok {
						pod.UID = "new-host-pod-uid"
						pod.Annotations[translate.UIDAnnotation] = string(vPod.UID)
						pod.Annotations[podtranslate.UIDAnnotation] = string(vPod.UID)
					} else {
						obj.SetOwnerReferences([]metav1.OwnerReference{podOwner("new-host-pod-uid")})
					}
					assert.NilError(t, f.hostClient.Create(context.Background(), obj))
				}
			})

			// The new pod has a new token, thus the refresher requeues it for
			// the due time of that token.
			result := f.reconcile(t)
			assert.Equal(t, f.attempts, 1)
			assert.Equal(t, f.requests[0].Spec.BoundObjectRef.UID, podUID)
			assert.Equal(t, f.storedToken(t, testCase.secretMode), newToken)
			wantNext := nextDueTime(newToken, podLifetime, "new-virtual-uid", now)
			assert.Equal(t, result.RequeueAfter, wantNext.Sub(now))
		})
	}
}

// TestRefreshHostPodDeletedDuringTokenRequest makes sure that the refresher
// stops when the host pod goes away while the token request runs.
func TestRefreshHostPodDeletedDuringTokenRequest(t *testing.T) {
	pPod := hostPod(annotationSource(), map[string]string{tokenKey: testToken(t, now.Add(-50*time.Minute), podLifetime)})
	f := newFixture(t, now.Add(-time.Hour), nil, []runtime.Object{pPod}, []runtime.Object{virtualPod()})
	prependTokenHook(f, func() {
		assert.NilError(t, f.hostClient.Delete(context.Background(), pPod))
	})

	assert.Equal(t, f.reconcile(t), ctrl.Result{})
	assert.Equal(t, f.attempts, 1)
}

// TestRefreshObjectChangedDuringTokenRequest makes sure that the refresher
// reads an object again when it changed during the token request. Then it
// writes the token that it received if the token is still due, and does not
// request a second token.
func TestRefreshObjectChangedDuringTokenRequest(t *testing.T) {
	dueToken := testToken(t, now.Add(-50*time.Minute), podLifetime)
	freshIssued := now.Add(-time.Minute)
	freshToken := testToken(t, freshIssued, podLifetime)

	testCases := []struct {
		name       string
		secretMode bool
		change     func(obj client.Object)
		wantToken  func(f *fixture) string
		wantNext   time.Duration
	}{
		{
			name:      "pod status changed",
			change:    func(obj client.Object) { obj.(*corev1.Pod).Status.Phase = corev1.PodRunning },
			wantToken: func(f *fixture) string { return f.requests[0].Status.Token },
			wantNext:  refreshAt(now).Sub(now),
		},
		{
			name:       "secret received a label",
			secretMode: true,
			change:     func(obj client.Object) { obj.SetLabels(map[string]string{"team": "a"}) },
			wantToken:  func(f *fixture) string { return f.requests[0].Status.Token },
			wantNext:   refreshAt(now).Sub(now),
		},
		{
			// The host pod is not the only owner now. The refresher does
			// not write the token that it received.
			name:       "secret received a second owner",
			secretMode: true,
			change: func(obj client.Object) {
				obj.SetOwnerReferences(append(obj.GetOwnerReferences(), podOwner("other-host-pod-uid")))
			},
			wantToken: func(*fixture) string { return dueToken },
			wantNext:  retryInterval,
		},
		{
			// A token that is not due needs no new token.
			name:      "pod received a new token",
			change:    func(obj client.Object) { obj.(*corev1.Pod).Annotations[tokenKey] = freshToken },
			wantToken: func(*fixture) string { return freshToken },
			wantNext:  refreshAt(freshIssued).Sub(now),
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			objects := finishedPodObjects(corev1.PodPending, testCase.secretMode, dueToken)
			f := newFixture(t, now.Add(-time.Hour), nil, objects, []runtime.Object{virtualPod()})
			prependTokenHook(f, func() {
				obj := objects[0].(client.Object).DeepCopyObject().(client.Object)
				assert.NilError(t, f.hostClient.Get(context.Background(), client.ObjectKeyFromObject(obj), obj))
				testCase.change(obj)
				assert.NilError(t, f.hostClient.Update(context.Background(), obj))
			})

			result := f.reconcile(t)
			assert.Equal(t, f.attempts, 1)
			assert.Equal(t, f.storedToken(t, testCase.secretMode), testCase.wantToken(f))
			assert.Equal(t, result.RequeueAfter, testCase.wantNext)
		})
	}
}

// staleCacheClient is a host client whose reads give the objects in objects,
// as a cache that did not get the later changes. Its writes go to the API
// server.
type staleCacheClient struct {
	client.Client
	objects map[client.ObjectKey]client.Object
}

func (c staleCacheClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if cached, ok := c.objects[key]; ok && reflect.TypeOf(cached) == reflect.TypeOf(obj) {
		reflect.ValueOf(obj).Elem().Set(reflect.ValueOf(cached.DeepCopyObject()).Elem())
		return nil
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

// TestRefreshReadsAPIServerAfterConflict makes sure that the refresher reads
// the objects from the API server after a write finds a changed object. The
// cache can keep the old object for some time.
func TestRefreshReadsAPIServerAfterConflict(t *testing.T) {
	pPod := hostPod(annotationSource(), map[string]string{tokenKey: testToken(t, now.Add(-50*time.Minute), podLifetime)})
	f := newFixture(t, now.Add(-time.Hour), nil, []runtime.Object{pPod}, []runtime.Object{virtualPod()})
	cached := &corev1.Pod{}
	assert.NilError(t, f.hostClient.Get(context.Background(), client.ObjectKeyFromObject(pPod), cached))
	f.refresher.hostClient = staleCacheClient{Client: f.hostClient, objects: map[client.ObjectKey]client.Object{client.ObjectKeyFromObject(pPod): cached}}

	// The kubelet changes the pod status. The cache does not have this change.
	changed := cached.DeepCopy()
	changed.Status.Phase = corev1.PodRunning
	assert.NilError(t, f.hostClient.Update(context.Background(), changed))

	assert.Equal(t, f.reconcile(t).RequeueAfter, refreshAt(now).Sub(now))
	assert.Equal(t, f.attempts, 1)
	assert.Equal(t, f.annotationToken(t), f.requests[0].Status.Token)
}

// conflictClient is a host client whose patches always fail with a conflict,
// as when a different writer changes the object after each read.
type conflictClient struct {
	client.Client
	patches *int
}

func (c conflictClient) Patch(_ context.Context, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
	*c.patches++
	return kerrors.NewConflict(corev1.Resource("pods"), obj.GetName(), errors.New("object changed"))
}

// TestReconcileStopsAfterMaxAttempts makes sure that a reconcile stops after
// maxAttempts stale writes and tries the pod again after retryInterval. The
// refresher requests the token only one time for all passes.
func TestReconcileStopsAfterMaxAttempts(t *testing.T) {
	dueToken := testToken(t, now.Add(-50*time.Minute), podLifetime)
	pPod := hostPod(annotationSource(), map[string]string{tokenKey: dueToken})
	f := newFixture(t, now.Add(-time.Hour), nil, []runtime.Object{pPod}, []runtime.Object{virtualPod()})
	patches := 0
	f.refresher.hostClient = conflictClient{Client: f.hostClient, patches: &patches}

	assert.Equal(t, f.reconcile(t), ctrl.Result{RequeueAfter: retryInterval})
	assert.Equal(t, patches, maxAttempts)
	assert.Equal(t, f.attempts, 1)
	assert.Equal(t, f.annotationToken(t), dueToken)
}
