package secrets

import (
	"maps"
	"testing"

	"github.com/loft-sh/vcluster/pkg/syncer/synccontext"
	generictesting "github.com/loft-sh/vcluster/pkg/syncer/testing"
	syncer "github.com/loft-sh/vcluster/pkg/syncer/types"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	"gotest.tools/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func newFakeSyncer(t *testing.T, ctx *synccontext.RegisterContext) (*synccontext.SyncContext, syncer.Object) {
	return generictesting.FakeStartSyncer(t, ctx, func(ctx *synccontext.RegisterContext) (syncer.Object, error) {
		return NewSyncer(ctx)
	})
}

func TestSync(t *testing.T) {
	testLabel := "test-label"
	testLabelValue := "label-value"
	baseSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-secret",
			Namespace: "test",
			Labels: map[string]string{
				testLabel: testLabelValue,
			},
		},
	}
	updatedSecret := &corev1.Secret{
		ObjectMeta: baseSecret.ObjectMeta,
		Data: map[string][]byte{
			"test": []byte("test"),
		},
	}
	syncedSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      translate.Default.HostName(nil, baseSecret.Name, baseSecret.Namespace).Name,
			Namespace: "test",
			Annotations: map[string]string{
				translate.NameAnnotation:          baseSecret.Name,
				translate.NamespaceAnnotation:     baseSecret.Namespace,
				translate.UIDAnnotation:           "",
				translate.KindAnnotation:          corev1.SchemeGroupVersion.WithKind("Secret").String(),
				translate.HostNamespaceAnnotation: "test",
				translate.HostNameAnnotation:      translate.Default.HostName(nil, baseSecret.Name, baseSecret.Namespace).Name,
			},
			Labels: map[string]string{
				translate.NamespaceLabel: baseSecret.Namespace,
				testLabel:                testLabelValue,
			},
		},
	}
	updatedSyncedSecret := &corev1.Secret{
		ObjectMeta: syncedSecret.ObjectMeta,
		Data:       updatedSecret.Data,
	}
	// a tenant labels its Secret like a Helm release record of the vcluster release
	helmLabeledSecret := baseSecret.DeepCopy()
	helmLabeledSecret.Labels = map[string]string{
		translate.HelmOwnerLabel: "helm",
		"name":                   "my-vc",
	}
	helmLabeledSecret.Type = "helm.sh/release.v1"
	// the host copy keeps the tenant's other labels, but never the owner label
	syncedHelmLabeledSecret := syncedSecret.DeepCopy()
	syncedHelmLabeledSecret.Labels = map[string]string{
		translate.NamespaceLabel: baseSecret.Namespace,
		"name":                   "my-vc",
	}
	syncedHelmLabeledSecret.Type = helmLabeledSecret.Type
	// a host copy an older version synced with the raw owner label
	legacyHelmLabeledSecret := syncedHelmLabeledSecret.DeepCopy()
	legacyHelmLabeledSecret.Labels[translate.HelmOwnerLabel] = "helm"
	// set explicitly, because the test fixtures leave out the marker label vCluster puts on the host objects it creates
	legacyHelmLabeledSecret.Labels[translate.MarkerLabel] = translate.VClusterName
	// a Helm release record created on the host, without the marker label, and imported into the virtual cluster
	importedHelmRecordLabels := map[string]string{
		translate.HelmOwnerLabel: "helm",
		"name":                   "host-release",
		"status":                 "deployed",
	}
	importedHelmRecordSecret := syncedHelmLabeledSecret.DeepCopy()
	importedHelmRecordSecret.Labels = maps.Clone(importedHelmRecordLabels)
	virtualImportedHelmRecordSecret := helmLabeledSecret.DeepCopy()
	virtualImportedHelmRecordSecret.Labels = maps.Clone(importedHelmRecordLabels)
	markedVirtualImportedHelmRecordSecret := virtualImportedHelmRecordSecret.DeepCopy()
	markedVirtualImportedHelmRecordSecret.Labels[translate.MarkerLabel] = translate.VClusterName
	// the same Secret before the tenant added the Helm labels, and its host copy
	unlabeledHelmSecret := helmLabeledSecret.DeepCopy()
	unlabeledHelmSecret.Labels = nil
	syncedUnlabeledHelmSecret := syncedHelmLabeledSecret.DeepCopy()
	delete(syncedUnlabeledHelmSecret.Labels, "name")
	basePod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test",
			Namespace: baseSecret.Namespace,
		},
		Spec: corev1.PodSpec{
			Volumes: []corev1.Volume{
				{
					Name: "test",
					VolumeSource: corev1.VolumeSource{
						Secret: &corev1.SecretVolumeSource{
							SecretName: baseSecret.Name,
						},
					},
				},
			},
		},
	}

	generictesting.RunTests(t, []*generictesting.SyncTest{
		{
			Name: "Unused secret",
			InitialVirtualState: []runtime.Object{
				baseSecret,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("Secret"): {},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncContext, syncer := newFakeSyncer(t, ctx)
				_, err := syncer.(*secretSyncer).SyncToHost(syncContext, synccontext.NewSyncToHostEvent(baseSecret))
				assert.NilError(t, err)
			},
		},
		{
			Name: "Used secret",
			InitialVirtualState: []runtime.Object{
				baseSecret,
				basePod,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("Secret"): {
					syncedSecret,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncContext, syncer := newFakeSyncer(t, ctx)
				_, err := syncer.(*secretSyncer).SyncToHost(syncContext, synccontext.NewSyncToHostEvent(baseSecret))
				assert.NilError(t, err)
			},
		},
		{
			Name: "Update used secret",
			InitialVirtualState: []runtime.Object{
				updatedSecret,
				basePod,
			},
			InitialPhysicalState: []runtime.Object{
				syncedSecret,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("Secret"): {
					updatedSyncedSecret,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncContext, syncer := newFakeSyncer(t, ctx)
				syncedSecret := syncedSecret.DeepCopy()
				updatedSecret := updatedSecret.DeepCopy()
				baseSecret := baseSecret.DeepCopy()
				_, err := syncer.(*secretSyncer).Sync(syncContext, synccontext.NewSyncEventWithOld(syncedSecret, syncedSecret, baseSecret, updatedSecret))
				assert.NilError(t, err)
			},
		},
		{
			Name: "Helm owner label is not copied to a new host secret",
			InitialVirtualState: []runtime.Object{
				helmLabeledSecret,
				basePod,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("Secret"): {
					syncedHelmLabeledSecret,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncContext, syncer := newFakeSyncer(t, ctx)
				_, err := syncer.(*secretSyncer).SyncToHost(syncContext, synccontext.NewSyncToHostEvent(helmLabeledSecret.DeepCopy()))
				assert.NilError(t, err)
				assertNoHelmReleaseRecords(t, syncContext, "test", "my-vc")
			},
		},
		{
			Name: "Helm owner label added later is not copied to the host secret",
			InitialVirtualState: []runtime.Object{
				helmLabeledSecret,
				basePod,
			},
			InitialPhysicalState: []runtime.Object{
				syncedUnlabeledHelmSecret,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("Secret"): {
					syncedHelmLabeledSecret,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncContext, syncer := newFakeSyncer(t, ctx)
				_, err := syncer.(*secretSyncer).Sync(syncContext, synccontext.NewSyncEventWithOld(syncedUnlabeledHelmSecret.DeepCopy(), syncedUnlabeledHelmSecret.DeepCopy(), unlabeledHelmSecret.DeepCopy(), helmLabeledSecret.DeepCopy()))
				assert.NilError(t, err)
				assertNoHelmReleaseRecords(t, syncContext, "test", "my-vc")
			},
		},
		{
			Name: "Helm owner label is dropped from a host secret synced by an older version",
			InitialVirtualState: []runtime.Object{
				helmLabeledSecret,
				basePod,
			},
			InitialPhysicalState: []runtime.Object{
				legacyHelmLabeledSecret,
			},
			ExpectedVirtualState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("Secret"): {
					helmLabeledSecret,
				},
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("Secret"): {
					syncedHelmLabeledSecret,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncContext, syncer := newFakeSyncer(t, ctx)
				// nothing changed since the last sync, as after a restart once the caches are filled
				_, err := syncer.(*secretSyncer).Sync(syncContext, synccontext.NewSyncEventWithOld(legacyHelmLabeledSecret.DeepCopy(), legacyHelmLabeledSecret.DeepCopy(), helmLabeledSecret.DeepCopy(), helmLabeledSecret.DeepCopy()))
				assert.NilError(t, err)
				assertNoHelmReleaseRecords(t, syncContext, "test", "my-vc")
			},
		},
		{
			Name: "Helm owner label is kept on an imported host secret when the tenant adds the marker label",
			InitialVirtualState: []runtime.Object{
				markedVirtualImportedHelmRecordSecret,
				basePod,
			},
			InitialPhysicalState: []runtime.Object{
				importedHelmRecordSecret,
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncContext, syncer := newFakeSyncer(t, ctx)
				// the tenant labels the imported record with the marker label, so it looks like vCluster created it
				_, err := syncer.(*secretSyncer).Sync(syncContext, synccontext.NewSyncEventWithOld(importedHelmRecordSecret.DeepCopy(), importedHelmRecordSecret.DeepCopy(), virtualImportedHelmRecordSecret.DeepCopy(), markedVirtualImportedHelmRecordSecret.DeepCopy()))
				assert.NilError(t, err)

				pSecret := &corev1.Secret{}
				err = syncContext.HostClient.Get(syncContext, client.ObjectKeyFromObject(importedHelmRecordSecret), pSecret)
				assert.NilError(t, err)
				// the marker label is translated on the way to the host, so the record keeps its owner label
				assert.Equal(t, pSecret.Labels[translate.HelmOwnerLabel], "helm", "imported Helm release record lost its owner label: %v", pSecret.Labels)
				_, found := pSecret.Labels[translate.MarkerLabel]
				assert.Assert(t, !found, "the tenant set the marker label on the host record: %v", pSecret.Labels)
				assert.Equal(t, pSecret.Labels[translate.HostLabel(translate.MarkerLabel)], translate.VClusterName)
			},
		},
		{
			Name: "Helm owner label is kept on an imported host secret",
			InitialVirtualState: []runtime.Object{
				virtualImportedHelmRecordSecret,
				basePod,
			},
			InitialPhysicalState: []runtime.Object{
				importedHelmRecordSecret,
			},
			ExpectedVirtualState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("Secret"): {
					virtualImportedHelmRecordSecret,
				},
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("Secret"): {
					importedHelmRecordSecret,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncContext, syncer := newFakeSyncer(t, ctx)
				// every virtual label is treated as added, as on the first sync after the import
				_, err := syncer.(*secretSyncer).Sync(syncContext, synccontext.NewSyncEventWithOld(importedHelmRecordSecret.DeepCopy(), importedHelmRecordSecret.DeepCopy(), unlabeledHelmSecret.DeepCopy(), virtualImportedHelmRecordSecret.DeepCopy()))
				assert.NilError(t, err)

				// Helm on the host still finds the release record
				list := &corev1.SecretList{}
				err = syncContext.HostClient.List(syncContext, list, client.InNamespace("test"), client.MatchingLabels{translate.HelmOwnerLabel: "helm", "name": "host-release"})
				assert.NilError(t, err)
				assert.Equal(t, len(list.Items), 1, "imported Helm release record lost its owner label")
			},
		},
		{
			Name: "Remove unused secret",
			InitialVirtualState: []runtime.Object{
				updatedSecret,
			},
			InitialPhysicalState: []runtime.Object{
				syncedSecret,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				corev1.SchemeGroupVersion.WithKind("Secret"): {},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncContext, syncer := newFakeSyncer(t, ctx)
				_, err := syncer.(*secretSyncer).Sync(syncContext, synccontext.NewSyncEvent(syncedSecret.DeepCopy(), updatedSecret.DeepCopy()))
				assert.NilError(t, err)
			},
		},
	})
}

// assertNoHelmReleaseRecords asserts that Helm on the host finds no Secret it would read as a revision of the release
func assertNoHelmReleaseRecords(t *testing.T, ctx *synccontext.SyncContext, namespace, release string) {
	t.Helper()

	list := &corev1.SecretList{}
	err := ctx.HostClient.List(ctx, list, client.InNamespace(namespace), client.MatchingLabels{translate.HelmOwnerLabel: "helm", "name": release})
	assert.NilError(t, err)
	assert.Equal(t, len(list.Items), 0, "host secrets selected as Helm release records: %v", list.Items)
}
