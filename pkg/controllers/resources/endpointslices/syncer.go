package endpointslices

import (
	"context"
	"errors"
	"fmt"

	"github.com/loft-sh/vcluster/pkg/mappings"
	"github.com/loft-sh/vcluster/pkg/patcher"
	"github.com/loft-sh/vcluster/pkg/pro"
	"github.com/loft-sh/vcluster/pkg/specialservices"
	"github.com/loft-sh/vcluster/pkg/syncer"
	"github.com/loft-sh/vcluster/pkg/syncer/synccontext"
	"github.com/loft-sh/vcluster/pkg/syncer/translator"
	syncertypes "github.com/loft-sh/vcluster/pkg/syncer/types"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/source"
)

func New(ctx *synccontext.RegisterContext) (syncertypes.Object, error) {
	mapper, err := ctx.Mappings.ByGVK(mappings.EndpointSlices())
	if err != nil {
		return nil, err
	}

	return &endpointSliceSyncer{
		GenericTranslator: translator.NewGenericTranslator(ctx, "endpointslice", &discoveryv1.EndpointSlice{}, mapper),

		excludedAnnotations: []string{
			"control-plane.alpha.kubernetes.io/leader",
		},
	}, nil
}

type endpointSliceSyncer struct {
	syncertypes.GenericTranslator

	excludedAnnotations []string
}

var _ syncertypes.OptionsProvider = &endpointSliceSyncer{}

func (s *endpointSliceSyncer) Options() *syncertypes.Options {
	return &syncertypes.Options{
		ObjectCaching: true,
	}
}

var _ syncertypes.Syncer = &endpointSliceSyncer{}

func (s *endpointSliceSyncer) Syncer() syncertypes.Sync[client.Object] {
	return syncer.ToGenericSyncer(s)
}

var _ syncertypes.ControllerModifier = &endpointSliceSyncer{}

// ModifyController also reconciles the EndpointSlices labelled with the name of a Service when that Service changes:
//   - a virtual Service: after the tenant deletes it, the host copy of such a slice is removed, so it does not stay
//     attached to a host Service that is created later under the same name.
//   - a host Service: the service-name label is set only once vCluster created its copy of the virtual Service, and
//     removed again when someone else created a host Service under that name, see isOwnHostService.
func (s *endpointSliceSyncer) ModifyController(ctx *synccontext.RegisterContext, bld *builder.Builder) (*builder.Builder, error) {
	virtualClient := ctx.VirtualManager.GetClient()
	syncContext := ctx.ToSyncContext("endpointslice-service-watch")
	return bld.
		Watches(&corev1.Service{}, handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []ctrl.Request {
			return endpointSlicesForService(ctx, virtualClient, obj)
		})).
		WatchesRawSource(source.Kind(ctx.HostManager.GetCache(), client.Object(&corev1.Service{}), handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []ctrl.Request {
			return endpointSlicesForHostService(ctx, syncContext, virtualClient, obj)
		}))), nil
}

// endpointSlicesForHostService returns a request for each virtual EndpointSlice labelled with the name of the virtual
// Service the host service maps to. In synced namespaces this also maps a host service vCluster did not create.
func endpointSlicesForHostService(ctx context.Context, syncContext *synccontext.SyncContext, virtualClient client.Reader, hostService client.Object) []ctrl.Request {
	vName := mappings.HostToVirtual(syncContext, hostService.GetName(), hostService.GetNamespace(), hostService, mappings.Services())
	if vName.Name == "" {
		return nil
	}

	return endpointSlicesForService(ctx, virtualClient, &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: vName.Name, Namespace: vName.Namespace}})
}

