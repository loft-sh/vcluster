package token

import (
	"context"
	"errors"
	"fmt"

	"github.com/loft-sh/vcluster/pkg/mappings"
	"github.com/loft-sh/vcluster/pkg/syncer/synccontext"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
)

const (
	PodKind string = "Pod"

	// SecretUIDAnnotation is the host pod annotation that keeps the UID of
	// the token secret that the translator created for the pod. The
	// translator removes a value that comes from the virtual pod, and the
	// syncer does not sync a change of the annotation. An earlier version of
	// vCluster copies the annotation from the virtual pod.
	SecretUIDAnnotation = "vcluster.loft.sh/sa-token-secret-uid"
)

// ErrHostPodExists tells that a host pod has the name of the pod for which
// the syncer creates a token secret.
var ErrHostPodExists = errors.New("host pod exists")

// SecretState is the relation of a token secret to a host pod.
type SecretState int

const (
	// SecretForeign tells that the secret is not the verified token secret
	// of the pod. The syncer does not write to such a secret.
	SecretForeign SecretState = iota

	// SecretNew tells that the secret is in the state in which the
	// translator creates the token secret of the pod. The pod syncer did
	// not set the pod as its owner yet.
	SecretNew

	// SecretOwned tells that the pod is the only owner of the secret.
	SecretOwned
)

var PodServiceAccountTokenSecretName string

func SecretNameFromPodName(ctx *synccontext.SyncContext, podName, namespace string) types.NamespacedName {
	return mappings.VirtualToHost(ctx, fmt.Sprintf("%s-sa-token", podName), namespace, mappings.Secrets())
}

var ErrNotFound = errors.New("translate: not found")

func IgnoreAcceptableErrors(err error) error {
	if errors.Is(err, ErrNotFound) {
		return nil
	}

	return err
}

func GetSecretIfExists(ctx *synccontext.SyncContext, pClient client.Client, vPodName, vNamespace string) (*corev1.Secret, error) {
	secretName := SecretNameFromPodName(ctx, vPodName, vNamespace)
	secret := &corev1.Secret{}
	err := pClient.Get(ctx, types.NamespacedName{
		Name:      secretName.Name,
		Namespace: secretName.Namespace,
	}, secret)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return nil, ErrNotFound
		}

		return nil, err
	}

	return secret, nil
}

// SATokenSecret creates the token secret of vPod with tokens. It deletes a
// secret that has the same name first. It returns the new secret, thus the
// caller can keep its UID.
//
// The cache of the syncer can be late. Then the syncer does not see a host
// pod that it created, and it translates the virtual pod again. A new secret
// does not have the UID that this host pod keeps. Thus SATokenSecret reads
// the host pod pPod with pReader, which does not use the cache, before it
// deletes a secret. It returns ErrHostPodExists if the host pod exists.
func SATokenSecret(ctx *synccontext.SyncContext, pClient client.Client, pReader client.Reader, vPod *corev1.Pod, pPod types.NamespacedName, tokens map[string]string) (*corev1.Secret, error) {
	existingSecret, err := GetSecretIfExists(ctx, pClient, vPod.Name, vPod.Namespace)
	if err := IgnoreAcceptableErrors(err); err != nil {
		return nil, err
	}

	// check if we need to delete the secret
	if existingSecret != nil {
		err = pReader.Get(ctx, pPod, &corev1.Pod{})
		if err == nil {
			return nil, fmt.Errorf("%w: %s uses the secret %s", ErrHostPodExists, pPod, existingSecret.Name)
		} else if !kerrors.IsNotFound(err) {
			return nil, fmt.Errorf("get host pod %s: %w", pPod, err)
		}

		err = pClient.Delete(ctx, existingSecret)
		if err != nil && !kerrors.IsNotFound(err) {
			return nil, err
		}
	}

	// create to secret with the given token
	secretName := SecretNameFromPodName(ctx, vPod.Name, vPod.Namespace)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName.Name,
			Namespace: secretName.Namespace,

			Annotations: map[string]string{
				translate.SkipBackSyncInMultiNamespaceMode: "true",
			},
		},
		Type:       corev1.SecretTypeOpaque,
		StringData: tokens,
	}
	if translate.Owner != nil {
		secret.SetOwnerReferences(translate.GetOwnerReference(nil))
	}

	// create the service account secret
	err = pClient.Create(ctx, secret)
	if err != nil {
		return nil, err
	}

	return secret, nil
}

