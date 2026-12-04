package snapshot

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/go-logr/logr"
	snapshotapi "github.com/loft-sh/api/v5/pkg/snapshot"
	"github.com/loft-sh/vcluster/pkg/config"
	"github.com/loft-sh/vcluster/pkg/util/loghelper"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// syncedFromVirtual stamps obj with the metadata the syncer puts on the host copy of a virtual object.
func syncedFromVirtual[T client.Object](obj T) T {
	labels := obj.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	labels[translate.MarkerLabel] = testVClusterName
	obj.SetLabels(labels)

	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[translate.NameAnnotation] = "tenant-object"
	annotations[translate.NamespaceAnnotation] = "default"
	obj.SetAnnotations(annotations)
	return obj
}

func hostModeBase(t *testing.T, kind reconcilerKind, finalizer, requestKey string, objs ...client.Object) (reconcilerBase, client.Client) {
	t.Helper()

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("failed to register corev1 scheme: %v", err)
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	return reconcilerBase{
		vConfig:            &config.VirtualClusterConfig{HostNamespace: testRequestNamespace},
		requestsKubeClient: fakeClient,
		logger:             loghelper.NewFromExisting(logr.Discard(), "test"),
		eventRecorder:      events.NewFakeRecorder(10),
		isHostMode:         true,
		kind:               kind,
		finalizer:          finalizer,
		requestKey:         requestKey,
	}, fakeClient
}

// hostModeReconciler builds a snapshot Reconciler that watches the host namespace, as every
// non-standalone virtual cluster does. Reconciler shadows several reconcilerBase fields, so both
// copies are set.
func hostModeReconciler(t *testing.T, objs ...client.Object) (*Reconciler, client.Client) {
	t.Helper()

	base, fakeClient := hostModeBase(t, snapshotReconciler, ControllerFinalizer, snapshotapi.RequestKey, objs...)
	return &Reconciler{
		reconcilerBase: base,
		vConfig:        base.vConfig,
		logger:         base.logger,
		eventRecorder:  base.eventRecorder,
		isHostMode:     true,
	}, fakeClient
}

func getConfigMap(t *testing.T, c client.Client, name string) *corev1.ConfigMap {
	t.Helper()
	var cm corev1.ConfigMap
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: testRequestNamespace, Name: name}, &cm); err != nil {
		t.Fatalf("failed to get ConfigMap %s: %v", name, err)
	}
	return &cm
}

// TestReconcile_IgnoresSyncedSnapshotRequests pins that a tenant can't turn its own ConfigMap into a
// snapshot request. Its host copy carries whatever labels the tenant chose, so the controller must
// leave it alone, and only drop a finalizer an earlier version may have added.
func TestReconcile_IgnoresSyncedSnapshotRequests(t *testing.T) {
	tests := []struct {
		name          string
		synced        bool
		oldFinalizer  bool
		wantFinalizer bool
	}{
		{
			// control case: shows that the reconcile below would process the request
			name:          "request created on the host is processed",
			wantFinalizer: true,
		},
		{
			name:   "synced request is not processed",
			synced: true,
		},
		{
			name:         "finalizer on a synced request is removed",
			synced:       true,
			oldFinalizer: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cm := newRequestConfigMap(t, testRequestName, testSnapshotURL, snapshotapi.RequestPhaseNotStarted, metav1.Now())
			if tt.synced {
				cm = syncedFromVirtual(cm)
			}
			if tt.oldFinalizer {
				cm.Finalizers = []string{ControllerFinalizer}
			}
			dataBefore := cm.Data[snapshotapi.RequestKey]

			r, fakeClient := hostModeReconciler(t, cm)
			_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: testRequestNamespace, Name: testRequestName}})
			if err != nil {
				t.Fatalf("Reconcile returned error: %v", err)
			}

			got := getConfigMap(t, fakeClient, testRequestName)
			if hasFinalizer := slices.Contains(got.Finalizers, ControllerFinalizer); hasFinalizer != tt.wantFinalizer {
				t.Errorf("finalizer present = %v, want %v", hasFinalizer, tt.wantFinalizer)
			}
			if tt.synced && got.Data[snapshotapi.RequestKey] != dataBefore {
				t.Errorf("synced request was modified: %s", got.Data[snapshotapi.RequestKey])
			}
		})
	}
}

