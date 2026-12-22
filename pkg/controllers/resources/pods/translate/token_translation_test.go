package translate

import (
	"strings"
	"testing"

	"github.com/loft-sh/vcluster/pkg/scheme"
	generictesting "github.com/loft-sh/vcluster/pkg/syncer/testing"
	"github.com/loft-sh/vcluster/pkg/util/loghelper"
	testingutil "github.com/loft-sh/vcluster/pkg/util/testing"
	"gotest.tools/assert"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"

	satoken "github.com/loft-sh/vcluster/pkg/controllers/resources/pods/token"
)

// TestServiceAccountTokenTranslation makes sure that the translator requests
// the token with the lifetime of the projection, and not with a fixed long
// lifetime. In secret mode, the host pod must keep the UID of the token
// secret that the translator created. A value that the virtual pod gives for
// this annotation must not stay on the host pod.
func TestServiceAccountTokenTranslation(t *testing.T) {
	for _, secretsEnabled := range []bool{false, true} {
		name := "annotation mode"
		if secretsEnabled {
			name = "secret mode"
		}

		t.Run(name, func(t *testing.T) {
			var requests []*authenticationv1.TokenRequest
			clientset := fake.NewClientset()
			clientset.PrependReactor("create", "serviceaccounts", func(action k8stesting.Action) (bool, runtime.Object, error) {
				request := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenRequest).DeepCopy()
				requests = append(requests, request)
				request.Status.Token = "pod-token"
				return true, request, nil
			})

			pClient := testingutil.NewFakeClient(scheme.Scheme)
			pClient.Client = testingutil.WithUIDs(pClient.Client)
			vClient := testingutil.NewFakeClient(scheme.Scheme)
			registerCtx := generictesting.NewFakeRegisterContext(testingutil.NewFakeConfig(), pClient, vClient)
			tr := &translator{
				eventRecorder:                events.NewFakeRecorder(10),
				log:                          loghelper.New("pods-syncer-translator-test"),
				pClient:                      pClient,
				pReader:                      pClient,
				tokenClient:                  clientset,
				clusterDomain:                "cluster.local",
				serviceAccountSecretsEnabled: secretsEnabled,
			}

			vPod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team", UID: "web-uid"},
				Spec: corev1.PodSpec{
					Volumes: []corev1.Volume{{
						Name: "kube-api-access-abcde",
						VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
							Sources: []corev1.VolumeProjection{{
								ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token", ExpirationSeconds: ptr.To[int64](3607)},
							}},
						}},
					}},
				},
			}
			pPod := vPod.DeepCopy()
			pPod.Annotations = map[string]string{satoken.SecretUIDAnnotation: "uid-from-the-virtual-pod"}

			syncCtx := registerCtx.ToSyncContext("pods-syncer-translator-test")
			err := tr.translateVolumes(syncCtx, pPod, vPod)
			assert.NilError(t, err)

			assert.Equal(t, len(requests), 1)
			// The injected kube-api-access volume requests 3607 s, and the
			// syncer gives such a volume a token for one day.
			assert.Equal(t, *requests[0].Spec.ExpirationSeconds, int64(24*60*60))

			source := pPod.Spec.Volumes[0].Projected.Sources[0]
			assert.Assert(t, source.ServiceAccountToken == nil)
			if !secretsEnabled {
				assert.Assert(t, source.DownwardAPI != nil)
				fieldPath := source.DownwardAPI.Items[0].FieldRef.FieldPath
				annotation := strings.TrimSuffix(strings.TrimPrefix(fieldPath, "metadata.annotations['"), "']")
				assert.Assert(t, strings.HasPrefix(annotation, ServiceAccountTokenAnnotation))
				assert.Equal(t, pPod.Annotations[annotation], "pod-token")
				_, found := pPod.Annotations[satoken.SecretUIDAnnotation]
				assert.Assert(t, !found, "a host pod without a token secret must not keep a secret UID")
				return
			}

			assert.Assert(t, source.Secret != nil)
			secret := &corev1.Secret{}
			secretName := satoken.SecretNameFromPodName(syncCtx, vPod.Name, vPod.Namespace)
			assert.NilError(t, pClient.Get(syncCtx, secretName, secret))
			assert.Equal(t, source.Secret.Name, secretName.Name)
			assert.Equal(t, secret.StringData["kube-api-access-abcde"]+string(secret.Data["kube-api-access-abcde"]), "pod-token")
			assert.Assert(t, secret.UID != "")
			assert.Equal(t, pPod.Annotations[satoken.SecretUIDAnnotation], string(secret.UID))
		})
	}
}
