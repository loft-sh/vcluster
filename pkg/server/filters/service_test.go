package filters

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"gotest.tools/v3/assert"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/loft-sh/vcluster/pkg/scheme"
	syncertesting "github.com/loft-sh/vcluster/pkg/syncer/testing"
	"github.com/loft-sh/vcluster/pkg/util/encoding"
	testingutil "github.com/loft-sh/vcluster/pkg/util/testing"
	"github.com/loft-sh/vcluster/pkg/util/translate"
)

// prod-x-team/web and team/web-x-prod translate to the same host name. Switching team/web-x-prod
// from ExternalName to NodePort must not change the host service of prod-x-team/web.
func TestUpdateServiceTypeSwitch(t *testing.T) {
	victim := types.NamespacedName{Namespace: "prod-x-team", Name: "web"}
	vName := types.NamespacedName{Namespace: "team", Name: "web-x-prod"}

	testCases := []struct {
		name          string
		hostOwner     types.NamespacedName
		expectedError bool
		expectedType  corev1.ServiceType
	}{
		{
			name:          "host service belongs to another virtual service",
			hostOwner:     victim,
			expectedError: true,
			expectedType:  corev1.ServiceTypeClusterIP,
		},
		{
			name:         "host service belongs to the virtual service",
			hostOwner:    vName,
			expectedType: corev1.ServiceTypeNodePort,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			translate.Default = translate.NewSingleNamespaceTranslator(testingutil.DefaultTestTargetNamespace)
			hostName := translate.Default.HostName(nil, vName.Name, vName.Namespace)
			assert.Equal(t, hostName, translate.Default.HostName(nil, victim.Name, victim.Namespace), "test names don't collide")

			test := syncertesting.SyncTest{
				InitialVirtualState: []runtime.Object{
					&corev1.Service{
						ObjectMeta: metav1.ObjectMeta{Namespace: vName.Namespace, Name: vName.Name},
						Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeExternalName, ExternalName: "example.com"},
					},
				},
				InitialPhysicalState: []runtime.Object{
					&corev1.Service{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: hostName.Namespace,
							Name:      hostName.Name,
							Annotations: map[string]string{
								translate.NameAnnotation:      tc.hostOwner.Name,
								translate.NamespaceAnnotation: tc.hostOwner.Namespace,
								translate.KindAnnotation:      corev1.SchemeGroupVersion.WithKind("Service").String(),
							},
						},
						Spec: corev1.ServiceSpec{
							Type:  corev1.ServiceTypeClusterIP,
							Ports: []corev1.ServicePort{{Name: "http", Port: 80, Protocol: corev1.ProtocolTCP}},
						},
					},
				},
			}
			pClient, vClient, vConfig := test.Setup()
			syncCtx := syncertesting.NewFakeRegisterContext(vConfig, pClient, vClient).ToSyncContext("update-service")

			oldVService := &corev1.Service{}
			assert.NilError(t, vClient.Get(t.Context(), vName, oldVService))
			newVService := oldVService.DeepCopy()
			newVService.Spec.Type = corev1.ServiceTypeNodePort
			newVService.Spec.ExternalName = ""
			newVService.Spec.Ports = []corev1.ServicePort{{Name: "ssh", Port: 22, Protocol: corev1.ProtocolTCP}}
			body, err := json.Marshal(newVService)
			assert.NilError(t, err)

			req := httptest.NewRequest(http.MethodPut, "/api/v1/namespaces/team/services/web-x-prod", bytes.NewReader(body))
			_, err = updateService(syncCtx, req, encoding.NewDecoder(scheme.Scheme, false), oldVService)
			if tc.expectedError {
				assert.Assert(t, kerrors.IsConflict(err), "expected a conflict, got %v", err)
				assert.Assert(t, !bytes.Contains([]byte(err.Error()), []byte(hostName.Name)), "error %q reveals the host name", err.Error())
			} else {
				assert.NilError(t, err)
			}

			pService := &corev1.Service{}
			assert.NilError(t, pClient.Get(t.Context(), hostName, pService))
			assert.Equal(t, pService.Spec.Type, tc.expectedType)
		})
	}
}

type allocateHostServiceClient struct {
	client.Client
}

func (c *allocateHostServiceClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if service, ok := obj.(*corev1.Service); ok {
		service.Spec.ClusterIP = "10.96.1.10"
		service.Spec.ClusterIPs = []string{"10.96.1.10", "fd00::10"}
		service.Spec.IPFamilies = []corev1.IPFamily{corev1.IPv4Protocol, corev1.IPv6Protocol}
		if len(service.Spec.Ports) > 0 {
			service.Spec.Ports[0].NodePort = 30080
		}
	}
	return c.Client.Create(ctx, obj, opts...)
}

