package endpointslices

import (
	"testing"

	"github.com/loft-sh/vcluster/pkg/mappings"
	"github.com/loft-sh/vcluster/pkg/syncer"
	"github.com/loft-sh/vcluster/pkg/syncer/synccontext"
	syncertesting "github.com/loft-sh/vcluster/pkg/syncer/testing"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	"gotest.tools/assert"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// unavailableServicesMapper returns no host name, like the mapping store before it is readable or when recording a
// mapping fails right after a restart.
type unavailableServicesMapper struct {
	synccontext.Mapper
}

func (m unavailableServicesMapper) VirtualToHost(*synccontext.SyncContext, types.NamespacedName, client.Object) types.NamespacedName {
	return types.NamespacedName{}
}

// TestRestartFirstSyncKeepsServiceNameLabel mirrors issue #4298: after a syncer restart the object cache is empty, so the
// first reconcile of an existing host EndpointSlice must keep the host service name on the service-name label.
func TestRestartFirstSyncKeepsServiceNameLabel(t *testing.T) {
	hostServiceName := translate.Default.HostName(nil, "man", "demo").Name
	vService := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "man", Namespace: "demo"}}
	vSlice := &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "man-1",
			Namespace:       "demo",
			ResourceVersion: "999",
			Labels:          map[string]string{translate.K8sServiceNameLabel: "man"},
		},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{"10.10.10.12"}}},
	}
	// the object cache is empty after a restart, so the generic syncer seeds the old virtual object with its labels nil
	vSliceOld := vSlice.DeepCopy()
	vSliceOld.Labels = nil

	pService := &corev1.Service{ObjectMeta: metav1.ObjectMeta{
		Name:      hostServiceName,
		Namespace: "test",
		Labels:    map[string]string{translate.MarkerLabel: translate.VClusterName},
		Annotations: map[string]string{
			translate.NameAnnotation:          "man",
			translate.NamespaceAnnotation:     "demo",
			translate.UIDAnnotation:           "",
			translate.KindAnnotation:          corev1.SchemeGroupVersion.WithKind("Service").String(),
			translate.HostNamespaceAnnotation: "test",
			translate.HostNameAnnotation:      hostServiceName,
		},
	}}
	hostSliceName := translate.Default.HostName(nil, "man-1", "demo").Name
	pSlice := &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name:            hostSliceName,
			Namespace:       "test",
			ResourceVersion: "999",
			Annotations: map[string]string{
				translate.NameAnnotation:          "man-1",
				translate.NamespaceAnnotation:     "demo",
				translate.KindAnnotation:          discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice").String(),
				translate.HostNamespaceAnnotation: "test",
				translate.HostNameAnnotation:      hostSliceName,
				translate.UIDAnnotation:           "",
			},
			Labels: map[string]string{
				translate.K8sServiceNameLabel: hostServiceName,
				translate.NamespaceLabel:      "demo",
			},
		},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{"10.10.10.12"}}},
	}

	syncertesting.RunTests(t, []*syncertesting.SyncTest{
		{
			Name:                 "restart first sync keeps host service name",
			InitialVirtualState:  []runtime.Object{vService, vSlice},
			InitialPhysicalState: []runtime.Object{pService, pSlice},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {pSlice},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				_, fakeSyncer := newFakeSyncer(t, ctx)
				syncController, err := syncer.NewSyncController(ctx, fakeSyncer)
				assert.NilError(t, err)
				_, err = syncController.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "demo", Name: "man-1"}})
				assert.NilError(t, err)
			},
		},
		{
			Name:                 "restart first sync keeps host service name when the name mapping is unavailable",
			InitialVirtualState:  []runtime.Object{vService, vSlice},
			InitialPhysicalState: []runtime.Object{pService, pSlice},
			ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{
				discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"): {pSlice},
			},
			Sync: func(ctx *synccontext.RegisterContext) {
				syncCtx, fakeSyncer := newFakeSyncer(t, ctx)
				servicesMapper, err := ctx.Mappings.ByGVK(mappings.Services())
				assert.NilError(t, err)
				assert.NilError(t, ctx.Mappings.AddMapper(unavailableServicesMapper{Mapper: servicesMapper}))
				_, err = fakeSyncer.Sync(syncCtx, synccontext.NewSyncEventWithOld(
					pSlice.DeepCopy(),
					pSlice.DeepCopy(),
					vSliceOld.DeepCopy(),
					vSlice.DeepCopy(),
				))
				assert.NilError(t, err)
			},
		},
	})
}