// endpointSlicesForService returns a request for each virtual EndpointSlice labelled with the name of the service.
func endpointSlicesForService(ctx context.Context, virtualClient client.Reader, service client.Object) []ctrl.Request {
	slices := &discoveryv1.EndpointSliceList{}
	err := virtualClient.List(ctx, slices, client.InNamespace(service.GetNamespace()), client.MatchingLabels{translate.K8sServiceNameLabel: service.GetName()})
	if err != nil {
		klog.FromContext(ctx).Error(err, "Error listing the endpointSlices of a service", "service", client.ObjectKeyFromObject(service).String())
		return nil
	}

	requests := make([]ctrl.Request, 0, len(slices.Items))
	for _, slice := range slices.Items {
		requests = append(requests, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: slice.Namespace, Name: slice.Name}})
	}
	return requests
}

func (s *endpointSliceSyncer) SyncToHost(ctx *synccontext.SyncContext, event *synccontext.SyncToHostEvent[*discoveryv1.EndpointSlice]) (ctrl.Result, error) {
	if event.HostOld != nil {
		return patcher.DeleteVirtualObject(ctx, event.Virtual, event.HostOld, "host object was deleted")
	}

	pObj, err := s.translate(ctx, event.Virtual)
	if err != nil {
		return ctrl.Result{}, err
	}
	err = pro.ApplyPatchesHostObject(ctx, nil, pObj, event.Virtual, ctx.Config.Sync.ToHost.EndpointSlices.Patches, false)
	if err != nil {
		return ctrl.Result{}, err
	}

	return patcher.CreateHostObject(ctx, event.Virtual, pObj, s.EventRecorder(), false)
}

func (s *endpointSliceSyncer) Sync(ctx *synccontext.SyncContext, event *synccontext.SyncEvent[*discoveryv1.EndpointSlice]) (_ ctrl.Result, retErr error) {
	patch, err := patcher.NewSyncerPatcher(ctx, event.Host, event.Virtual, patcher.TranslatePatches(ctx.Config.Sync.ToHost.EndpointSlices.Patches, false))
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("new syncer patcher: %w", err)
	}
	defer func() {
		if err := patch.Patch(ctx, event.Host, event.Virtual); err != nil {
			retErr = errors.Join(retErr, err)
		}

		if retErr != nil {
			s.EventRecorder().Eventf(
				event.Virtual,
				nil,
				"Warning",
				"SyncError",
				fmt.Sprintf("Sync%s", event.Virtual.GetObjectKind().GroupVersionKind().Kind),
				"Error syncing: %v",
				retErr,
			)
		}
	}()

	err = s.translateUpdate(ctx, event.Host, event.Virtual)
	if err != nil {
		return ctrl.Result{}, err
	}

	// bi-directional sync of annotations and labels
	event.Virtual.Annotations, event.Host.Annotations = translate.AnnotationsBidirectionalUpdate(event, s.excludedAnnotations...)
	// the service-name label is excluded from the bi-directional merge and always derived from the virtual
	// object, otherwise a tenant could point the host EndpointSlice at an arbitrary host service.
	// Remember the host object's own label, it is the fallback when the name mapping is unavailable.
	existingHostServiceName := event.Host.Labels[translate.K8sServiceNameLabel]
	event.Virtual.Labels, event.Host.Labels = translate.LabelsBidirectionalUpdate(event, translate.K8sServiceNameLabel)
	// assign only on success: the deferred patch still runs on error and would otherwise clear every host label
	hostLabels, err := s.translateServiceNameLabel(ctx, event.Virtual, event.Host.Namespace, event.Host.Labels, existingHostServiceName)
	if err != nil {
		return ctrl.Result{}, err
	}
	event.Host.Labels = hostLabels

	return ctrl.Result{}, nil
}

func (s *endpointSliceSyncer) SyncToVirtual(ctx *synccontext.SyncContext, event *synccontext.SyncToVirtualEvent[*discoveryv1.EndpointSlice]) (_ ctrl.Result, retErr error) {
	// virtual object is not here anymore, so we delete
	return patcher.DeleteHostObject(ctx, event.Host, event.VirtualOld, "virtual object was deleted")
}

var _ syncertypes.Starter = &endpointSliceSyncer{}

