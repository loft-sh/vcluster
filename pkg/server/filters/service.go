package filters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/loft-sh/vcluster/pkg/controllers/resources/services"
	"github.com/loft-sh/vcluster/pkg/mappings"
	"github.com/loft-sh/vcluster/pkg/scheme"
	"github.com/loft-sh/vcluster/pkg/syncer/synccontext"
	"github.com/loft-sh/vcluster/pkg/util/clienthelper"
	"github.com/loft-sh/vcluster/pkg/util/encoding"
	"github.com/loft-sh/vcluster/pkg/util/random"
	requestpkg "github.com/loft-sh/vcluster/pkg/util/request"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversionscheme "k8s.io/apimachinery/pkg/apis/meta/internalversion/scheme"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/endpoints/handlers/negotiation"
	"k8s.io/apiserver/pkg/endpoints/handlers/responsewriters"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

func WithServiceCreateRedirect(handler http.Handler, registerCtx *synccontext.RegisterContext, uncachedLocalClient, uncachedVirtualClient client.Client) http.Handler {
	decoder := encoding.NewDecoder(scheme.Scheme, false)
	s := serializer.NewCodecFactory(scheme.Scheme)
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		info, ok := request.RequestInfoFrom(req.Context())
		if !ok {
			requestpkg.FailWithStatus(w, req, http.StatusInternalServerError, fmt.Errorf("request info is missing"))
			return
		}

		userInfo, ok := request.UserFrom(req.Context())
		if !ok {
			requestpkg.FailWithStatus(w, req, http.StatusInternalServerError, fmt.Errorf("user info is missing"))
			return
		}

		if info.APIVersion == corev1.SchemeGroupVersion.Version && info.APIGroup == corev1.SchemeGroupVersion.Group && info.Resource == "services" && info.Subresource == "" {
			if info.Verb == "create" {
				options := &metav1.CreateOptions{}
				if err := metainternalversionscheme.ParameterCodec.DecodeParameters(req.URL.Query(), metav1.SchemeGroupVersion, options); err != nil {
					responsewriters.ErrorNegotiated(err, s, corev1.SchemeGroupVersion, w, req)
					return
				}

				if len(options.DryRun) == 0 {
					uncachedVirtualImpersonatingClient, err := clienthelper.NewImpersonatingClient(registerCtx.VirtualManager.GetConfig(), uncachedVirtualClient.RESTMapper(), userInfo, uncachedVirtualClient.Scheme())
					if err != nil {
						responsewriters.ErrorNegotiated(err, s, corev1.SchemeGroupVersion, w, req)
						return
					}

					syncContext := registerCtx.ToSyncContext("create-service")
					syncContext.VirtualClient = uncachedVirtualImpersonatingClient
					syncContext.HostClient = uncachedLocalClient

					svc, err := createService(syncContext, req, decoder, info.Namespace)
					if err != nil {
						responsewriters.ErrorNegotiated(err, s, corev1.SchemeGroupVersion, w, req)
						return
					}

					responsewriters.WriteObjectNegotiated(s, negotiation.DefaultEndpointRestrictions, corev1.SchemeGroupVersion, w, req, http.StatusCreated, svc, false)
					return
				}
			} else if info.Verb == "patch" && info.Name != "" && isApplyPatch(req.Header.Get("Content-Type")) {
				options := &metav1.PatchOptions{}
				if err := metainternalversionscheme.ParameterCodec.DecodeParameters(req.URL.Query(), metav1.SchemeGroupVersion, options); err != nil {
					responsewriters.ErrorNegotiated(err, s, corev1.SchemeGroupVersion, w, req)
					return
				}

				if len(options.DryRun) == 0 {
					vService := &corev1.Service{}
					err := uncachedVirtualClient.Get(req.Context(), client.ObjectKey{Namespace: info.Namespace, Name: info.Name}, vService)
					if err != nil && !kerrors.IsNotFound(err) {
						responsewriters.ErrorNegotiated(err, s, corev1.SchemeGroupVersion, w, req)
						return
					}

					if kerrors.IsNotFound(err) {
						uncachedVirtualImpersonatingClient, err := clienthelper.NewImpersonatingClient(registerCtx.VirtualManager.GetConfig(), uncachedVirtualClient.RESTMapper(), userInfo, uncachedVirtualClient.Scheme())
						if err != nil {
							responsewriters.ErrorNegotiated(err, s, corev1.SchemeGroupVersion, w, req)
							return
						}

						syncContext := registerCtx.ToSyncContext("apply-create-service")
						syncContext.VirtualClient = uncachedVirtualImpersonatingClient
						syncContext.HostClient = uncachedLocalClient

						svc, err := createServiceApply(syncContext, req, decoder, info.Namespace, info.Name, options)
						if err != nil {
							responsewriters.ErrorNegotiated(err, s, corev1.SchemeGroupVersion, w, req)
							return
						}

						responsewriters.WriteObjectNegotiated(s, negotiation.DefaultEndpointRestrictions, corev1.SchemeGroupVersion, w, req, http.StatusCreated, svc, false)
						return
					}
				}
			} else if info.Verb == "update" {
				options := &metav1.UpdateOptions{}
				if err := metainternalversionscheme.ParameterCodec.DecodeParameters(req.URL.Query(), metav1.SchemeGroupVersion, options); err != nil {
					responsewriters.ErrorNegotiated(err, s, corev1.SchemeGroupVersion, w, req)
					return
				}

				if len(options.DryRun) == 0 {
					// the only case we have to intercept this is when the service type changes from ExternalName
					vService := &corev1.Service{}
					err := uncachedVirtualClient.Get(req.Context(), client.ObjectKey{Namespace: info.Namespace, Name: info.Name}, vService)
					if err != nil {
						responsewriters.ErrorNegotiated(err, s, corev1.SchemeGroupVersion, w, req)
						return
					}

					if vService.Spec.Type == corev1.ServiceTypeExternalName {
						uncachedVirtualImpersonatingClient, err := clienthelper.NewImpersonatingClient(registerCtx.VirtualManager.GetConfig(), uncachedVirtualClient.RESTMapper(), userInfo, uncachedVirtualClient.Scheme())
						if err != nil {
							responsewriters.ErrorNegotiated(err, s, corev1.SchemeGroupVersion, w, req)
							return
						}

						syncContext := registerCtx.ToSyncContext("update-service")
						syncContext.VirtualClient = uncachedVirtualImpersonatingClient
						syncContext.HostClient = uncachedLocalClient

						svc, err := updateService(syncContext, req, decoder, vService)
						if err != nil {
							responsewriters.ErrorNegotiated(err, s, corev1.SchemeGroupVersion, w, req)
							return
						}

						responsewriters.WriteObjectNegotiated(s, negotiation.DefaultEndpointRestrictions, corev1.SchemeGroupVersion, w, req, http.StatusOK, svc, false)
						return
					}
				}
			}
		}

		handler.ServeHTTP(w, req)
	})
}