// TestRestoreReconcile_IgnoresSyncedRequests is the restore counterpart of
// TestReconcile_IgnoresSyncedSnapshotRequests.
func TestRestoreReconcile_IgnoresSyncedRequests(t *testing.T) {
	cm, err := CreateRestoreRequestConfigMap(testRequestNamespace, testVClusterName, RestoreRequest{
		RequestMetadata: snapshotapi.RequestMetadata{Name: testRequestName, CreationTimestamp: metav1.Now()},
		Spec:            RestoreRequestSpec{URL: testSnapshotURL},
	})
	if err != nil {
		t.Fatalf("failed to build restore request ConfigMap: %v", err)
	}
	cm.Name = testRequestName
	cm.Finalizers = []string{RestoreControllerFinalizer}
	cm = syncedFromVirtual(cm)
	dataBefore := cm.Data[RestoreRequestKey]

	base, fakeClient := hostModeBase(t, restoreReconciler, RestoreControllerFinalizer, RestoreRequestKey, cm)
	r := &RestoreReconciler{reconcilerBase: base}
	_, err = r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: testRequestNamespace, Name: testRequestName}})
	if err != nil {
		t.Fatalf("Reconcile returned error: %v", err)
	}

	got := getConfigMap(t, fakeClient, testRequestName)
	if slices.Contains(got.Finalizers, RestoreControllerFinalizer) {
		t.Error("the finalizer on a synced restore request should be removed")
	}
	if got.Data[RestoreRequestKey] != dataBefore {
		t.Errorf("synced restore request was modified: %s", got.Data[RestoreRequestKey])
	}
}

// TestResolveSnapshotOptions_RejectsSyncedSecret pins that a request never takes its storage options
// from a Secret the tenant wrote, even when a request with the same name exists on the host.
func TestResolveSnapshotOptions_RejectsSyncedSecret(t *testing.T) {
	options := &snapshotapi.Options{Type: "s3"}
	options.S3.Bucket = "tenant-bucket"
	optionsJSON, err := json.Marshal(options)
	if err != nil {
		t.Fatalf("marshal options: %v", err)
	}
	secret := syncedFromVirtual(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      testRequestName,
			Namespace: testRequestNamespace,
			Labels:    map[string]string{snapshotapi.SnapshotRequestLabel: ""},
		},
		Data: map[string][]byte{snapshotapi.OptionsKey: optionsJSON},
	})

	r, _ := hostModeReconciler(t, secret)
	cm := newRequestConfigMap(t, testRequestName, testRequestURL, snapshotapi.RequestPhaseCreatingEtcdBackup, metav1.Now())
	got, requeue, err := r.resolveSnapshotOptions(context.Background(), cm, snapshotRequest())
	if err == nil || got != nil || requeue {
		t.Fatalf("a synced Secret must be rejected: got options=%v requeue=%v err=%v", got, requeue, err)
	}
}

// TestCancelPreviousRequests_IgnoresSyncedRequests pins that a tenant can't block snapshots with a
// synced ConfigMap that looks like a request still being canceled, and that a new request doesn't
// write to the tenant's object.
func TestCancelPreviousRequests_IgnoresSyncedRequests(t *testing.T) {
	forged := syncedFromVirtual(newRequestConfigMap(t, "forged", "s3://other/key", snapshotapi.RequestPhaseCanceling, metav1.NewTime(time.Now().Add(-time.Hour))))
	r, fakeClient := hostModeReconciler(t, forged)

	current := &snapshotapi.Request{
		RequestMetadata: snapshotapi.RequestMetadata{Name: testRequestName, CreationTimestamp: metav1.Now()},
		Spec:            snapshotapi.RequestSpec{URL: testSnapshotURL},
		Status:          snapshotapi.RequestStatus{Phase: snapshotapi.RequestPhaseNotStarted},
	}
	canContinue, err := r.cancelPreviousRequests(context.Background(), current)
	if err != nil {
		t.Fatalf("cancelPreviousRequests returned error: %v", err)
	}
	if !canContinue {
		t.Error("a synced ConfigMap must not block a snapshot request")
	}
	if got := phaseOf(t, context.Background(), fakeClient, "forged"); got != snapshotapi.RequestPhaseCanceling {
		t.Errorf("synced ConfigMap phase = %s, want it untouched", got)
	}
}

