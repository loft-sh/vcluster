package endpointslices

import (
	"context"
	"errors"
	"sort"
	"testing"

	"github.com/loft-sh/vcluster/pkg/scheme"
	"github.com/loft-sh/vcluster/pkg/specialservices"
	"github.com/loft-sh/vcluster/pkg/syncer"
	"github.com/loft-sh/vcluster/pkg/syncer/synccontext"
	syncertesting "github.com/loft-sh/vcluster/pkg/syncer/testing"
	testingutil "github.com/loft-sh/vcluster/pkg/util/testing"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	"gotest.tools/assert"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var errServiceGet = errors.New("host api unavailable")

// failServiceGetClient fails every Get of a Service, like a host API server that is briefly unavailable.
type failServiceGetClient struct {
	client.Client
}

func (c failServiceGetClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*corev1.Service); ok {
		return errServiceGet
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func newFakeSyncer(t *testing.T, ctx *synccontext.RegisterContext) (*synccontext.SyncContext, *endpointSliceSyncer) {
	specialservices.Default = specialservices.NewDefaultServiceSyncer()

	syncCtx, fakeSyncer := syncertesting.FakeStartSyncer(t, ctx, New)
	return syncCtx, fakeSyncer.(*endpointSliceSyncer)
}

func TestExistingEndpointSlices(t *testing.T) {
	vEndpointSlice := &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "test-endpoint-slices",
			Namespace:       "test",
			ResourceVersion: "999",
			Labels: map[string]string{
				translate.K8sServiceNameLabel: "test-endpoint-slices",
			},
		},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints: []discoveryv1.Endpoint{
			{
				Addresses: []string{"1.1.1.1"},
			},
		},
	}
	vService := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-endpoint-slices",
			Namespace: "test",
		},
	}
	pEndpointSlice := &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name:      translate.Default.HostName(nil, vEndpointSlice.Name, vEndpointSlice.Namespace).Name,
			Namespace: "test",
		},
	}
	pService := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      translate.Default.HostName(nil, vService.Name, vEndpointSlice.Namespace).Name,
			Namespace: "test",
			Annotations: map[string]string{
				translate.NameAnnotation:          vService.Name,
				translate.NamespaceAnnotation:     vEndpointSlice.Namespace,
				translate.UIDAnnotation:           "",
				translate.KindAnnotation:          corev1.SchemeGroupVersion.WithKind("Service").String(),
				translate.HostNamespaceAnnotation: "test",
				translate.HostNameAnnotation:      translate.Default.HostName(nil, vService.Name, vEndpointSlice.Namespace).Name,
			},
			Labels: map[string]string{
				// set explicitly, because the test fixtures leave out the marker label vCluster puts on the host
				// objects it creates
				translate.MarkerLabel:    translate.VClusterName,
				translate.NamespaceLabel: vEndpointSlice.Namespace,
			},
		},
	}
	// the same host service, but created on the host and imported, so it has no marker label
	importedPService := pService.DeepCopy()
	delete(importedPService.Labels, translate.MarkerLabel)
	// the same host service, but created by another vCluster, so its marker label names that vCluster
	otherVClusterPService := pService.DeepCopy()
	otherVClusterPService.Labels[translate.MarkerLabel] = "other-vcluster"
	// a host service vCluster created, but for another virtual service that maps to the same host name
	foreignPService := pService.DeepCopy()
	foreignPService.Annotations[translate.NameAnnotation] = "other-service"
	expectedEndpointSlice := &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name:      translate.Default.HostName(nil, vEndpointSlice.Name, vEndpointSlice.Namespace).Name,
			Namespace: "test",
			Annotations: map[string]string{
				translate.NameAnnotation:          vEndpointSlice.Name,
				translate.NamespaceAnnotation:     vEndpointSlice.Namespace,
				translate.KindAnnotation:          discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice").String(),
				translate.HostNamespaceAnnotation: "test",
				translate.UIDAnnotation:           "",
				translate.HostNameAnnotation:      translate.Default.HostName(nil, vEndpointSlice.Name, vEndpointSlice.Namespace).Name,
			},
			Labels: map[string]string{
				translate.K8sServiceNameLabel: translate.Default.HostName(nil, vEndpointSlice.Name, vEndpointSlice.Namespace).Name,
				translate.NamespaceLabel:      vEndpointSlice.Namespace,
			},
		},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints: []discoveryv1.Endpoint{
			{
				Addresses: []string{"1.1.1.1"},
			},
		},
	}
	// kube-proxy attaches the host EndpointSlice to no host service
	unattachedEndpointSlice := expectedEndpointSlice.DeepCopy()
	delete(unattachedEndpointSlice.Labels, translate.K8sServiceNameLabel)
	reconcile := func(ctx *synccontext.RegisterContext, fakeSyncer *endpointSliceSyncer) {
		syncController, err := syncer.NewSyncController(ctx, fakeSyncer)
		assert.NilError(t, err)

		_, err = syncController.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{
			Namespace: vEndpointSlice.Namespace,
			Name:      vEndpointSlice.Name,
		}})
		assert.NilError(t, err)
	}

	syncertesting.RunTests(t, []*syncertesting.SyncTest{
		{
			Name: "Tenant EndpointSlice is not attached to a host service vCluster did not create",
			InitialVirtualState: []runtime.Object{
				vEndpointSlice,
				vService,
			},
			InitialPhysicalState: []runtime.Object{
				importedPService,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					unattachedEndpointSlice,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				_, fakeSyncer := newFakeSyncer(t, ctx)
				reconcile(ctx, fakeSyncer)
			},
		},
		{
			Name: "Tenant EndpointSlice is not attached to a host service of another vCluster",
			InitialVirtualState: []runtime.Object{
				vEndpointSlice,
				vService,
			},
			InitialPhysicalState: []runtime.Object{
				otherVClusterPService,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					unattachedEndpointSlice,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				_, fakeSyncer := newFakeSyncer(t, ctx)
				reconcile(ctx, fakeSyncer)
			},
		},
		{
			Name: "Tenant EndpointSlice is not attached to a host service vCluster created for another virtual service",
			InitialVirtualState: []runtime.Object{
				vEndpointSlice,
				vService,
			},
			InitialPhysicalState: []runtime.Object{
				foreignPService,
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				// ReconcileStart already skips the slice in this case, so the label translation is called directly
				syncCtx, fakeSyncer := newFakeSyncer(t, ctx)
				hostLabels, err := fakeSyncer.translateServiceNameLabel(syncCtx, vEndpointSlice, foreignPService.Namespace, map[string]string{translate.K8sServiceNameLabel: "raw"}, "raw")
				assert.NilError(t, err)
				_, found := hostLabels[translate.K8sServiceNameLabel]
				assert.Assert(t, !found, "service-name label set for a host service of another virtual service: %v", hostLabels)
			},
		},
		{
			Name: "Tenant EndpointSlice is not attached to a service in another host namespace",
			InitialVirtualState: []runtime.Object{
				vEndpointSlice,
				vService,
			},
			InitialPhysicalState: []runtime.Object{
				pService,
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, fakeSyncer := newFakeSyncer(t, ctx)
				// the host service is vCluster's own copy, but the label only names a service in the namespace of
				// the host EndpointSlice, so a slice in "other" must not be attached to a service named like it there
				hostLabels := map[string]string{translate.K8sServiceNameLabel: "raw"}
				hostLabels, err := fakeSyncer.translateServiceNameLabel(syncCtx, vEndpointSlice, "other", hostLabels, "raw")
				assert.NilError(t, err)
				_, found := hostLabels[translate.K8sServiceNameLabel]
				assert.Assert(t, !found, "service-name label set for a host service in another namespace: %v", hostLabels)

				// in the namespace of the host service the label is set
				hostLabels, err = fakeSyncer.translateServiceNameLabel(syncCtx, vEndpointSlice, pService.Namespace, nil, "")
				assert.NilError(t, err)
				assert.Equal(t, hostLabels[translate.K8sServiceNameLabel], pService.Name)
			},
		},
		{
			Name: "Override endpointSlices even if they are not managed",
			InitialVirtualState: []runtime.Object{
				vEndpointSlice,
				vService,
			},
			InitialPhysicalState: []runtime.Object{
				pEndpointSlice,
				pService,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					expectedEndpointSlice,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				_, fakeSyncer := newFakeSyncer(t, ctx)
				syncController, err := syncer.NewSyncController(ctx, fakeSyncer)
				assert.NilError(t, err)

				_, err = syncController.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{
					Namespace: vEndpointSlice.Namespace,
					Name:      vEndpointSlice.Name,
				}})
				assert.NilError(t, err)
			},
		},
	})
}