func updateService(ctx *synccontext.SyncContext, req *http.Request, decoder encoding.Decoder, oldVService *corev1.Service) (runtime.Object, error) {
	// authorization will be done at this point already, so we can redirect the request to the physical cluster
	rawObj, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}

	serviceGVK := corev1.SchemeGroupVersion.WithKind("Service")
	svc, err := decoder.Decode(rawObj, &serviceGVK)
	if err != nil {
		return nil, err
	}

	newVService, ok := svc.(*corev1.Service)
	if !ok {
		return nil, fmt.Errorf("expected service object")
	}

	// type has not changed, we just update here
	if newVService.ResourceVersion != oldVService.ResourceVersion || newVService.Spec.Type == oldVService.Spec.Type || newVService.Spec.ClusterIP != "" {
		err = ctx.VirtualClient.Update(req.Context(), newVService)
		if err != nil {
			return nil, err
		}

		return newVService, nil
	}

	// okay now we have to change the physical service
	pService := &corev1.Service{}
	pServiceName := mappings.VirtualToHost(ctx, oldVService.Name, oldVService.Namespace, mappings.Services())
	err = ctx.HostClient.Get(ctx, pServiceName, pService)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return nil, kerrors.NewNotFound(corev1.Resource("services"), oldVService.Name)
		}

		return nil, err
	}

	// another virtual service might map to the same host name, so don't change its host service
	if translate.BelongsToOtherVirtualObject(pService, types.NamespacedName{Namespace: oldVService.Namespace, Name: oldVService.Name}, serviceGVK.String()) {
		return nil, kerrors.NewConflict(corev1.Resource("services"), oldVService.Name, errors.New("another object in this cluster already maps to the same host name, rename this object to change its type"))
	}

	// we try to patch the service as this has the best chances to go through
	originalPService := pService.DeepCopy()
	pService.Spec.Type = newVService.Spec.Type
	pService.Spec.Ports = newVService.Spec.Ports
	pService.Spec.ClusterIP = ""
	err = ctx.HostClient.Patch(ctx, pService, client.MergeFrom(originalPService))
	if err != nil {
		return nil, err
	}

	// now we have the cluster ip that we can apply to the new service
	newVService.Spec.ClusterIP = pService.Spec.ClusterIP
	// also we need to apply newly allocated node ports
	newVService.Spec.HealthCheckNodePort = pService.Spec.HealthCheckNodePort
	newVService.Spec.Ports = pService.Spec.Ports

	err = ctx.VirtualClient.Update(ctx, newVService)
	if err != nil {
		// this is actually worst case that can happen, as we have somehow now a really strange
		// state in the cluster. This needs to be cleaned up by the controller via delete and create
		// and we delete the physical service here. Maybe there is a better solution to this, but for
		// now it works
		_ = ctx.HostClient.Delete(ctx, pService)
		return nil, err
	}

	return newVService, nil
}