func (s *endpointSliceSyncer) ReconcileStart(ctx *synccontext.SyncContext, req ctrl.Request) (bool, error) {
	if req.NamespacedName == specialservices.DefaultKubernetesSvcKey {
		return true, nil
	}
	if specialservices.Default != nil {
		if _, ok := specialservices.Default.SpecialServicesToSync()[req.NamespacedName]; ok {
			return true, nil
		}
	}

	eps := &discoveryv1.EndpointSlice{}
	err := ctx.VirtualClient.Get(ctx, types.NamespacedName{
		Namespace: req.Namespace,
		Name:      req.Name,
	}, eps)
	if err != nil {
		// if endpointSlice is not found on virtual cluster, then remove it from host as well
		if kerrors.IsNotFound(err) {
			hostEps := &discoveryv1.EndpointSlice{}
			err = ctx.HostClient.Get(ctx, s.VirtualToHost(ctx, req.NamespacedName, nil), hostEps)
			if err != nil {
				if !kerrors.IsNotFound(err) {
					return true, fmt.Errorf("error retrieving host endpointSlice: %w", err)
				}
				return true, nil
			}
			// another virtual object might map to the same host name, so don't delete its endpointSlice
			if translate.BelongsToOtherVirtualObject(hostEps, req.NamespacedName, s.GroupVersionKind().String()) {
				return true, nil
			}
			err = ctx.HostClient.Delete(ctx, hostEps)
			if err != nil {
				return true, fmt.Errorf("error deleting endpointSlice from host %s: %w", eps.Name, err)
			}
			// the tenant may create an EndpointSlice under the same name again before the object cache cleanup runs
			forgetHostEndpointSlice(ctx, hostEps)
			return true, nil
		}

		return true, fmt.Errorf("error retrieving endpointslice: %w", err)
	}

	epsLabels := eps.GetLabels()
	svcName, ok := epsLabels[translate.K8sServiceNameLabel]
	if !ok {
		// Sync is skipped from here on, so remove a host copy an earlier version synced with a service-name label
		// the tenant chose, otherwise it stays attached to that host service
		if err := s.deleteManagedHostEndpointSlice(ctx, req.NamespacedName); err != nil {
			return true, err
		}
		return true, fmt.Errorf("unable to retrieve label 'kubernetes.io/service-name'")
	}

	svc := &corev1.Service{}
	err = ctx.VirtualClient.Get(ctx, types.NamespacedName{
		Namespace: req.Namespace,
		Name:      svcName,
	}, svc)
	if err != nil {
		if kerrors.IsNotFound(err) {
			// same as above, the host copy is synced again once the service exists
			return true, s.deleteManagedHostEndpointSlice(ctx, req.NamespacedName)
		}

		return true, err
	} else if svc.Spec.Selector != nil {
		// check if it was a managed endpointSlice object before and delete it
		endpointSlice := &discoveryv1.EndpointSlice{}
		err = ctx.HostClient.Get(ctx, s.VirtualToHost(ctx, req.NamespacedName, nil), endpointSlice)
		if err != nil {
			if !kerrors.IsNotFound(err) {
				return true, fmt.Errorf("error retrieving endpointSlice: %w", err)
			}
			return true, nil
		}

		// another virtual object might map to the same host name, so don't delete its endpointSlice
		if translate.BelongsToOtherVirtualObject(endpointSlice, req.NamespacedName, s.GroupVersionKind().String()) {
			return true, nil
		}

		// check if endpoints were created by us
		if endpointSlice.Annotations != nil && endpointSlice.Annotations[translate.NameAnnotation] != "" {
			// Deleting the endpointSlice is necessary here as some clusters would not correctly maintain
			// the endpointSlices if they were managed by us previously and now should be managed by Kubernetes.
			// In the worst case we would end up in a state where we have multiple endpoint slices pointing
			// to the same endpoints resulting in wrong DNS and cluster networking. Hence, deleting the previously
			// managed endpointSlices signals the Kubernetes controller to recreate the endpointSlices from the selector.
			klog.Infof("Refresh endpointSlice in physical cluster because they shouldn't be managed by vcluster anymore")
			err = ctx.HostClient.Delete(ctx, endpointSlice)
			if err != nil {
				return true, fmt.Errorf("error deleting endpointSlice %s/%s: %w", endpointSlice.Namespace, endpointSlice.Name, err)
			}
			forgetHostEndpointSlice(ctx, endpointSlice)
		}

		return true, nil
	}

	// another virtual service might map to the same host name, so don't touch the endpointSlices of its host service
	hostService := &corev1.Service{}
	err = ctx.HostClient.Get(ctx, mappings.VirtualToHost(ctx, svcName, req.Namespace, mappings.Services()), hostService)
	if err != nil && !kerrors.IsNotFound(err) {
		return true, fmt.Errorf("error retrieving host service: %w", err)
	} else if err == nil && translate.BelongsToOtherVirtualObject(hostService, types.NamespacedName{Namespace: req.Namespace, Name: svcName}, corev1.SchemeGroupVersion.WithKind("Service").String()) {
		// same as above, an earlier version may have synced a host copy that is attached to that host service
		return true, s.deleteManagedHostEndpointSlice(ctx, req.NamespacedName)
	}

	// check if it was a Kubernetes managed endpointSlice object before and delete it
	endpointSlice := &discoveryv1.EndpointSlice{}
	err = ctx.HostClient.Get(ctx, s.VirtualToHost(ctx, req.NamespacedName, nil), endpointSlice)
	if err == nil && (endpointSlice.Annotations == nil || endpointSlice.Annotations[translate.NameAnnotation] == "") {
		klog.Infof("Refresh endpointSlice in physical cluster because they should be managed by vCluster now")
		err = ctx.HostClient.Delete(ctx, endpointSlice)
		if err != nil {
			return true, fmt.Errorf("error deleting endpointSlice %s/%s: %w", endpointSlice.Namespace, endpointSlice.Name, err)
		}
	}

	return false, nil
}

