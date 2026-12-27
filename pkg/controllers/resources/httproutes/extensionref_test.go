package httproutes

import (
	"strings"
	"testing"

	pkgconfig "github.com/loft-sh/vcluster/pkg/config"
	routetranslate "github.com/loft-sh/vcluster/pkg/controllers/resources/gatewayroutes/translate"
	"github.com/loft-sh/vcluster/pkg/scheme"
	syncertesting "github.com/loft-sh/vcluster/pkg/syncer/testing"
	testingutil "github.com/loft-sh/vcluster/pkg/util/testing"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func routetranslateIsUnsupported(err error) bool {
	return routetranslate.IsUnsupportedReference(err)
}

// An ExtensionRef points at a tenant CRD that has no host mapping, so the
// translation must fail with a terminal unsupported-reference error instead of
// copying the reference unchanged to the host (issue #4337).
func TestSpecToHostRejectsExtensionRefFilter(t *testing.T) {
	vcConfig := &pkgconfig.VirtualClusterConfig{}
	vcConfig.Sync.ToHost.GatewayAPI.Gateways.Enabled = true
	vcConfig.Sync.ToHost.GatewayAPI.HTTPRoutes.Enabled = true
	pClient := testingutil.NewFakeClient(scheme.Scheme)
	vClient := testingutil.NewFakeClient(scheme.Scheme)
	registerCtx := syncertesting.NewFakeRegisterContext(vcConfig, pClient, vClient)
	syncCtx := registerCtx.ToSyncContext("httproute-test")

	group := gatewayv1.Group("traefik.io")
	kind := gatewayv1.Kind("Middleware")
	middleware := gatewayv1.ObjectName("cors")
	route := &gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "app"},
		Spec: gatewayv1.HTTPRouteSpec{
			Rules: []gatewayv1.HTTPRouteRule{{
				Filters: []gatewayv1.HTTPRouteFilter{{
					Type: gatewayv1.HTTPRouteFilterExtensionRef,
					ExtensionRef: &gatewayv1.LocalObjectReference{
						Group: group,
						Kind:  kind,
						Name:  middleware,
					},
				}},
			}},
		},
	}

	_, err := specToHost(syncCtx, route, true)
	if err == nil {
		t.Fatal("expected ExtensionRef filter to fail host translation")
	}
	if !routetranslateIsUnsupported(err) {
		t.Fatalf("expected unsupported-reference error, got: %v", err)
	}
	if !strings.Contains(err.Error(), "traefik.io") || !strings.Contains(err.Error(), "Middleware") {
		t.Fatalf("expected error to name the rejected group/kind, got: %v", err)
	}
}

// Filters vCluster does translate must keep working.
func TestSpecToHostStillAcceptsRequestMirrorFilter(t *testing.T) {
	vcConfig := &pkgconfig.VirtualClusterConfig{}
	vcConfig.Sync.ToHost.GatewayAPI.Gateways.Enabled = true
	vcConfig.Sync.ToHost.GatewayAPI.HTTPRoutes.Enabled = true
	vcConfig.Sync.ToHost.Services.Enabled = true
	virtualService := testingutil.NewFakeClient(scheme.Scheme)
	registerCtx := syncertesting.NewFakeRegisterContext(vcConfig, virtualService, virtualService)
	syncCtx := registerCtx.ToSyncContext("httproute-test")

	port := gatewayv1.PortNumber(80)
	route := &gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "app"},
		Spec: gatewayv1.HTTPRouteSpec{
			Rules: []gatewayv1.HTTPRouteRule{{
				Filters: []gatewayv1.HTTPRouteFilter{{
					Type: gatewayv1.HTTPRouteFilterRequestMirror,
					RequestMirror: &gatewayv1.HTTPRequestMirrorFilter{
						BackendRef: gatewayv1.BackendObjectReference{
							Name:      "mirror-svc",
							Namespace: ptr.To(gatewayv1.Namespace("team-a")),
							Port:      &port,
						},
					},
				}},
			}},
		},
	}

	// The mirror backend does not exist in this fixture, so translation fails
	// authorization; what matters is that it is NOT an unsupported-reference
	// error, i.e. the mirror filter itself is still handled.
	_, err := specToHost(syncCtx, route, true)
	if err == nil {
		t.Fatal("expected missing mirror backend to fail translation")
	}
	if routetranslateIsUnsupported(err) {
		t.Fatalf("requestMirror filters must remain supported, got: %v", err)
	}
}