func isApplyPatch(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	return err == nil && types.PatchType(mediaType) == types.ApplyPatchType
}

func createServiceApply(ctx *synccontext.SyncContext, req *http.Request, decoder encoding.Decoder, fromNamespace, name string, options *metav1.PatchOptions) (runtime.Object, error) {
	// SSA creation bypasses the POST interceptor. Allocate the service on the host first and
	// inject the allocated values into the apply request, so the virtual apiserver can create
	// the service with matching immutable fields in a single apply operation.
	// authorization will be done at this point already, so we can redirect the request to the physical cluster
	rawObj, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}

	serviceGVK := corev1.SchemeGroupVersion.WithKind("Service")
	svc, err := decoder.Decode(rawObj, &serviceGVK)
	if err != nil {
		return nil, err
	}

	vService, ok := svc.(*corev1.Service)
	if !ok {
		return nil, fmt.Errorf("expected service object")
	}

	if vService.Name == "" {
		vService.Name = name
	}
	if vService.Name != name {
		return nil, kerrors.NewBadRequest("the name of the object does not match the name in the request URL")
	}
	if vService.Namespace == "" {
		vService.Namespace = fromNamespace
	}
	if vService.Namespace != fromNamespace {
		return nil, kerrors.NewBadRequest("the namespace of the object does not match the namespace in the request URL")
	}

	newService, err := createHostService(ctx, req, vService)
	if err != nil {
		return nil, err
	}

	rawObj, err = addAllocatedServiceFields(rawObj, newService)
	if err != nil {
		deleteHostServiceIfVirtualServiceAbsent(req.Context(), ctx.VirtualClient, ctx.HostClient, newService, client.ObjectKey{Namespace: vService.Namespace, Name: vService.Name})
		return nil, err
	}

	patchedService := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: vService.Namespace, Name: vService.Name}}
	err = ctx.VirtualClient.Patch(req.Context(), patchedService, client.RawPatch(types.ApplyPatchType, rawObj), &client.PatchOptions{Raw: options.DeepCopy()})
	if err != nil {
		deleteHostServiceIfVirtualServiceAbsent(req.Context(), ctx.VirtualClient, ctx.HostClient, newService, client.ObjectKey{Namespace: vService.Namespace, Name: vService.Name})
		return nil, err
	}

	return patchedService, nil
}

func deleteHostServiceIfVirtualServiceAbsent(requestCtx context.Context, virtualClient, hostClient client.Client, hostService *corev1.Service, virtualKey client.ObjectKey) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(requestCtx), 10*time.Second)
	defer cancel()

	// A patch error can mean the virtual apiserver stored the service but the response
	// was lost. Only remove the host allocation if the virtual service is definitely absent.
	virtualService := &corev1.Service{}
	err := virtualClient.Get(cleanupCtx, virtualKey, virtualService)
	if err == nil {
		return
	}
	if !kerrors.IsNotFound(err) {
		klog.Infof("Not deleting host service %s/%s because virtual service %s/%s state is unknown: %v", hostService.Namespace, hostService.Name, virtualKey.Namespace, virtualKey.Name, err)
		return
	}

	_ = hostClient.Delete(cleanupCtx, hostService)
}

