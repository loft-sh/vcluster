package endpointslices

import (
	"fmt"

	"github.com/loft-sh/vcluster/pkg/mappings"
	"github.com/loft-sh/vcluster/pkg/specialservices"
	"github.com/loft-sh/vcluster/pkg/syncer/synccontext"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func (s *endpointSliceSyncer) translate(ctx *synccontext.SyncContext, vObj client.Object) (*discoveryv1.EndpointSlice, error) {
	endpointSlice := translate.HostMetadata(vObj.(*discoveryv1.EndpointSlice),
		s.VirtualToHost(ctx, types.NamespacedName{Name: vObj.GetName(), Namespace: vObj.GetNamespace()}, vObj),
		s.excludedAnnotations...)

	// in case of selector-less service, we need to add "kubernetes.io/service-name" label manually
	var err error
	endpointSlice.Labels, err = s.translateServiceNameLabel(ctx, vObj, endpointSlice.Namespace, endpointSlice.Labels, "")
	if err != nil {
		return nil, err
	}
	s.translateSpec(ctx, endpointSlice)
	return endpointSlice, nil
}

// translateServiceNameLabel sets the "kubernetes.io/service-name" label of the host EndpointSlice in hostNamespace to
// the host name of the virtual service the virtual EndpointSlice belongs to. The value is never copied from the
// virtual object as is, because kube-proxy attaches every EndpointSlice carrying that label to the named host service.
// The label is only set when that host service is vCluster's own copy of the virtual service, see isOwnHostService.
// Until vCluster creates that copy the label is left off, and the host service watch in ModifyController sets it then.
// existingHostServiceName is the label already on the host EndpointSlice, if any. It is used when the name mapping
// store is not readable on the first sync after a restart or leader change, so the label is not dropped from a slice
// that already points at vCluster's own host service.
func (s *endpointSliceSyncer) translateServiceNameLabel(ctx *synccontext.SyncContext, vObj client.Object, hostNamespace string, hostLabels map[string]string, existingHostServiceName string) (map[string]string, error) {
	virtualSvcName := vObj.GetLabels()[translate.K8sServiceNameLabel]
	if virtualSvcName == "" {
		delete(hostLabels, translate.K8sServiceNameLabel)
		return hostLabels, nil
	}

	// the services mapper maps default/kubernetes to the vCluster's own host service, whose endpoints vCluster manages
	// itself, so a tenant EndpointSlice must never be attached to it
	if (types.NamespacedName{Name: virtualSvcName, Namespace: vObj.GetNamespace()}) == specialservices.DefaultKubernetesSvcKey {
		delete(hostLabels, translate.K8sServiceNameLabel)
		return hostLabels, nil
	}

	virtualSvc := types.NamespacedName{Name: virtualSvcName, Namespace: vObj.GetNamespace()}
	hostSvcs := []types.NamespacedName{mappings.VirtualToHost(ctx, virtualSvc.Name, virtualSvc.Namespace, mappings.Services())}
	if existingHostServiceName != "" {
		hostSvcs = append(hostSvcs, types.NamespacedName{Name: existingHostServiceName, Namespace: hostNamespace})
	}

	for _, hostSvc := range hostSvcs {
		if hostSvc.Name == "" || hostSvc.Namespace != hostNamespace {
			continue
		}
		own, err := s.isOwnHostService(ctx, hostSvc, virtualSvc)
		if err != nil {
			return nil, err
		}
		if !own {
			continue
		}

		if hostLabels == nil {
			hostLabels = map[string]string{}
		}
		hostLabels[translate.K8sServiceNameLabel] = hostSvc.Name
		return hostLabels, nil
	}

	delete(hostLabels, translate.K8sServiceNameLabel)
	return hostLabels, nil
}

// isOwnHostService reports whether hostSvc is the host service vCluster created for virtualSvc. It must carry this
// vCluster's marker label, which vCluster puts on every host object it creates and a tenant can't set, and belong to
// virtualSvc.
// A host service that does not exist yet is not owned, because anyone may create it under that name first.
func (s *endpointSliceSyncer) isOwnHostService(ctx *synccontext.SyncContext, hostSvc, virtualSvc types.NamespacedName) (bool, error) {
	hostService := &corev1.Service{}
	err := ctx.HostClient.Get(ctx, hostSvc, hostService)
	if kerrors.IsNotFound(err) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("get host service %s: %w", hostSvc.String(), err)
	}

	// mappings.IsManaged is not used here, because it also reports every host object that is in the name mapping
	// store as managed, which includes a host service that was created on the host and imported
	return hostService.Labels[translate.MarkerLabel] == translate.VClusterName &&
		hostService.Annotations[translate.NameAnnotation] == virtualSvc.Name &&
		hostService.Annotations[translate.NamespaceAnnotation] == virtualSvc.Namespace, nil
}

func (s *endpointSliceSyncer) translateSpec(ctx *synccontext.SyncContext, endpointSlice *discoveryv1.EndpointSlice) {
	// translate the endpoints
	for i, ep := range endpointSlice.Endpoints {
		if ep.TargetRef != nil && ep.TargetRef.Kind == "Pod" {
			nameAndNamespace := mappings.VirtualToHost(ctx, ep.TargetRef.Name, ep.TargetRef.Namespace, mappings.Pods())
			endpointSlice.Endpoints[i].TargetRef.Name = nameAndNamespace.Name
			endpointSlice.Endpoints[i].TargetRef.Namespace = nameAndNamespace.Namespace
		}
	}
}

func (s *endpointSliceSyncer) translateUpdate(ctx *synccontext.SyncContext, pObj, vObj *discoveryv1.EndpointSlice) error {
	// check endpointSlice.Endpoints
	translated := vObj.DeepCopy()
	s.translateSpec(ctx, translated)
	pObj.Endpoints = translated.Endpoints
	return nil
}