// CheckSecret tells how secret relates to pPod. The pod syncer and the token
// refresher find the token secret of a host pod by its name. A different
// secret can have this name, thus the name does not identify the secret. A
// virtual secret with the name <pod>-sa-token has the same host name.
//
// CheckSecret accepts only a secret with the annotations of a secret that
// SATokenSecret creates. If a virtual secret gets the name of a token secret,
// the secret syncer can start to manage the token secret. The token secret
// then has translate.NameAnnotation, and the secret syncer copies each change
// of its data to the virtual secret. CheckSecret does not accept such a
// secret, also if it has the UID that the host pod keeps.
//
// A host pod with SecretUIDAnnotation accepts only the secret with this UID.
// A host pod without the annotation is a pod of an earlier version, or a pod
// for which the translator created no token secret. An earlier version did
// not identify the secret before it changed the owners. It replaced the
// global owner with the host pod, or it added the host pod to the owners.
// Thus the owners do not identify the secret of such a pod.
func CheckSecret(secret *corev1.Secret, pPod *corev1.Pod) SecretState {
	if !hasTranslatorAnnotations(secret) {
		return SecretForeign
	}

	recorded := pPod.Annotations[SecretUIDAnnotation]
	if recorded != "" && recorded != string(secret.UID) {
		return SecretForeign
	}

	owners := secret.OwnerReferences
	if len(owners) == 1 && owners[0].Kind == PodKind && owners[0].UID == pPod.UID {
		return SecretOwned
	}
	if hasInitialOwners(owners, recorded != "") {
		return SecretNew
	}
	return SecretForeign
}

// hasInitialOwners tells if owners are the owners with which SATokenSecret
// creates a token secret: the global owner of the vCluster, or no owner if
// the vCluster has no global owner. recorded tells that the host pod keeps
// the UID of the secret. The UID identifies the secret, and the owner mode
// can change. Thus a secret with no owner is also new for such a pod. A
// secret that keeps a global owner is not new if the vCluster has no global
// owner.
func hasInitialOwners(owners []metav1.OwnerReference, recorded bool) bool {
	initial := translate.GetOwnerReference(nil)
	exact := len(owners) == len(initial) && (len(owners) == 0 || owners[0].UID == initial[0].UID)
	return exact || (recorded && len(owners) == 0)
}

// hasTranslatorAnnotations tells if secret has the annotations of a secret
// that SATokenSecret creates. Each version of vCluster that has token secrets
// sets the skip annotation on them. A syncer sets translate.NameAnnotation on
// each host secret that it manages for a virtual secret, and a tenant cannot
// remove it. SATokenSecret does not set it. These annotations do not
// identify the token secret of one pod.
func hasTranslatorAnnotations(secret *corev1.Secret) bool {
	_, synced := secret.Annotations[translate.NameAnnotation]
	return !synced && secret.Annotations[translate.SkipBackSyncInMultiNamespaceMode] == "true"
}

// SetPodAsOwner sets pPod as the only owner of secret, the new token secret
// of pPod. It does not change a secret that pPod owns, and it does not
// change a secret that CheckSecret does not accept for pPod.
func SetPodAsOwner(ctx context.Context, pPod *corev1.Pod, pClient client.Client, secret *corev1.Secret) error {
	switch CheckSecret(secret, pPod) {
	case SecretOwned:
		return nil
	case SecretNew:
		secret.OwnerReferences = []metav1.OwnerReference{{
			APIVersion: corev1.SchemeGroupVersion.Version,
			Kind:       PodKind,
			Name:       pPod.GetName(),
			UID:        pPod.GetUID(),
		}}
		return pClient.Update(ctx, secret)
	default:
		klog.FromContext(ctx).V(1).Info("secret is not the token secret of the pod, the syncer does not set the pod as its owner", "secret", client.ObjectKeyFromObject(secret).String(), "pod", client.ObjectKeyFromObject(pPod).String())
		return nil
	}
}
