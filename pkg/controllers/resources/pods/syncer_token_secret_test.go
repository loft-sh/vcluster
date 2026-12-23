package pods

import (
	"context"
	"testing"

	"github.com/loft-sh/vcluster/pkg/controllers/resources/pods/token"
	"github.com/loft-sh/vcluster/pkg/controllers/resources/pods/tokenrefresh"
	"github.com/loft-sh/vcluster/pkg/scheme"
	"github.com/loft-sh/vcluster/pkg/syncer/synccontext"
	syncertesting "github.com/loft-sh/vcluster/pkg/syncer/testing"
	testingutil "github.com/loft-sh/vcluster/pkg/util/testing"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	"gotest.tools/v3/assert"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// TestTokenSecretOwnerSync makes sure that the pod syncer sets a host pod as
// owner only of the token secret of this pod. The pod syncer and the token
// refresher find the secret by its name. After the token secret is deleted,
// a different secret can get this name. The owner update of the pod syncer
// must not make the token refresher write a token to such a secret.
func TestTokenSecretOwnerSync(t *testing.T) {
	const (
		tokenKey      = "kube-api-access-abcde"
		hostPodUID    = types.UID("host-pod-uid")
		secretUID     = types.UID("secret-uid")
		serviceUID    = types.UID("vcluster-service-uid")
		refreshedData = "refreshed-token"
	)
	previousOwner, previousTranslator := translate.Owner, translate.Default
	t.Cleanup(func() { translate.Owner, translate.Default = previousOwner, previousTranslator })

	otherPod := metav1.OwnerReference{APIVersion: "v1", Kind: "Pod", Name: "other", UID: "other-host-pod-uid"}
	service := metav1.OwnerReference{APIVersion: "v1", Kind: "Service", Name: "vcluster", UID: serviceUID, Controller: ptr.To(false)}
	hostPod := func(name string) metav1.OwnerReference {
		return metav1.OwnerReference{APIVersion: "v1", Kind: "Pod", Name: name, UID: hostPodUID}
	}

	// translatorAnnotations are the annotations of a secret that the
	// translator creates.
	translatorAnnotations := map[string]string{translate.SkipBackSyncInMultiNamespaceMode: "true"}
	// syncedAnnotations are the annotations of a host secret that the secret
	// syncer manages for a virtual secret with the name of the token secret.
	// The tenant set the skip annotation on the virtual secret.
	syncedAnnotations := map[string]string{
		translate.SkipBackSyncInMultiNamespaceMode: "true",
		translate.NameAnnotation:                   "web-sa-token",
		translate.NamespaceAnnotation:              "team",
	}

	testCases := []struct {
		name        string
		globalOwner bool
		// recorded is the secret UID that the host pod keeps. A host pod of
		// an earlier version keeps no UID.
		recorded types.UID
		owners   func(hostPodName string) []metav1.OwnerReference
		// annotations are the annotations of the secret.
		annotations map[string]string
		// wantAdopted tells that the pod syncer sets the host pod as the
		// only owner.
		wantAdopted bool
		wantRefresh bool
	}{
		{
			name:   "secret without owner",
			owners: func(string) []metav1.OwnerReference { return nil },
		},
		{
			name:        "synced secret without owner",
			owners:      func(string) []metav1.OwnerReference { return nil },
			annotations: syncedAnnotations,
		},
		{
			name:        "synced secret of the vCluster service",
			globalOwner: true,
			owners:      func(string) []metav1.OwnerReference { return []metav1.OwnerReference{service} },
			annotations: syncedAnnotations,
		},
		{
			name:        "secret of the vCluster service without the annotations of the translator",
			globalOwner: true,
			owners:      func(string) []metav1.OwnerReference { return []metav1.OwnerReference{service} },
		},
		{
			name:        "secret of another pod",
			owners:      func(string) []metav1.OwnerReference { return []metav1.OwnerReference{otherPod} },
			annotations: translatorAnnotations,
		},
		{
			name:        "secret of the host pod and another pod",
			owners:      func(name string) []metav1.OwnerReference { return []metav1.OwnerReference{otherPod, hostPod(name)} },
			annotations: translatorAnnotations,
		},
		{
			name:        "secret without owner and a different UID than the host pod keeps",
			recorded:    "missing-secret-uid",
			owners:      func(string) []metav1.OwnerReference { return nil },
			annotations: translatorAnnotations,
		},
		{
			name:        "secret of the vCluster service and a different UID than the host pod keeps",
			globalOwner: true,
			recorded:    "missing-secret-uid",
			owners:      func(string) []metav1.OwnerReference { return []metav1.OwnerReference{service} },
			annotations: translatorAnnotations,
		},
		{
			name:        "secret of the host pod and a different UID than the host pod keeps",
			recorded:    "missing-secret-uid",
			owners:      func(name string) []metav1.OwnerReference { return []metav1.OwnerReference{hostPod(name)} },
			annotations: translatorAnnotations,
		},
		{
			// An earlier version did not identify the secret before it set
			// the host pod as an owner. The secret can be one of a tenant.
			name:        "host pod of an earlier version owns a synced secret",
			owners:      func(name string) []metav1.OwnerReference { return []metav1.OwnerReference{hostPod(name)} },
			annotations: syncedAnnotations,
		},
		{
			name:        "host pod of an earlier version owns a synced secret and the vCluster has a global owner",
			globalOwner: true,
			owners:      func(name string) []metav1.OwnerReference { return []metav1.OwnerReference{hostPod(name)} },
			annotations: syncedAnnotations,
		},
		{
			name:   "host pod of an earlier version owns a secret without the annotations of the translator",
			owners: func(name string) []metav1.OwnerReference { return []metav1.OwnerReference{hostPod(name)} },
		},
		{
			// This is also the token secret of the pod after the secret
			// syncer started to manage it.
			name:        "host pod owns a synced secret whose UID it keeps",
			recorded:    secretUID,
			owners:      func(name string) []metav1.OwnerReference { return []metav1.OwnerReference{hostPod(name)} },
			annotations: syncedAnnotations,
		},
		{
			name:        "host pod of an earlier version owns the secret",
			owners:      func(name string) []metav1.OwnerReference { return []metav1.OwnerReference{hostPod(name)} },
			annotations: translatorAnnotations,
			wantRefresh: true,
		},
		{
			name:        "new secret without owner whose UID the host pod keeps",
			recorded:    secretUID,
			owners:      func(string) []metav1.OwnerReference { return nil },
			annotations: translatorAnnotations,
			wantAdopted: true,
			wantRefresh: true,
		},
		{
			name:        "new secret of the vCluster service for a host pod of an earlier version",
			globalOwner: true,
			owners:      func(string) []metav1.OwnerReference { return []metav1.OwnerReference{service} },
			annotations: translatorAnnotations,
			wantAdopted: true,
			wantRefresh: true,
		},
		{
			name:        "new secret without owner for a host pod of an earlier version",
			owners:      func(string) []metav1.OwnerReference { return nil },
			annotations: translatorAnnotations,
			wantAdopted: true,
			wantRefresh: true,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			ctx := context.Background()
			translate.Owner = nil
			if testCase.globalOwner {
				translate.Owner = &corev1.Service{
					TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
					ObjectMeta: metav1.ObjectMeta{Name: "vcluster", Namespace: testingutil.DefaultTestTargetNamespace, UID: serviceUID},
				}
			}

			vConfig := testingutil.NewFakeConfig()
			vConfig.Sync.ToHost.Pods.UseSecretsForSATokens = true
			hostClient := testingutil.NewFakeClient(scheme.Scheme)
			virtualClient := testingutil.NewFakeClient(scheme.Scheme)
			registerCtx := syncertesting.NewFakeRegisterContext(vConfig, hostClient, virtualClient)
			syncCtx := registerCtx.ToSyncContext("pods")

			vPod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team", UID: "web-uid"},
				Spec: corev1.PodSpec{
					ServiceAccountName: "builder",
					Volumes: []corev1.Volume{{Name: tokenKey, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{
						{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token", ExpirationSeconds: ptr.To(int64(3607))}},
					}}}}},
				},
			}
			secretName := token.SecretNameFromPodName(syncCtx, vPod.Name, vPod.Namespace)
			pPod := vPod.DeepCopy()
			pPod.Name = translate.Default.HostName(syncCtx, vPod.Name, vPod.Namespace).Name
			pPod.Namespace = testingutil.DefaultTestTargetNamespace
			pPod.UID = hostPodUID
			pPod.Labels = map[string]string{translate.MarkerLabel: translate.VClusterName, translate.NamespaceLabel: vPod.Namespace}
			pPod.Annotations = map[string]string{
				translate.NameAnnotation:          vPod.Name,
				translate.NamespaceAnnotation:     vPod.Namespace,
				translate.KindAnnotation:          corev1.SchemeGroupVersion.WithKind("Pod").String(),
				translate.HostNameAnnotation:      pPod.Name,
				translate.HostNamespaceAnnotation: pPod.Namespace,
				translate.UIDAnnotation:           string(vPod.UID),
			}
			if testCase.recorded != "" {
				pPod.Annotations[token.SecretUIDAnnotation] = string(testCase.recorded)
			}
			pPod.Spec.Volumes[0].Projected.Sources[0] = corev1.VolumeProjection{Secret: &corev1.SecretProjection{
				LocalObjectReference: corev1.LocalObjectReference{Name: secretName.Name},
				Items:                []corev1.KeyToPath{{Key: tokenKey, Path: "token"}},
			}}
			assert.NilError(t, virtualClient.Create(ctx, vPod))
			assert.NilError(t, hostClient.Create(ctx, pPod))

			requests := 0
			clientset := fake.NewClientset()
			clientset.PrependReactor("create", "serviceaccounts", func(action k8stesting.Action) (bool, runtime.Object, error) {
				requests++
				request := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenRequest).DeepCopy()
				request.Status.Token = refreshedData
				return true, request, nil
			})
			refresher := tokenrefresh.New(registerCtx, clientset)
			reconcile := func() {
				t.Helper()
				_, err := refresher.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pPod)})
				assert.NilError(t, err)
			}

			// The token secret does not exist.
			reconcile()
			assert.Equal(t, requests, 0)

			wantOwners := testCase.owners(pPod.Name)
			assert.NilError(t, hostClient.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: secretName.Name, Namespace: secretName.Namespace, UID: secretUID, OwnerReferences: wantOwners, Annotations: testCase.annotations},
				Data:       map[string][]byte{"other": []byte("keep")},
			}))
			if testCase.wantAdopted {
				wantOwners = []metav1.OwnerReference{hostPod(pPod.Name)}
			}

			// The pod syncer runs the owner update in each sync of the pod.
			assert.NilError(t, setSATokenSecretAsOwner(syncCtx, hostClient, vPod, pPod))
			stored := &corev1.Secret{}
			assert.NilError(t, hostClient.Get(ctx, secretName, stored))
			assert.DeepEqual(t, stored.OwnerReferences, wantOwners)

			reconcile()
			assert.NilError(t, hostClient.Get(ctx, secretName, stored))
			assert.DeepEqual(t, stored.OwnerReferences, wantOwners)
			assert.Equal(t, string(stored.Data["other"]), "keep")
			if !testCase.wantRefresh {
				assert.Equal(t, requests, 0)
				_, found := stored.Data[tokenKey]
				assert.Assert(t, !found, "a secret that is not the token secret of the pod must not get a token")
				return
			}
			assert.Equal(t, requests, 1)
			assert.Equal(t, string(stored.Data[tokenKey]), refreshedData)
		})
	}
}