type trackingVirtualServiceClient struct {
	client.Client
	creates int
	patches int
	deletes int
}

func (c *trackingVirtualServiceClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if _, ok := obj.(*corev1.Service); ok {
		c.creates++
	}
	return c.Client.Create(ctx, obj, opts...)
}

func (c *trackingVirtualServiceClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	if service, ok := obj.(*corev1.Service); ok {
		c.patches++
		err := c.Client.Patch(ctx, obj, patch, opts...)
		if err == nil && service.UID == "" {
			service.UID = types.UID("virtual-service-1")
		}
		return err
	}
	return c.Client.Patch(ctx, obj, patch, opts...)
}

func (c *trackingVirtualServiceClient) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	if _, ok := obj.(*corev1.Service); ok {
		c.deletes++
	}
	return c.Client.Delete(ctx, obj, opts...)
}

type cancelingHostServiceClient struct {
	client.Client
	cancel       context.CancelFunc
	deleteCalled bool
	deleteCtxErr error
}

func (c *cancelingHostServiceClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	err := (&allocateHostServiceClient{Client: c.Client}).Create(ctx, obj, opts...)
	if err == nil {
		c.cancel()
	}
	return err
}

func (c *cancelingHostServiceClient) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	c.deleteCalled = true
	c.deleteCtxErr = ctx.Err()
	return c.Client.Delete(ctx, obj, opts...)
}

type failingVirtualServiceClient struct {
	client.Client
	err       error
	getCtxErr error
}

func (c *failingVirtualServiceClient) Patch(_ context.Context, _ client.Object, _ client.Patch, _ ...client.PatchOption) error {
	return c.err
}

func (c *failingVirtualServiceClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	c.getCtxErr = ctx.Err()
	return c.Client.Get(ctx, key, obj, opts...)
}

type persistThenFailVirtualServiceClient struct {
	client.Client
	err       error
	getCtxErr error
}

func (c *persistThenFailVirtualServiceClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	if err := c.Client.Patch(context.WithoutCancel(ctx), obj, patch, opts...); err != nil {
		return err
	}
	return c.err
}

func (c *persistThenFailVirtualServiceClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	c.getCtxErr = ctx.Err()
	return c.Client.Get(ctx, key, obj, opts...)
}

type virtualManagerWithConfig struct {
	ctrl.Manager
	config *rest.Config
}

func (m *virtualManagerWithConfig) GetConfig() *rest.Config {
	return m.config
}

func newServiceApplyRequest(body []byte) *http.Request {
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/namespaces/team/services/web?fieldManager=helm", bytes.NewReader(body))
	req.Header.Set("Content-Type", string(types.ApplyPatchType))
	return req.WithContext(request.WithUser(request.WithRequestInfo(req.Context(), &request.RequestInfo{
		IsResourceRequest: true,
		Verb:              "patch",
		APIPrefix:         "api",
		APIGroup:          "",
		APIVersion:        "v1",
		Namespace:         "team",
		Resource:          "services",
		Name:              "web",
	}), &user.DefaultInfo{Name: "test-user", Groups: []string{"system:authenticated"}}))
}

func TestServiceApplyCreateRedirect(t *testing.T) {
	translate.Default = translate.NewSingleNamespaceTranslator(testingutil.DefaultTestTargetNamespace)

	var (
		storedService *corev1.Service
		patchBody     []byte
		patchQuery    string
		impersonated  string
		requests      []string
	)
	virtualAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests = append(requests, req.Method+" "+req.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == http.MethodPost && req.URL.Path == "/api/v1/namespaces/team/services":
			storedService = &corev1.Service{}
			if err := json.NewDecoder(req.Body).Decode(storedService); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			storedService.UID = types.UID("virtual-service-1")
			storedService.ResourceVersion = "1"
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(storedService)
		case req.Method == http.MethodPatch && req.URL.Path == "/api/v1/namespaces/team/services/web":
			patchBody, _ = io.ReadAll(req.Body)
			patchQuery = req.URL.RawQuery
			impersonated = req.Header.Get("Impersonate-User")
			storedService = &corev1.Service{}
			if err := json.Unmarshal(patchBody, storedService); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			storedService.UID = types.UID("virtual-service-1")
			storedService.ResourceVersion = "1"
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(storedService)
		default:
			http.NotFound(w, req)
		}
	}))
	defer virtualAPI.Close()

	test := syncertesting.SyncTest{}
	pClient, vClient, vConfig := test.Setup()
	registerCtx := syncertesting.NewFakeRegisterContext(vConfig, pClient, vClient)
	registerCtx.VirtualManager = &virtualManagerWithConfig{Manager: registerCtx.VirtualManager, config: &rest.Config{Host: virtualAPI.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}}

	downstreamCalled := false
	downstream := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		downstreamCalled = true
		w.WriteHeader(http.StatusNoContent)
	})
	handler := WithServiceCreateRedirect(downstream, registerCtx, &allocateHostServiceClient{Client: pClient}, vClient)

	applyBody := []byte(`apiVersion: v1
kind: Service
metadata:
  name: web
spec:
  type: NodePort
  ipFamilyPolicy: RequireDualStack
  ipFamilies:
  - IPv4
  - IPv6
  ports:
  - port: 80
`)
	req := newServiceApplyRequest(applyBody)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)

	assert.Equal(t, recorder.Code, http.StatusCreated)
	assert.Assert(t, !downstreamCalled)
	assert.DeepEqual(t, requests, []string{"PATCH /api/v1/namespaces/team/services/web"})
	assert.Assert(t, !bytes.Equal(patchBody, applyBody))
	assert.Equal(t, patchQuery, "fieldManager=helm")
	assert.Equal(t, impersonated, "test-user")
	assert.Assert(t, storedService != nil)
	assert.Equal(t, storedService.Spec.ClusterIP, "10.96.1.10")
	assert.DeepEqual(t, storedService.Spec.ClusterIPs, []string{"10.96.1.10", "fd00::10"})
	assert.Assert(t, storedService.Spec.IPFamilyPolicy != nil)
	assert.Equal(t, *storedService.Spec.IPFamilyPolicy, corev1.IPFamilyPolicyRequireDualStack)
}

