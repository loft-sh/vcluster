package configmaps

import (
	"maps"
	"testing"

	"github.com/loft-sh/vcluster/pkg/constants"
	"github.com/loft-sh/vcluster/pkg/syncer/synccontext"
	syncertesting "github.com/loft-sh/vcluster/pkg/syncer/testing"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	"gotest.tools/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestSync(t *testing.T) {
	baseConfigMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-configmap",
			Namespace: "test",
		},
	}
	updatedConfigMap := &corev1.ConfigMap{
		ObjectMeta: baseConfigMap.ObjectMeta,
		Data: map[string]string{
			"test": "test",
		},
	}
	syncedConfigMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      translate.Default.HostName(nil, baseConfigMap.Name, baseConfigMap.Namespace).Name,
			Namespace: "test",
			Annotations: map[string]string{
				translate.NameAnnotation:          baseConfigMap.Name,
				translate.NamespaceAnnotation:     baseConfigMap.Namespace,
				translate.UIDAnnotation:           "",
				translate.KindAnnotation:          corev1.SchemeGroupVersion.WithKind("ConfigMap").String(),
				translate.HostNamespaceAnnotation: "test",
				translate.HostNameAnnotation:      translate.Default.HostName(nil, baseConfigMap.Name, baseConfigMap.Namespace).Name,
			},
			Labels: map[string]string{
				translate.NamespaceLabel: baseConfigMap.Namespace,
			},
		},
	}
	updatedSyncedConfigMap := &corev1.ConfigMap{
		ObjectMeta: syncedConfigMap.ObjectMeta,
		Data:       updatedConfigMap.Data,
	}
	// a tenant labels its ConfigMap as a snapshot and restore request
	requestLabeledConfigMap := baseConfigMap.DeepCopy()
	requestLabeledConfigMap.Labels = map[string]string{
		constants.SnapshotRequestLabel: "",
		constants.RestoreRequestLabel:  "",
		"app":                          "test",
	}
	// the host copy keeps the tenant's other labels, but not the request labels
	syncedRequestLabeledConfigMap := syncedConfigMap.DeepCopy()
	syncedRequestLabeledConfigMap.Labels["app"] = "test"
	// own copy, because Sync in the cases above writes to syncedConfigMap
	syncedUnlabeledConfigMap := syncedConfigMap.DeepCopy()
	// a tenant labels its ConfigMap like a Helm release record of the vcluster release
	helmLabeledConfigMap := baseConfigMap.DeepCopy()
	helmLabeledConfigMap.Labels = map[string]string{
		translate.HelmOwnerLabel: "helm",
		"name":                   "my-vc",
	}
	// the host copy keeps the tenant's other labels, but never the owner label
	syncedHelmLabeledConfigMap := syncedConfigMap.DeepCopy()
	syncedHelmLabeledConfigMap.Labels["name"] = "my-vc"
	// a host copy an older version synced with the raw owner label
	legacyHelmLabeledConfigMap := syncedHelmLabeledConfigMap.DeepCopy()
	legacyHelmLabeledConfigMap.Labels[translate.HelmOwnerLabel] = "helm"
	// set explicitly, because the test fixtures leave out the marker label vCluster puts on the host objects it creates
	legacyHelmLabeledConfigMap.Labels[translate.MarkerLabel] = translate.VClusterName
	// a Helm release record created on the host, without the marker label, and imported into the virtual cluster
	importedHelmRecordLabels := map[string]string{
		translate.HelmOwnerLabel: "helm",
		"name":                   "host-release",
		"status":                 "deployed",
	}
	importedHelmRecordConfigMap := syncedConfigMap.DeepCopy()
	importedHelmRecordConfigMap.Labels = maps.Clone(importedHelmRecordLabels)
	virtualImportedHelmRecordConfigMap := baseConfigMap.DeepCopy()
	virtualImportedHelmRecordConfigMap.Labels = maps.Clone(importedHelmRecordLabels)
	markedVirtualImportedHelmRecordConfigMap := virtualImportedHelmRecordConfigMap.DeepCopy()
	markedVirtualImportedHelmRecordConfigMap.Labels[translate.MarkerLabel] = translate.VClusterName
	// own copy of the host config map before the tenant added the Helm labels
	syncedUnlabeledHelmConfigMap := syncedConfigMap.DeepCopy()
	basePod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test",
			Namespace: baseConfigMap.Namespace,
		},
		Spec: corev1.PodSpec{
			Volumes: []corev1.Volume{
				{
					Name: "test",
					VolumeSource: corev1.VolumeSource{
						ConfigMap: &corev1.ConfigMapVolumeSource{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: baseConfigMap.Name,
							},
						},
					},
				},
			},
		},
	}

	syncertesting.RunTests(t, []*syncertesting.SyncTest{
		{
			Name: "Unused config map",
			InitialVirtualState: []runtime.Object{
				baseConfigMap,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("ConfigMap"): {},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				_, err := syncer.(*configMapSyncer).SyncToHost(syncCtx, synccontext.NewSyncToHostEvent(baseConfigMap))
				assert.NilError(t, err)
			},
		},
		{
			Name: "Used config map",
			InitialVirtualState: []runtime.Object{
				baseConfigMap,
				basePod,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("ConfigMap"): {
					syncedConfigMap,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				_, err := syncer.(*configMapSyncer).SyncToHost(syncCtx, synccontext.NewSyncToHostEvent(baseConfigMap))
				assert.NilError(t, err)
			},
		},
		{
			Name: "Update used config map",
			InitialVirtualState: []runtime.Object{
				updatedConfigMap,
				basePod,
			},
			InitialPhysicalState: []runtime.Object{
				syncedConfigMap,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("ConfigMap"): {
					updatedSyncedConfigMap,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				_, err := syncer.(*configMapSyncer).Sync(syncCtx, synccontext.NewSyncEventWithOld(syncedConfigMap, syncedConfigMap, baseConfigMap, updatedConfigMap))
				assert.NilError(t, err)
			},
		},
		{
			Name: "Request labels are not copied to a new host config map",
			InitialVirtualState: []runtime.Object{
				requestLabeledConfigMap,
				basePod,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("ConfigMap"): {
					syncedRequestLabeledConfigMap,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				_, err := syncer.(*configMapSyncer).SyncToHost(syncCtx, synccontext.NewSyncToHostEvent(requestLabeledConfigMap))
				assert.NilError(t, err)
			},
		},
		{
			Name: "Request labels added later are not copied to the host config map",
			InitialVirtualState: []runtime.Object{
				requestLabeledConfigMap,
				basePod,
			},
			InitialPhysicalState: []runtime.Object{
				syncedUnlabeledConfigMap,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("ConfigMap"): {
					syncedRequestLabeledConfigMap,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				_, err := syncer.(*configMapSyncer).Sync(syncCtx, synccontext.NewSyncEventWithOld(syncedUnlabeledConfigMap.DeepCopy(), syncedUnlabeledConfigMap.DeepCopy(), baseConfigMap.DeepCopy(), requestLabeledConfigMap.DeepCopy()))
				assert.NilError(t, err)
			},
		},
		{
			Name: "Helm owner label is not copied to a new host config map",
			InitialVirtualState: []runtime.Object{
				helmLabeledConfigMap,
				basePod,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("ConfigMap"): {
					syncedHelmLabeledConfigMap,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				_, err := syncer.(*configMapSyncer).SyncToHost(syncCtx, synccontext.NewSyncToHostEvent(helmLabeledConfigMap.DeepCopy()))
				assert.NilError(t, err)
				assertNoHelmReleaseRecords(t, syncCtx, "test", "my-vc")
			},
		},
		{
			Name: "Helm owner label added later is not copied to the host config map",
			InitialVirtualState: []runtime.Object{
				helmLabeledConfigMap,
				basePod,
			},
			InitialPhysicalState: []runtime.Object{
				syncedUnlabeledHelmConfigMap,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("ConfigMap"): {
					syncedHelmLabeledConfigMap,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				_, err := syncer.(*configMapSyncer).Sync(syncCtx, synccontext.NewSyncEventWithOld(syncedUnlabeledHelmConfigMap.DeepCopy(), syncedUnlabeledHelmConfigMap.DeepCopy(), baseConfigMap.DeepCopy(), helmLabeledConfigMap.DeepCopy()))
				assert.NilError(t, err)
				assertNoHelmReleaseRecords(t, syncCtx, "test", "my-vc")
			},
		},
		{
			Name: "Helm owner label is dropped from a host config map synced by an older version",
			InitialVirtualState: []runtime.Object{
				helmLabeledConfigMap,
				basePod,
			},
			InitialPhysicalState: []runtime.Object{
				legacyHelmLabeledConfigMap,
			},
			ExpectedVirtualState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("ConfigMap"): {
					helmLabeledConfigMap,
				},
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("ConfigMap"): {
					syncedHelmLabeledConfigMap,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				// nothing changed since the last sync, as after a restart once the caches are filled
				_, err := syncer.(*configMapSyncer).Sync(syncCtx, synccontext.NewSyncEventWithOld(legacyHelmLabeledConfigMap.DeepCopy(), legacyHelmLabeledConfigMap.DeepCopy(), helmLabeledConfigMap.DeepCopy(), helmLabeledConfigMap.DeepCopy()))
				assert.NilError(t, err)
				assertNoHelmReleaseRecords(t, syncCtx, "test", "my-vc")
			},
		},
		{
			Name: "Helm owner label is kept on an imported host config map",
			InitialVirtualState: []runtime.Object{
				virtualImportedHelmRecordConfigMap,
				basePod,
			},
			InitialPhysicalState: []runtime.Object{
				importedHelmRecordConfigMap,
			},
			ExpectedVirtualState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("ConfigMap"): {
					virtualImportedHelmRecordConfigMap,
				},
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("ConfigMap"): {
					importedHelmRecordConfigMap,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				// every virtual label is treated as added, as on the first sync after the import
				_, err := syncer.(*configMapSyncer).Sync(syncCtx, synccontext.NewSyncEventWithOld(importedHelmRecordConfigMap.DeepCopy(), importedHelmRecordConfigMap.DeepCopy(), baseConfigMap.DeepCopy(), virtualImportedHelmRecordConfigMap.DeepCopy()))
				assert.NilError(t, err)

				// Helm on the host still finds the release record
				list := &corev1.ConfigMapList{}
				err = syncCtx.HostClient.List(syncCtx, list, client.InNamespace("test"), client.MatchingLabels{translate.HelmOwnerLabel: "helm", "name": "host-release"})
				assert.NilError(t, err)
				assert.Equal(t, len(list.Items), 1, "imported Helm release record lost its owner label")
			},
		},
		{
			Name: "Helm owner label is kept on an imported host config map when the tenant adds the marker label",
			InitialVirtualState: []runtime.Object{
				markedVirtualImportedHelmRecordConfigMap,
				basePod,
			},
			InitialPhysicalState: []runtime.Object{
				importedHelmRecordConfigMap,
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				// the tenant labels the imported record with the marker label, so it looks like vCluster created it
				_, err := syncer.(*configMapSyncer).Sync(syncCtx, synccontext.NewSyncEventWithOld(importedHelmRecordConfigMap.DeepCopy(), importedHelmRecordConfigMap.DeepCopy(), virtualImportedHelmRecordConfigMap.DeepCopy(), markedVirtualImportedHelmRecordConfigMap.DeepCopy()))
				assert.NilError(t, err)

				pConfigMap := &corev1.ConfigMap{}
				err = syncCtx.HostClient.Get(syncCtx, client.ObjectKeyFromObject(importedHelmRecordConfigMap), pConfigMap)
				assert.NilError(t, err)
				// the marker label is translated on the way to the host, so the record keeps its owner label
				assert.Equal(t, pConfigMap.Labels[translate.HelmOwnerLabel], "helm", "imported Helm release record lost its owner label: %v", pConfigMap.Labels)
				_, found := pConfigMap.Labels[translate.MarkerLabel]
				assert.Assert(t, !found, "the tenant set the marker label on the host record: %v", pConfigMap.Labels)
				assert.Equal(t, pConfigMap.Labels[translate.HostLabel(translate.MarkerLabel)], translate.VClusterName)
			},
		},
		{
			Name: "Remove unused config map",
			InitialVirtualState: []runtime.Object{
				updatedConfigMap,
			},
			InitialPhysicalState: []runtime.Object{
				syncedConfigMap,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("ConfigMap"): {},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				_, err := syncer.(*configMapSyncer).Sync(syncCtx, synccontext.NewSyncEventWithOld(syncedConfigMap, syncedConfigMap, updatedConfigMap, updatedConfigMap))
				assert.NilError(t, err)
			},
		},
	})
}

// assertNoHelmReleaseRecords asserts that Helm on the host finds no ConfigMap it would read as a revision of the release
func assertNoHelmReleaseRecords(t *testing.T, ctx *synccontext.SyncContext, namespace, release string) {
	t.Helper()

	list := &corev1.ConfigMapList{}
	err := ctx.HostClient.List(ctx, list, client.InNamespace(namespace), client.MatchingLabels{translate.HelmOwnerLabel: "helm", "name": release})
	assert.NilError(t, err)
	assert.Equal(t, len(list.Items), 0, "host config maps selected as Helm release records: %v", list.Items)
}