func TestCancelPreviousRequests_DoesNotCancelSyncedRequests(t *testing.T) {
	forged := syncedFromVirtual(newRequestConfigMap(t, "forged", testSnapshotURL, snapshotapi.RequestPhaseNotStarted, metav1.NewTime(time.Now().Add(-time.Hour))))
	r, fakeClient := hostModeReconciler(t, forged)

	current := &snapshotapi.Request{
		RequestMetadata: snapshotapi.RequestMetadata{Name: testRequestName, CreationTimestamp: metav1.Now()},
		Spec:            snapshotapi.RequestSpec{URL: testSnapshotURL},
		Status:          snapshotapi.RequestStatus{Phase: snapshotapi.RequestPhaseNotStarted},
	}
	canContinue, err := r.cancelPreviousRequests(context.Background(), current)
	if err != nil {
		t.Fatalf("cancelPreviousRequests returned error: %v", err)
	}
	if !canContinue {
		t.Error("a synced ConfigMap must not hold back a snapshot request")
	}
	if got := phaseOf(t, context.Background(), fakeClient, "forged"); got != snapshotapi.RequestPhaseNotStarted {
		t.Errorf("synced ConfigMap phase = %s, want it untouched", got)
	}
}

func TestGetOngoingSnapshotRequestsResourceNames_SkipsSyncedRequests(t *testing.T) {
	const requestNamespace = "kube-system"
	genuine := newRequestConfigMap(t, testRequestName, testSnapshotURL, snapshotapi.RequestPhaseNotStarted, metav1.Now())
	genuine.Namespace = requestNamespace
	forged := syncedFromVirtual(newRequestConfigMap(t, "forged", testSnapshotURL, snapshotapi.RequestPhaseNotStarted, metav1.Now()))
	forged.Namespace = requestNamespace
	genuineSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name:      testRequestName,
		Namespace: requestNamespace,
		Labels:    map[string]string{snapshotapi.SnapshotRequestLabel: ""},
	}}
	forgedSecret := syncedFromVirtual(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name:      "forged",
		Namespace: requestNamespace,
		Labels:    map[string]string{snapshotapi.SnapshotRequestLabel: ""},
	}})

	base, _ := hostModeBase(t, snapshotReconciler, ControllerFinalizer, snapshotapi.RequestKey, genuine, forged, genuineSecret, forgedSecret)
	base.isHostMode = false
	r := &Reconciler{reconcilerBase: base, vConfig: base.vConfig, logger: base.logger, eventRecorder: base.eventRecorder}

	configMaps, secrets, err := r.getOngoingSnapshotRequestsResourceNames(context.Background())
	if err != nil {
		t.Fatalf("getOngoingSnapshotRequestsResourceNames returned error: %v", err)
	}
	want := []types.NamespacedName{{Namespace: requestNamespace, Name: testRequestName}}
	if !slices.Equal(configMaps, want) {
		t.Errorf("ongoing request ConfigMaps = %v, want only the genuine request %v", configMaps, want)
	}
	if !slices.Equal(secrets, want) {
		t.Errorf("ongoing request Secrets = %v, want only the genuine request %v", secrets, want)
	}
}

func TestIsSyncedFromVirtual_ObjectNameAnnotationOnly(t *testing.T) {
	cm := newRequestConfigMap(t, testRequestName, testSnapshotURL, snapshotapi.RequestPhaseNotStarted, metav1.Now())
	cm.Annotations = map[string]string{translate.NameAnnotation: "tenant-object"}
	if !isSyncedFromVirtual(cm) {
		t.Error("a ConfigMap with only the object-name annotation must count as a synced copy")
	}
}

func TestIsSyncedFromVirtual_MarkerLabelOnly(t *testing.T) {
	cm := newRequestConfigMap(t, testRequestName, testSnapshotURL, snapshotapi.RequestPhaseNotStarted, metav1.Now())
	cm.Labels[translate.MarkerLabel] = testVClusterName
	if !isSyncedFromVirtual(cm) {
		t.Error("a ConfigMap with only the managed-by marker label must count as a synced copy")
	}
}