func (s *endpointSliceSyncer) ReconcileEnd() {}

// deleteManagedHostEndpointSlice deletes the host copy of the virtual EndpointSlice, if vCluster created it and it
// belongs to no other virtual object.
func (s *endpointSliceSyncer) deleteManagedHostEndpointSlice(ctx *synccontext.SyncContext, vName types.NamespacedName) error {
	hostEps := &discoveryv1.EndpointSlice{}
	err := ctx.HostClient.Get(ctx, s.VirtualToHost(ctx, vName, nil), hostEps)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("error retrieving host endpointSlice: %w", err)
	}

	if hostEps.Annotations[translate.NameAnnotation] == "" || translate.BelongsToOtherVirtualObject(hostEps, vName, s.GroupVersionKind().String()) {
		return nil
	}

	klog.FromContext(ctx).Info("Delete host endpointSlice whose virtual endpointSlice is not synced", "host", client.ObjectKeyFromObject(hostEps).String())
	err = ctx.HostClient.Delete(ctx, hostEps)
	if err != nil && !kerrors.IsNotFound(err) {
		return fmt.Errorf("error deleting host endpointSlice %s/%s: %w", hostEps.Namespace, hostEps.Name, err)
	}

	forgetHostEndpointSlice(ctx, hostEps)
	return nil
}

// forgetHostEndpointSlice removes a host EndpointSlice that ReconcileStart deleted from the object cache.
// ReconcileStart skips the object cache update, so the cache would keep the deleted host copy while the virtual
// object exists. Once the slice syncs again, SyncToHost would then see the cached copy as a host object someone
// else deleted and delete the tenant's EndpointSlice instead of creating its host copy again.
func forgetHostEndpointSlice(ctx *synccontext.SyncContext, hostEps *discoveryv1.EndpointSlice) {
	if ctx.ObjectCache != nil {
		ctx.ObjectCache.Host().Delete(hostEps)
	}
}