func TestSync(t *testing.T) {
	baseEndpointSlice := &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-eps",
			Namespace: "test",
			Labels: map[string]string{
				translate.K8sServiceNameLabel: "test-svc",
			},
		},
	}
	updatedEndpointSlice := &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "test-eps",
			Namespace:       "test",
			ResourceVersion: "1",
			Labels: map[string]string{
				translate.K8sServiceNameLabel: "test-svc",
			},
		},
		Endpoints: []discoveryv1.Endpoint{
			{
				Addresses: []string{"127.0.0.1,"},
			},
		},
	}
	syncedEndpointSlice := &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			ResourceVersion: "999",
			Name:            translate.Default.HostName(nil, baseEndpointSlice.Name, baseEndpointSlice.Namespace).Name,
			Namespace:       "test",
			Annotations: map[string]string{
				translate.NameAnnotation:          baseEndpointSlice.Name,
				translate.NamespaceAnnotation:     baseEndpointSlice.Namespace,
				translate.UIDAnnotation:           "",
				translate.KindAnnotation:          discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice").String(),
				translate.HostNamespaceAnnotation: "test",
				translate.HostNameAnnotation:      translate.Default.HostName(nil, baseEndpointSlice.Name, baseEndpointSlice.Namespace).Name,
			},
			Labels: map[string]string{
				translate.NamespaceLabel:      baseEndpointSlice.Namespace,
				translate.K8sServiceNameLabel: translate.Default.HostName(nil, "test-svc", baseEndpointSlice.Namespace).Name,
			},
		},
	}
	syncedUpdatedEndpointSlice := &discoveryv1.EndpointSlice{
		ObjectMeta: syncedEndpointSlice.ObjectMeta,
		Endpoints:  updatedEndpointSlice.Endpoints,
	}

	// the tenant relabels its EndpointSlice to point at "other", which must stay scoped to the tenant's
	// own "other" service on the host and never become the raw host service "other"
	retargetedEndpointSlice := baseEndpointSlice.DeepCopy()
	retargetedEndpointSlice.ResourceVersion = "1"
	retargetedEndpointSlice.Labels[translate.K8sServiceNameLabel] = "other"
	syncedRetargetedEndpointSlice := syncedEndpointSlice.DeepCopy()
	syncedRetargetedEndpointSlice.Labels[translate.K8sServiceNameLabel] = translate.Default.HostName(nil, "other", baseEndpointSlice.Namespace).Name

	// earlier cases mutate syncedEndpointSlice through the sync event, so the later cases work on a snapshot
	syncedSnapshot := syncedEndpointSlice.DeepCopy()
	tamperedHostEndpointSlice := syncedEndpointSlice.DeepCopy()
	tamperedHostEndpointSlice.Labels[translate.K8sServiceNameLabel] = "other"

	// a tenant EndpointSlice in default that points at the kubernetes service, which the services mapper maps to
	// the vCluster's own host service, so its host copy must not carry the service-name label at all
	kubernetesSvc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "kubernetes", Namespace: "default"},
	}
	hijackEndpointSlice := baseEndpointSlice.DeepCopy()
	hijackEndpointSlice.Name = "hijack"
	hijackEndpointSlice.Namespace = "default"
	hijackEndpointSlice.Labels[translate.K8sServiceNameLabel] = "kubernetes"
	hijackHostName := translate.Default.HostName(nil, hijackEndpointSlice.Name, hijackEndpointSlice.Namespace).Name
	syncedHijackEndpointSlice := syncedSnapshot.DeepCopy()
	syncedHijackEndpointSlice.Name = hijackHostName
	syncedHijackEndpointSlice.Annotations[translate.NameAnnotation] = hijackEndpointSlice.Name
	syncedHijackEndpointSlice.Annotations[translate.NamespaceAnnotation] = hijackEndpointSlice.Namespace
	syncedHijackEndpointSlice.Annotations[translate.HostNameAnnotation] = hijackHostName
	syncedHijackEndpointSlice.Labels = map[string]string{translate.NamespaceLabel: hijackEndpointSlice.Namespace}
	// the same EndpointSlice before the tenant relabelled it to the kubernetes service, and its host copy
	beforeHijackEndpointSlice := hijackEndpointSlice.DeepCopy()
	beforeHijackEndpointSlice.Labels[translate.K8sServiceNameLabel] = "test-svc"
	syncedBeforeHijackEndpointSlice := syncedHijackEndpointSlice.DeepCopy()
	syncedBeforeHijackEndpointSlice.Labels[translate.K8sServiceNameLabel] = translate.Default.HostName(nil, "test-svc", hijackEndpointSlice.Namespace).Name

	// tenant EndpointSlices whose sync is skipped, while an older version left their host copy attached to the raw
	// host service "other"
	unlabeledEndpointSlice := baseEndpointSlice.DeepCopy()
	delete(unlabeledEndpointSlice.Labels, translate.K8sServiceNameLabel)
	missingSvcEndpointSlice := baseEndpointSlice.DeepCopy()
	missingSvcEndpointSlice.Labels[translate.K8sServiceNameLabel] = "missing"
	legacyHostEndpointSlice := syncedSnapshot.DeepCopy()
	legacyHostEndpointSlice.Labels[translate.K8sServiceNameLabel] = "other"
	// a host EndpointSlice vCluster did not create
	unmanagedHostEndpointSlice := legacyHostEndpointSlice.DeepCopy()
	unmanagedHostEndpointSlice.Annotations = nil
	// a host EndpointSlice vCluster created for another virtual EndpointSlice that maps to the same host name
	otherVirtualHostEndpointSlice := legacyHostEndpointSlice.DeepCopy()
	otherVirtualHostEndpointSlice.Annotations[translate.NameAnnotation] = "other-eps"
	// the host services vCluster created for the tenant's services test-svc and other, which the label may name
	managedHostService := func(vName string) *corev1.Service {
		hostName := translate.Default.HostName(nil, vName, baseEndpointSlice.Namespace).Name
		return &corev1.Service{ObjectMeta: metav1.ObjectMeta{
			Name:      hostName,
			Namespace: "test",
			Labels:    map[string]string{translate.MarkerLabel: translate.VClusterName},
			Annotations: map[string]string{
				translate.NameAnnotation:      vName,
				translate.NamespaceAnnotation: baseEndpointSlice.Namespace,
			},
		}}
	}
	testSvcHostService := managedHostService("test-svc")
	otherHostService := managedHostService("other")
	// the host copy before vCluster created the host service, which kube-proxy attaches to no host service
	unattachedSyncedEndpointSlice := syncedSnapshot.DeepCopy()
	delete(unattachedSyncedEndpointSlice.Labels, translate.K8sServiceNameLabel)

	reconcileStart := func(ctx *synccontext.RegisterContext) {
		syncCtx, syncer := newFakeSyncer(t, ctx)
		skip, _ := syncer.ReconcileStart(syncCtx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: baseEndpointSlice.Namespace, Name: baseEndpointSlice.Name}})
		assert.Equal(t, skip, true)
	}

	request := ctrl.Request{
		NamespacedName: types.NamespacedName{
			Namespace: "default",
			Name:      "kubernetes",
		},
	}

	syncertesting.RunTests(t, []*syncertesting.SyncTest{
		{
			Name: "Forward create",
			InitialVirtualState: []runtime.Object{
				baseEndpointSlice,
			},
			InitialPhysicalState: []runtime.Object{
				testSvcHostService,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					syncedEndpointSlice,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				_, err := syncer.(*endpointSliceSyncer).SyncToHost(syncCtx, synccontext.NewSyncToHostEvent(baseEndpointSlice))
				assert.NilError(t, err)
			},
		},
		{
			Name: "Tenant EndpointSlice is not attached before vCluster created the host service",
			InitialVirtualState: []runtime.Object{
				baseEndpointSlice,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					unattachedSyncedEndpointSlice,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				// anyone may create a host service under that name first, so the label waits for vCluster's own copy
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				_, err := syncer.(*endpointSliceSyncer).SyncToHost(syncCtx, synccontext.NewSyncToHostEvent(baseEndpointSlice.DeepCopy()))
				assert.NilError(t, err)
			},
		},
		{
			Name: "Tenant EndpointSlice is attached once vCluster created the host service",
			InitialVirtualState: []runtime.Object{
				baseEndpointSlice,
			},
			InitialPhysicalState: []runtime.Object{
				unattachedSyncedEndpointSlice,
				testSvcHostService,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					syncedSnapshot,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				// the host service watch reconciles the slice when vCluster creates the host service
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				_, err := syncer.(*endpointSliceSyncer).Sync(syncCtx, synccontext.NewSyncEventWithOld(
					unattachedSyncedEndpointSlice.DeepCopy(),
					unattachedSyncedEndpointSlice.DeepCopy(),
					baseEndpointSlice.DeepCopy(),
					baseEndpointSlice.DeepCopy(),
				))
				assert.NilError(t, err)
			},
		},
		{
			Name: "Host service vCluster created reconciles the tenant EndpointSlices labelled with its virtual service",
			InitialVirtualState: []runtime.Object{
				baseEndpointSlice,
			},
			InitialPhysicalState: []runtime.Object{
				testSvcHostService,
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, _ := syncertesting.FakeStartSyncer(t, ctx, New)
				requests := endpointSlicesForHostService(syncCtx, syncCtx, syncCtx.VirtualClient, testSvcHostService.DeepCopy())
				assert.DeepEqual(t, requestNames(requests), []string{"test/test-eps"})
			},
		},
		{
			Name: "Forward update",
			InitialVirtualState: []runtime.Object{
				updatedEndpointSlice,
			},
			InitialPhysicalState: []runtime.Object{
				syncedEndpointSlice,
				testSvcHostService,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					syncedUpdatedEndpointSlice,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				_, err := syncer.(*endpointSliceSyncer).Sync(syncCtx, synccontext.NewSyncEventWithOld(
					syncedEndpointSlice,
					syncedEndpointSlice,
					baseEndpointSlice,
					updatedEndpointSlice,
				))
				assert.NilError(t, err)
			},
		},
		{
			Name: "Forward update translates a changed service-name label",
			InitialVirtualState: []runtime.Object{
				retargetedEndpointSlice,
			},
			InitialPhysicalState: []runtime.Object{
				syncedSnapshot,
				testSvcHostService,
				otherHostService,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					syncedRetargetedEndpointSlice,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				_, err := syncer.(*endpointSliceSyncer).Sync(syncCtx, synccontext.NewSyncEventWithOld(
					syncedSnapshot.DeepCopy(),
					syncedSnapshot.DeepCopy(),
					baseEndpointSlice.DeepCopy(),
					retargetedEndpointSlice.DeepCopy(),
				))
				assert.NilError(t, err)
			},
		},
		{
			Name: "Host labels are kept when the host service lookup fails",
			InitialVirtualState: []runtime.Object{
				retargetedEndpointSlice,
			},
			InitialPhysicalState: []runtime.Object{
				syncedSnapshot,
				testSvcHostService,
				otherHostService,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					syncedSnapshot,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				syncCtx.HostClient = failServiceGetClient{Client: syncCtx.HostClient}
				_, err := syncer.(*endpointSliceSyncer).Sync(syncCtx, synccontext.NewSyncEventWithOld(
					syncedSnapshot.DeepCopy(),
					syncedSnapshot.DeepCopy(),
					baseEndpointSlice.DeepCopy(),
					retargetedEndpointSlice.DeepCopy(),
				))
				assert.ErrorContains(t, err, errServiceGet.Error())
			},
		},
		{
			Name: "Host change of the service-name label is reverted and not copied to virtual",
			InitialVirtualState: []runtime.Object{
				baseEndpointSlice,
			},
			InitialPhysicalState: []runtime.Object{
				tamperedHostEndpointSlice,
				testSvcHostService,
			},
			ExpectedVirtualState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					baseEndpointSlice,
				},
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					syncedSnapshot,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				_, err := syncer.(*endpointSliceSyncer).Sync(syncCtx, synccontext.NewSyncEventWithOld(
					syncedSnapshot.DeepCopy(),
					tamperedHostEndpointSlice.DeepCopy(),
					baseEndpointSlice.DeepCopy(),
					baseEndpointSlice.DeepCopy(),
				))
				assert.NilError(t, err)
			},
		},
		{
			Name: "Tenant EndpointSlice is not attached to the vCluster service through the kubernetes service",
			InitialVirtualState: []runtime.Object{
				hijackEndpointSlice,
				kubernetesSvc,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					syncedHijackEndpointSlice,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				_, fakeSyncer := newFakeSyncer(t, ctx)
				syncController, err := syncer.NewSyncController(ctx, fakeSyncer)
				assert.NilError(t, err)

				_, err = syncController.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{
					Namespace: hijackEndpointSlice.Namespace,
					Name:      hijackEndpointSlice.Name,
				}})
				assert.NilError(t, err)
			},
		},
		{
			Name: "Relabelling a tenant EndpointSlice to the kubernetes service removes the host service-name label",
			InitialVirtualState: []runtime.Object{
				hijackEndpointSlice,
				kubernetesSvc,
			},
			InitialPhysicalState: []runtime.Object{
				syncedBeforeHijackEndpointSlice,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					syncedHijackEndpointSlice,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, syncer := newFakeSyncer(t, ctx)
				_, err := syncer.Sync(syncCtx, synccontext.NewSyncEventWithOld(
					syncedBeforeHijackEndpointSlice.DeepCopy(),
					syncedBeforeHijackEndpointSlice.DeepCopy(),
					beforeHijackEndpointSlice.DeepCopy(),
					hijackEndpointSlice.DeepCopy(),
				))
				assert.NilError(t, err)
			},
		},
		{
			Name: "Host copy synced with a raw service-name label is deleted when the virtual label was removed",
			InitialVirtualState: []runtime.Object{
				unlabeledEndpointSlice,
			},
			InitialPhysicalState: []runtime.Object{
				legacyHostEndpointSlice,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {},
			},
			Sync: reconcileStart,
		},
		{
			Name: "Host copy synced with a raw service-name label is deleted when the virtual service does not exist",
			InitialVirtualState: []runtime.Object{
				missingSvcEndpointSlice,
			},
			InitialPhysicalState: []runtime.Object{
				legacyHostEndpointSlice,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {},
			},
			Sync: reconcileStart,
		},
		{
			Name: "Host EndpointSlice vCluster did not create is kept when the virtual service does not exist",
			InitialVirtualState: []runtime.Object{
				missingSvcEndpointSlice,
			},
			InitialPhysicalState: []runtime.Object{
				unmanagedHostEndpointSlice,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					unmanagedHostEndpointSlice,
				},
			},
			Sync: reconcileStart,
		},
		{
			Name: "Host EndpointSlice of another virtual EndpointSlice is kept when the virtual service does not exist",
			InitialVirtualState: []runtime.Object{
				missingSvcEndpointSlice,
			},
			InitialPhysicalState: []runtime.Object{
				otherVirtualHostEndpointSlice,
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					otherVirtualHostEndpointSlice,
				},
			},
			Sync: reconcileStart,
		},
		{
			// ENGCP-2206: the host copy deleted while the service was missing stayed in the object cache, so the
			// next sync took it for a host object someone deleted and deleted the tenant's EndpointSlice
			Name: "Tenant EndpointSlice relabelled to a missing service and back to a valid service is kept and synced again",
			InitialVirtualState: []runtime.Object{
				baseEndpointSlice,
				&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "test-svc", Namespace: baseEndpointSlice.Namespace}},
				&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: baseEndpointSlice.Namespace}},
			},
			InitialPhysicalState: []runtime.Object{
				testSvcHostService,
				otherHostService,
			},
			ExpectedVirtualState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					retargetedEndpointSlice,
				},
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					syncedRetargetedEndpointSlice,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				_, fakeSyncer := newFakeSyncer(t, ctx)
				syncController, err := syncer.NewSyncController(ctx, fakeSyncer)
				assert.NilError(t, err)

				vKey := types.NamespacedName{Namespace: baseEndpointSlice.Namespace, Name: baseEndpointSlice.Name}
				hKey := types.NamespacedName{Namespace: syncedSnapshot.Namespace, Name: syncedSnapshot.Name}
				reconcile := func() {
					_, err := syncController.Reconcile(ctx, ctrl.Request{NamespacedName: vKey})
					assert.NilError(t, err)
				}
				relabel := func(service string) {
					vEps := &discoveryv1.EndpointSlice{}
					assert.NilError(t, ctx.VirtualManager.GetClient().Get(ctx, vKey, vEps))
					vEps.Labels[translate.K8sServiceNameLabel] = service
					assert.NilError(t, ctx.VirtualManager.GetClient().Update(ctx, vEps))
				}

				// the host copy is created for the valid service
				reconcile()
				assert.NilError(t, ctx.HostManager.GetClient().Get(ctx, hKey, &discoveryv1.EndpointSlice{}))

				// the host copy is deleted while the service does not exist
				relabel("other-invalid")
				reconcile()
				err = ctx.HostManager.GetClient().Get(ctx, hKey, &discoveryv1.EndpointSlice{})
				assert.Assert(t, kerrors.IsNotFound(err), "expected host copy to be deleted, got %v", err)

				// the host copy is created again once the label names a valid service
				relabel("other")
				reconcile()
			},
		},
		{
			// the same as above, but the host copy is deleted because the tenant service gets a selector
			Name: "Tenant EndpointSlice is kept and synced again after its service gets a selector and loses it again",
			InitialVirtualState: []runtime.Object{
				baseEndpointSlice,
				&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "test-svc", Namespace: baseEndpointSlice.Namespace}},
			},
			InitialPhysicalState: []runtime.Object{
				testSvcHostService,
			},
			ExpectedVirtualState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					baseEndpointSlice,
				},
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					syncedSnapshot,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				_, fakeSyncer := newFakeSyncer(t, ctx)
				syncController, err := syncer.NewSyncController(ctx, fakeSyncer)
				assert.NilError(t, err)

				vKey := types.NamespacedName{Namespace: baseEndpointSlice.Namespace, Name: baseEndpointSlice.Name}
				hKey := types.NamespacedName{Namespace: syncedSnapshot.Namespace, Name: syncedSnapshot.Name}
				svcKey := types.NamespacedName{Namespace: baseEndpointSlice.Namespace, Name: "test-svc"}
				reconcile := func() {
					_, err := syncController.Reconcile(ctx, ctrl.Request{NamespacedName: vKey})
					assert.NilError(t, err)
				}
				setSelector := func(selector map[string]string) {
					svc := &corev1.Service{}
					assert.NilError(t, ctx.VirtualManager.GetClient().Get(ctx, svcKey, svc))
					svc.Spec.Selector = selector
					assert.NilError(t, ctx.VirtualManager.GetClient().Update(ctx, svc))
				}

				// the host copy is created for the service without a selector
				reconcile()
				assert.NilError(t, ctx.HostManager.GetClient().Get(ctx, hKey, &discoveryv1.EndpointSlice{}))

				// the host copy is deleted while Kubernetes manages the endpoints of the service
				setSelector(map[string]string{"app": "test"})
				reconcile()
				err = ctx.HostManager.GetClient().Get(ctx, hKey, &discoveryv1.EndpointSlice{})
				assert.Assert(t, kerrors.IsNotFound(err), "expected host copy to be deleted, got %v", err)

				// the host copy is created again once the service has no selector
				setSelector(nil)
				reconcile()
			},
		},
		{
			// the same as above, but the host copy is deleted because the tenant removes the service-name label
			Name: "Tenant EndpointSlice is kept and synced again after its service-name label is removed and added back",
			InitialVirtualState: []runtime.Object{
				baseEndpointSlice,
				&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "test-svc", Namespace: baseEndpointSlice.Namespace}},
			},
			InitialPhysicalState: []runtime.Object{
				testSvcHostService,
			},
			ExpectedVirtualState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					baseEndpointSlice,
				},
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					syncedSnapshot,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				_, fakeSyncer := newFakeSyncer(t, ctx)
				syncController, err := syncer.NewSyncController(ctx, fakeSyncer)
				assert.NilError(t, err)

				vKey := types.NamespacedName{Namespace: baseEndpointSlice.Namespace, Name: baseEndpointSlice.Name}
				hKey := types.NamespacedName{Namespace: syncedSnapshot.Namespace, Name: syncedSnapshot.Name}
				reconcile := func() error {
					_, err := syncController.Reconcile(ctx, ctrl.Request{NamespacedName: vKey})
					return err
				}
				setLabel := func(service string) {
					vEps := &discoveryv1.EndpointSlice{}
					assert.NilError(t, ctx.VirtualManager.GetClient().Get(ctx, vKey, vEps))
					if service == "" {
						delete(vEps.Labels, translate.K8sServiceNameLabel)
					} else {
						if vEps.Labels == nil {
							vEps.Labels = map[string]string{}
						}
						vEps.Labels[translate.K8sServiceNameLabel] = service
					}
					assert.NilError(t, ctx.VirtualManager.GetClient().Update(ctx, vEps))
				}

				// the host copy is created for the labelled slice
				assert.NilError(t, reconcile())
				assert.NilError(t, ctx.HostManager.GetClient().Get(ctx, hKey, &discoveryv1.EndpointSlice{}))

				// the host copy is deleted while the label is missing, and ReconcileStart reports the missing label
				setLabel("")
				assert.ErrorContains(t, reconcile(), "unable to retrieve label")
				err = ctx.HostManager.GetClient().Get(ctx, hKey, &discoveryv1.EndpointSlice{})
				assert.Assert(t, kerrors.IsNotFound(err), "expected host copy to be deleted, got %v", err)

				// the host copy is created again once the label is back
				setLabel("test-svc")
				assert.NilError(t, reconcile())
			},
		},
		{
			// the same as above, but the host copy is deleted because the tenant deletes its EndpointSlice and then
			// creates it again under the same name, before the object cache cleanup runs
			Name: "Tenant EndpointSlice deleted and created again under the same name is kept and synced again",
			InitialVirtualState: []runtime.Object{
				// the fake client starts objects it creates later at resource version 1, while an API server only
				// counts up, so the first slice starts there too, or the cached first slice makes the sync controller
				// requeue the second one as outdated
				func() *discoveryv1.EndpointSlice {
					eps := baseEndpointSlice.DeepCopy()
					eps.ResourceVersion = "1"
					return eps
				}(),
				&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "test-svc", Namespace: baseEndpointSlice.Namespace}},
			},
			InitialPhysicalState: []runtime.Object{
				testSvcHostService,
			},
			ExpectedVirtualState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					baseEndpointSlice,
				},
			},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {
					syncedSnapshot,
				},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				_, fakeSyncer := newFakeSyncer(t, ctx)
				syncController, err := syncer.NewSyncController(ctx, fakeSyncer)
				assert.NilError(t, err)

				vKey := types.NamespacedName{Namespace: baseEndpointSlice.Namespace, Name: baseEndpointSlice.Name}
				hKey := types.NamespacedName{Namespace: syncedSnapshot.Namespace, Name: syncedSnapshot.Name}
				reconcile := func() {
					_, err := syncController.Reconcile(ctx, ctrl.Request{NamespacedName: vKey})
					assert.NilError(t, err)
				}

				// the host copy is created for the tenant's EndpointSlice
				reconcile()
				assert.NilError(t, ctx.HostManager.GetClient().Get(ctx, hKey, &discoveryv1.EndpointSlice{}))

				// the host copy is deleted with the tenant's EndpointSlice
				vEps := &discoveryv1.EndpointSlice{}
				assert.NilError(t, ctx.VirtualManager.GetClient().Get(ctx, vKey, vEps))
				assert.NilError(t, ctx.VirtualManager.GetClient().Delete(ctx, vEps))
				reconcile()
				err = ctx.HostManager.GetClient().Get(ctx, hKey, &discoveryv1.EndpointSlice{})
				assert.Assert(t, kerrors.IsNotFound(err), "expected host copy to be deleted, got %v", err)

				// the host copy is created again for the EndpointSlice the tenant created again
				assert.NilError(t, ctx.VirtualManager.GetClient().Create(ctx, baseEndpointSlice.DeepCopy()))
				reconcile()
			},
		},
		{
			Name: "Don't sync default/kubernetes endpointSlice",
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, syncer := syncertesting.FakeStartSyncer(t, ctx, New)
				ok, _ := syncer.(*endpointSliceSyncer).ReconcileStart(syncCtx, request)
				assert.Equal(t, ok, true)
			},
		},
	})
}

// TestEndpointSlicesForService checks that a change of a virtual Service, such as the tenant deleting it, reconciles
// the virtual EndpointSlices labelled with its name, so ReconcileStart removes their host copies.
func TestEndpointSlicesForService(t *testing.T) {
	slice := func(name, namespace, service string) *discoveryv1.EndpointSlice {
		return &discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels:    map[string]string{translate.K8sServiceNameLabel: service},
		}}
	}
	vClient := testingutil.NewFakeClient(scheme.Scheme,
		slice("web-1", "test", "web"),
		slice("web-2", "test", "web"),
		slice("other", "test", "other"),
		slice("web-elsewhere", "elsewhere", "web"),
		&discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Name: "unlabeled", Namespace: "test"}},
	)

	// the service is already gone, so only its name and namespace are known
	deleted := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "test"}}
	requests := endpointSlicesForService(context.Background(), vClient, deleted)
	assert.DeepEqual(t, requestNames(requests), []string{"test/web-1", "test/web-2"})
}

func requestNames(requests []ctrl.Request) []string {
	names := make([]string, 0, len(requests))
	for _, request := range requests {
		names = append(names, request.String())
	}
	sort.Strings(names)
	return names
}