func TestServiceApplyUpdatePassesThrough(t *testing.T) {
	translate.Default = translate.NewSingleNamespaceTranslator(testingutil.DefaultTestTargetNamespace)

	test := syncertesting.SyncTest{
		InitialVirtualState: []runtime.Object{
			&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "team", Name: "web"}},
		},
	}
	pClient, vClient, vConfig := test.Setup()
	registerCtx := syncertesting.NewFakeRegisterContext(vConfig, pClient, vClient)

	downstreamCalled := false
	downstream := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		downstreamCalled = true
		w.WriteHeader(http.StatusNoContent)
	})
	handler := WithServiceCreateRedirect(downstream, registerCtx, pClient, vClient)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, newServiceApplyRequest([]byte(`{"apiVersion":"v1","kind":"Service","metadata":{"name":"web"}}`)))

	assert.Equal(t, recorder.Code, http.StatusNoContent)
	assert.Assert(t, downstreamCalled)
}

func TestCreateServiceApplyUsesHostAllocation(t *testing.T) {
	translate.Default = translate.NewSingleNamespaceTranslator(testingutil.DefaultTestTargetNamespace)

	vName := types.NamespacedName{Namespace: "team", Name: "web"}
	hostName := translate.Default.HostName(nil, vName.Name, vName.Namespace)
	test := syncertesting.SyncTest{}
	pClient, vClient, vConfig := test.Setup()
	syncCtx := syncertesting.NewFakeRegisterContext(vConfig, pClient, vClient).ToSyncContext("apply-create-service")
	syncCtx.HostClient = &allocateHostServiceClient{Client: pClient}
	virtualClient := &trackingVirtualServiceClient{Client: vClient}
	syncCtx.VirtualClient = virtualClient

	applyBody := []byte(`apiVersion: v1
kind: Service
metadata:
  name: web
spec:
  type: NodePort
  ipFamilyPolicy: RequireDualStack
  ipFamilies:
  - IPv4
  - IPv6
  selector:
    app: test
  ports:
  - port: 80
`)
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/namespaces/team/services/web?fieldManager=helm", bytes.NewReader(applyBody))
	createdObj, err := createServiceApply(syncCtx, req, encoding.NewDecoder(scheme.Scheme, false), vName.Namespace, vName.Name, &metav1.PatchOptions{FieldManager: "helm"})
	assert.NilError(t, err)

	createdService, ok := createdObj.(*corev1.Service)
	assert.Assert(t, ok)
	assert.Equal(t, createdService.Spec.ClusterIP, "10.96.1.10")
	assert.DeepEqual(t, createdService.Spec.ClusterIPs, []string{"10.96.1.10", "fd00::10"})
	assert.Equal(t, createdService.Spec.Ports[0].NodePort, int32(30080))
	assert.Equal(t, virtualClient.creates, 0)
	assert.Equal(t, virtualClient.patches, 1)
	assert.Equal(t, virtualClient.deletes, 0)
	assert.Equal(t, string(createdService.UID), "virtual-service-1")

	hostService := &corev1.Service{}
	assert.NilError(t, pClient.Get(t.Context(), hostName, hostService))
	assert.DeepEqual(t, hostService.Spec.ClusterIPs, []string{"10.96.1.10", "fd00::10"})
	assert.DeepEqual(t, hostService.Spec.IPFamilies, []corev1.IPFamily{corev1.IPv4Protocol, corev1.IPv6Protocol})
	assert.Assert(t, hostService.Spec.IPFamilyPolicy != nil)
	assert.Equal(t, *hostService.Spec.IPFamilyPolicy, corev1.IPFamilyPolicyRequireDualStack)
	assert.Equal(t, hostService.Spec.Ports[0].NodePort, int32(30080))

	virtualService := &corev1.Service{}
	assert.NilError(t, vClient.Get(t.Context(), vName, virtualService))
	assert.DeepEqual(t, virtualService.Spec.ClusterIPs, []string{"10.96.1.10", "fd00::10"})
	assert.Equal(t, virtualService.Spec.Ports[0].NodePort, int32(30080))
}