// TestSyncSetsHostPodAsTokenSecretOwner makes sure that a sync of a pod sets
// the host pod as the owner of its new token secret. The token refresher
// writes a token only after this owner update.
func TestSyncSetsHostPodAsTokenSecretOwner(t *testing.T) {
	const (
		hostPodUID = types.UID("host-pod-uid")
		secretUID  = types.UID("secret-uid")
	)
	previousOwner, previousTranslator := translate.Owner, translate.Default
	t.Cleanup(func() { translate.Owner, translate.Default = previousOwner, previousTranslator })

	vPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c1", Image: "nginx"}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	test := syncertesting.SyncTest{
		Name:                 "token secret owner",
		InitialVirtualState:  []runtime.Object{vPod.DeepCopy()},
		InitialPhysicalState: []runtime.Object{pVclusterService.DeepCopy(), pDNSService.DeepCopy()},
	}
	pClient, vClient, vConfig := test.Setup()
	registerContext := syncertesting.NewFakeRegisterContext(vConfig, pClient, vClient)
	registerContext.Config.Sync.ToHost.Pods.UseSecretsForSATokens = true
	syncCtx, syncer := syncertesting.FakeStartSyncer(t, registerContext, New)
	translate.Owner = nil

	pPod := vPod.DeepCopy()
	pPod.Name = translate.Default.HostName(syncCtx, vPod.Name, vPod.Namespace).Name
	pPod.Namespace = testingutil.DefaultTestTargetNamespace
	pPod.UID = hostPodUID
	pPod.Annotations = map[string]string{token.SecretUIDAnnotation: string(secretUID)}
	assert.NilError(t, pClient.Create(syncCtx, pPod.DeepCopy()))

	secretName := token.SecretNameFromPodName(syncCtx, vPod.Name, vPod.Namespace)
	assert.NilError(t, pClient.Create(syncCtx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        secretName.Name,
			Namespace:   secretName.Namespace,
			UID:         secretUID,
			Annotations: map[string]string{translate.SkipBackSyncInMultiNamespaceMode: "true"},
		},
	}))

	_, err := syncer.(*podSyncer).Sync(syncCtx, synccontext.NewSyncEventWithOld(
		pPod.DeepCopy(), pPod.DeepCopy(), vPod.DeepCopy(), vPod.DeepCopy(),
	))
	assert.NilError(t, err)

	stored := &corev1.Secret{}
	assert.NilError(t, pClient.Get(syncCtx, secretName, stored))
	assert.DeepEqual(t, stored.OwnerReferences, []metav1.OwnerReference{{APIVersion: "v1", Kind: token.PodKind, Name: pPod.Name, UID: hostPodUID}})
}