func addAllocatedServiceFields(rawObj []byte, newService *corev1.Service) ([]byte, error) {
	applyObj := map[string]interface{}{}
	if err := yaml.Unmarshal(rawObj, &applyObj); err != nil {
		return nil, err
	}

	spec := map[string]interface{}{}
	if rawSpec, ok := applyObj["spec"]; ok && rawSpec != nil {
		var ok bool
		spec, ok = rawSpec.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("expected service spec object")
		}
	} else {
		applyObj["spec"] = spec
	}

	if newService.Spec.ClusterIP != "" {
		spec["clusterIP"] = newService.Spec.ClusterIP
	}
	if len(newService.Spec.ClusterIPs) > 0 {
		clusterIPs := make([]interface{}, 0, len(newService.Spec.ClusterIPs))
		for _, clusterIP := range newService.Spec.ClusterIPs {
			clusterIPs = append(clusterIPs, clusterIP)
		}
		spec["clusterIPs"] = clusterIPs
	}
	if newService.Spec.HealthCheckNodePort != 0 {
		spec["healthCheckNodePort"] = newService.Spec.HealthCheckNodePort
	}

	if ports, ok := spec["ports"].([]interface{}); ok {
		for i, rawPort := range ports {
			if i >= len(newService.Spec.Ports) {
				break
			}
			port, ok := rawPort.(map[string]interface{})
			if !ok {
				return nil, fmt.Errorf("expected service port object")
			}
			if newService.Spec.Ports[i].NodePort != 0 {
				port["nodePort"] = newService.Spec.Ports[i].NodePort
			}
		}
	}

	return json.Marshal(applyObj)
}

func createService(ctx *synccontext.SyncContext, req *http.Request, decoder encoding.Decoder, fromNamespace string) (runtime.Object, error) {
	// authorization will be done at this point already, so we can redirect the request to the physical cluster
	rawObj, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}

	serviceGVK := corev1.SchemeGroupVersion.WithKind("Service")
	svc, err := decoder.Decode(rawObj, &serviceGVK)
	if err != nil {
		return nil, err
	}

	vService, ok := svc.(*corev1.Service)
	if !ok {
		return nil, fmt.Errorf("expected service object")
	}

	// make sure the namespace is correct and filled
	vService.Namespace = fromNamespace

	// generate a name, because this field is cleared
	if vService.GenerateName != "" && vService.Name == "" {
		vService.Name = vService.GenerateName + random.String(5)
	}

	vService, _, err = createServiceHostFirst(ctx, req, vService)
	if err != nil {
		return nil, err
	}

	return vService, nil
}

func createHostService(ctx *synccontext.SyncContext, req *http.Request, vService *corev1.Service) (*corev1.Service, error) {
	newService := translate.HostMetadata(vService, mappings.VirtualToHost(ctx, vService.Name, vService.Namespace, mappings.Services()))
	if newService.Annotations == nil {
		newService.Annotations = map[string]string{}
	}
	newService.Annotations[services.ServiceBlockDeletion] = "true"
	newService.Spec.Selector = translate.HostLabelsMap(vService.Spec.Selector, nil, vService.Namespace, false)
	err := ctx.HostClient.Create(req.Context(), newService)
	if err != nil {
		klog.Infof("Error creating service in physical cluster: %v", err)
		if kerrors.IsAlreadyExists(err) {
			return nil, kerrors.NewAlreadyExists(corev1.Resource("services"), vService.Name)
		}

		return nil, err
	}

	return newService, nil
}

func createServiceHostFirst(ctx *synccontext.SyncContext, req *http.Request, vService *corev1.Service) (*corev1.Service, *corev1.Service, error) {
	newService, err := createHostService(ctx, req, vService)
	if err != nil {
		return nil, nil, err
	}

	vService.Spec.ClusterIP = newService.Spec.ClusterIP
	vService.Spec.ClusterIPs = newService.Spec.ClusterIPs
	vService.Spec.Ports = newService.Spec.Ports
	vService.Spec.HealthCheckNodePort = newService.Spec.HealthCheckNodePort
	vService.Status = newService.Status

	// now create the service in the virtual cluster
	err = ctx.VirtualClient.Create(req.Context(), vService)
	if err != nil {
		// try to cleanup the created physical service
		klog.Infof("Error creating service in virtual cluster: %v", err)
		_ = ctx.HostClient.Delete(ctx, newService)
		return nil, nil, err
	}

	return vService, newService, nil
}