func TestCreateServiceApplyCleansUpHostServiceAfterDefinitiveFailure(t *testing.T) {
	translate.Default = translate.NewSingleNamespaceTranslator(testingutil.DefaultTestTargetNamespace)

	vName := types.NamespacedName{Namespace: "team", Name: "web"}
	hostName := translate.Default.HostName(nil, vName.Name, vName.Namespace)
	test := syncertesting.SyncTest{}
	pClient, vClient, vConfig := test.Setup()
	syncCtx := syncertesting.NewFakeRegisterContext(vConfig, pClient, vClient).ToSyncContext("apply-create-service")
	requestCtx, cancel := context.WithCancel(context.Background())
	hostClient := &cancelingHostServiceClient{Client: pClient, cancel: cancel}
	syncCtx.HostClient = hostClient
	virtualClient := &failingVirtualServiceClient{Client: vClient, err: kerrors.NewBadRequest("invalid apply")}
	syncCtx.VirtualClient = virtualClient

	applyBody := []byte(`apiVersion: v1
kind: Service
metadata:
  name: web
spec:
  type: NodePort
  ports:
  - port: 80
`)
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/namespaces/team/services/web?fieldManager=helm", bytes.NewReader(applyBody)).WithContext(requestCtx)
	_, err := createServiceApply(syncCtx, req, encoding.NewDecoder(scheme.Scheme, false), vName.Namespace, vName.Name, &metav1.PatchOptions{FieldManager: "helm"})
	assert.Assert(t, kerrors.IsBadRequest(err), "expected bad request, got %v", err)
	assert.NilError(t, virtualClient.getCtxErr)
	assert.Assert(t, hostClient.deleteCalled)
	assert.NilError(t, hostClient.deleteCtxErr)

	hostService := &corev1.Service{}
	err = pClient.Get(t.Context(), hostName, hostService)
	assert.Assert(t, kerrors.IsNotFound(err), "expected host service cleanup, got %v", err)
}

func TestCreateServiceApplyKeepsHostServiceAfterCommittedCancel(t *testing.T) {
	translate.Default = translate.NewSingleNamespaceTranslator(testingutil.DefaultTestTargetNamespace)

	vName := types.NamespacedName{Namespace: "team", Name: "web"}
	hostName := translate.Default.HostName(nil, vName.Name, vName.Namespace)
	test := syncertesting.SyncTest{}
	pClient, vClient, vConfig := test.Setup()
	syncCtx := syncertesting.NewFakeRegisterContext(vConfig, pClient, vClient).ToSyncContext("apply-create-service")
	requestCtx, cancel := context.WithCancel(context.Background())
	hostClient := &cancelingHostServiceClient{Client: pClient, cancel: cancel}
	syncCtx.HostClient = hostClient
	virtualClient := &persistThenFailVirtualServiceClient{Client: vClient, err: context.Canceled}
	syncCtx.VirtualClient = virtualClient

	applyBody := []byte(`apiVersion: v1
kind: Service
metadata:
  name: web
spec:
  type: NodePort
  ports:
  - port: 80
`)
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/namespaces/team/services/web?fieldManager=helm", bytes.NewReader(applyBody)).WithContext(requestCtx)
	_, err := createServiceApply(syncCtx, req, encoding.NewDecoder(scheme.Scheme, false), vName.Namespace, vName.Name, &metav1.PatchOptions{FieldManager: "helm"})
	assert.ErrorIs(t, err, context.Canceled)
	assert.NilError(t, virtualClient.getCtxErr)
	assert.Assert(t, !hostClient.deleteCalled)

	hostService := &corev1.Service{}
	assert.NilError(t, pClient.Get(t.Context(), hostName, hostService))
	assert.Equal(t, hostService.Spec.ClusterIP, "10.96.1.10")
	virtualService := &corev1.Service{}
	assert.NilError(t, vClient.Get(t.Context(), vName, virtualService))
}
