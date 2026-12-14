package filters

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/loft-sh/vcluster/pkg/mappings"
	"github.com/loft-sh/vcluster/pkg/mappings/resources"
	"github.com/loft-sh/vcluster/pkg/mappings/store"
	"github.com/loft-sh/vcluster/pkg/mappings/store/verify"
	"github.com/loft-sh/vcluster/pkg/scheme"
	"github.com/loft-sh/vcluster/pkg/syncer/synccontext"
	testingutil "github.com/loft-sh/vcluster/pkg/util/testing"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
)

type noopStoreBackend struct{}

var benchmarkMetricsDecodeSink []*dto.MetricFamily

func TestParseKubeletContainerLogsPath(t *testing.T) {
	tests := []struct {
		name          string
		path          string
		wantOK        bool
		wantPrefix    string
		wantNamespace string
		wantPod       string
		wantContainer string
	}{
		{
			name:          "exact form",
			path:          "/api/v1/nodes/node-1/proxy/containerLogs/ns/pod/container",
			wantOK:        true,
			wantPrefix:    "/api/v1/nodes/node-1",
			wantNamespace: "ns",
			wantPod:       "pod",
			wantContainer: "container",
		},
		{
			name:   "trailing traversal to pods",
			path:   "/api/v1/nodes/node-1/proxy/containerLogs/ns/pod/container/../../../../pods",
			wantOK: false,
		},
		{
			name:   "trailing traversal to configz",
			path:   "/api/v1/nodes/node-1/proxy/containerLogs/ns/pod/container/../../../../configz",
			wantOK: false,
		},
		{
			name:   "traversal to second containerLogs",
			path:   "/api/v1/nodes/node-1/proxy/containerLogs/ns/pod/container/../../../other-ns/other-pod/other-container",
			wantOK: false,
		},
		{
			name:   "extra segment without dots",
			path:   "/api/v1/nodes/node-1/proxy/containerLogs/ns/pod/container/extra",
			wantOK: false,
		},
		{
			name:   "trailing slash",
			path:   "/api/v1/nodes/node-1/proxy/containerLogs/ns/pod/container/",
			wantOK: false,
		},
		{
			name:   "missing container",
			path:   "/api/v1/nodes/node-1/proxy/containerLogs/ns/pod",
			wantOK: false,
		},
		{
			name:   "empty segment",
			path:   "/api/v1/nodes/node-1/proxy/containerLogs/ns//container",
			wantOK: false,
		},
		{
			name:   "dot container",
			path:   "/api/v1/nodes/node-1/proxy/containerLogs/ns/pod/..",
			wantOK: false,
		},
		{
			name:   "unexpected prefix",
			path:   "/api/v1/nodes/node-1/extra/proxy/containerLogs/ns/pod/container",
			wantOK: false,
		},
		{
			name:   "not a containerLogs path",
			path:   "/api/v1/nodes/node-1/proxy/pods",
			wantOK: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prefix, namespace, pod, container, ok := parseKubeletContainerLogsPath(tt.path)
			if ok != tt.wantOK {
				t.Fatalf("expected ok=%v for %q, got %v", tt.wantOK, tt.path, ok)
			}
			if !tt.wantOK {
				return
			}
			if prefix != tt.wantPrefix || namespace != tt.wantNamespace || pod != tt.wantPod || container != tt.wantContainer {
				t.Fatalf("expected (%q, %q, %q, %q), got (%q, %q, %q, %q)",
					tt.wantPrefix, tt.wantNamespace, tt.wantPod, tt.wantContainer,
					prefix, namespace, pod, container)
			}
		})
	}
}

func TestEnforceKubeletSubpathAllowlistRejectsUnvalidatedPaths(t *testing.T) {
	s := serializer.NewCodecFactory(scheme.Scheme)
	tests := []struct {
		name       string
		path       string
		sharedNode bool
		wantStatus int
	}{
		{
			name:       "containerLogs with trailing traversal to pods",
			path:       "/api/v1/nodes/node-1/proxy/containerLogs/ns/pod/container/../../../../pods",
			sharedNode: true,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "containerLogs with trailing traversal on dedicated nodes",
			path:       "/api/v1/nodes/node-1/proxy/containerLogs/ns/pod/container/../../../../configz",
			sharedNode: false,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "traversal ending in an allowed suffix",
			path:       "/api/v1/nodes/node-1/proxy/configz/../healthz",
			sharedNode: true,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "current directory segment",
			path:       "/api/v1/nodes/node-1/proxy/./pods",
			sharedNode: true,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "containerLogs with extra segment",
			path:       "/api/v1/nodes/node-1/proxy/containerLogs/ns/pod/container/extra",
			sharedNode: true,
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "containerLogs with extra segment on dedicated nodes",
			path:       "/api/v1/nodes/node-1/proxy/containerLogs/ns/pod/container/extra",
			sharedNode: false,
			wantStatus: http.StatusForbidden,
		},
		// percent-encoded dot segments are decoded into req.URL.Path by the URL parser,
		// so they must be rejected exactly like literal ones
		{
			name:       "encoded traversal ending in an allowed suffix",
			path:       "/api/v1/nodes/node-1/proxy/configz/%2e%2e/healthz",
			sharedNode: true,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "uppercase encoded traversal to pods",
			path:       "/api/v1/nodes/node-1/proxy/configz/%2E%2E/pods",
			sharedNode: true,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "mixed literal and encoded dot segment",
			path:       "/api/v1/nodes/node-1/proxy/configz/.%2e/metrics",
			sharedNode: true,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "containerLogs with encoded traversal to pods",
			path:       "/api/v1/nodes/node-1/proxy/containerLogs/ns/pod/container/%2e%2e/%2e%2e/%2e%2e/%2e%2e/pods",
			sharedNode: true,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "containerLogs with encoded slashes and dots",
			path:       "/api/v1/nodes/node-1/proxy/containerLogs/ns/pod/container%2f%2e%2e%2f%2e%2e%2f%2e%2e%2f%2e%2e%2fpods",
			sharedNode: true,
			wantStatus: http.StatusBadRequest,
		},
		// double encoding decodes to a literal "%2e%2e" segment; it is not a dot segment,
		// but the path no longer exactly matches an allowed subpath
		{
			name:       "double-encoded traversal ending in an allowed suffix",
			path:       "/api/v1/nodes/node-1/proxy/configz/%252e%252e/healthz",
			sharedNode: true,
			wantStatus: http.StatusForbidden,
		},
		// an encoded slash right after /proxy decodes to an empty segment; with host node sync
		// off, unknown subpaths are forwarded, so these must be rejected before classification
		{
			name:       "encoded slash before pods on dedicated nodes",
			path:       "/api/v1/nodes/node-1/proxy/%2Fpods",
			sharedNode: false,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "encoded slash before stats summary on dedicated nodes",
			path:       "/api/v1/nodes/node-1/proxy/%2Fstats/summary",
			sharedNode: false,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "encoded slash before metrics cadvisor on dedicated nodes",
			path:       "/api/v1/nodes/node-1/proxy/%2Fmetrics/cadvisor",
			sharedNode: false,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "empty segment inside an allowed subpath on dedicated nodes",
			path:       "/api/v1/nodes/node-1/proxy/stats%2F%2Fsummary",
			sharedNode: false,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "encoded slash before pods",
			path:       "/api/v1/nodes/node-1/proxy/%2Fpods",
			sharedNode: true,
			wantStatus: http.StatusBadRequest,
		},
		// paths that only end in an allowed subpath must not be classified as that subpath
		{
			name:       "suffix-only healthz under kubelet logs",
			path:       "/api/v1/nodes/node-1/proxy/logs/x/healthz",
			sharedNode: true,
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "suffix-only pods",
			path:       "/api/v1/nodes/node-1/proxy/configz/pods",
			sharedNode: true,
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "suffix-only metrics",
			path:       "/api/v1/nodes/node-1/proxy/debug/metrics",
			sharedNode: true,
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "suffix-only stats",
			path:       "/api/v1/nodes/node-1/proxy/logs/stats/summary",
			sharedNode: true,
			wantStatus: http.StatusForbidden,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// the URL parser decodes the path the same way the vcluster's HTTP server does
			req := httptest.NewRequest(http.MethodGet, "http://vcluster.local"+tt.path, nil)
			w := httptest.NewRecorder()

			// a nil register context proves the request is rejected before any lookup or forwarding
			if enforceKubeletSubpathAllowlist(nil, s, w, req, tt.sharedNode) {
				t.Fatalf("expected %q to be rejected", tt.path)
			}
			if w.Code != tt.wantStatus {
				t.Fatalf("expected status %d for %q, got %d: %s", tt.wantStatus, tt.path, w.Code, w.Body.String())
			}
		})
	}
}

// With host node sync off the nodes are dedicated to the virtual cluster, so unknown subpaths are
// forwarded by design. Paths that only end in an allowed subpath, or hide one behind double
// encoding, are unknown subpaths: they must be forwarded as sent and must not be classified as an
// allowed subpath, so handleNodeRequest applies no pods, stats or metrics rewrite to them.
func TestEnforceKubeletSubpathAllowlistForwardsUnknownPathsOnDedicatedNodes(t *testing.T) {
	s := serializer.NewCodecFactory(scheme.Scheme)
	tests := []struct {
		name string
		path string
	}{
		{
			name: "suffix-only healthz under kubelet logs",
			path: "/api/v1/nodes/node-1/proxy/logs/x/healthz",
		},
		{
			name: "suffix-only pods",
			path: "/api/v1/nodes/node-1/proxy/configz/pods",
		},
		{
			name: "suffix-only metrics",
			path: "/api/v1/nodes/node-1/proxy/debug/metrics",
		},
		{
			name: "suffix-only stats",
			path: "/api/v1/nodes/node-1/proxy/logs/stats/summary",
		},
		{
			name: "double-encoded traversal ending in an allowed suffix",
			path: "/api/v1/nodes/node-1/proxy/configz/%252e%252e/healthz",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://vcluster.local"+tt.path, nil)
			w := httptest.NewRecorder()

			// unknown subpaths are forwarded without a lookup, so a nil register context is enough
			if !enforceKubeletSubpathAllowlist(nil, s, w, req, false) {
				t.Fatalf("expected %q to be forwarded on dedicated nodes, got %d: %s", tt.path, w.Code, w.Body.String())
			}
			if w.Body.Len() != 0 {
				t.Fatalf("expected no response to be written for %q, got: %s", tt.path, w.Body.String())
			}
			if got := req.URL.EscapedPath(); got != tt.path {
				t.Fatalf("expected %q to be forwarded as sent, got %q", tt.path, got)
			}
			if IsKubeletHealthz(req.URL.Path) || IsKubeletStats(req.URL.Path) || IsKubeletMetrics(req.URL.Path) || IsKubeletPods(req.URL.Path) {
				t.Fatalf("expected %q not to be classified as an allowed subpath", req.URL.Path)
			}
		})
	}
}

func TestEnforceKubeletSubpathAllowlistForwardsValidatedPath(t *testing.T) {
	s := serializer.NewCodecFactory(scheme.Scheme)
	tests := []struct {
		name     string
		path     string
		wantPath string
	}{
		{
			name:     "healthz",
			path:     "/api/v1/nodes/node-1/proxy/healthz",
			wantPath: "/api/v1/nodes/node-1/proxy/healthz",
		},
		{
			name:     "healthz with non-canonical encoding",
			path:     "/api/v1/nodes/node%2D1/proxy/healthz",
			wantPath: "/api/v1/nodes/node-1/proxy/healthz",
		},
		{
			name:     "pods with non-canonical encoding",
			path:     "/api/v1/nodes/node-1/proxy/%70ods",
			wantPath: "/api/v1/nodes/node-1/proxy/pods",
		},
		{
			name:     "stats summary",
			path:     "/api/v1/nodes/node-1/proxy/stats/summary",
			wantPath: "/api/v1/nodes/node-1/proxy/stats/summary",
		},
		{
			name:     "stats summary with non-canonical encoding",
			path:     "/api/v1/nodes/node-1/proxy/stats/%73ummary",
			wantPath: "/api/v1/nodes/node-1/proxy/stats/summary",
		},
		{
			name:     "metrics resource",
			path:     "/api/v1/nodes/node-1/proxy/metrics/resource",
			wantPath: "/api/v1/nodes/node-1/proxy/metrics/resource",
		},
		{
			name:     "metrics resource with non-canonical encoding",
			path:     "/api/v1/nodes/node-1/proxy/metrics/%72esource",
			wantPath: "/api/v1/nodes/node-1/proxy/metrics/resource",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://vcluster.local"+tt.path, nil)
			w := httptest.NewRecorder()

			// healthz, pods, stats and metrics are forwarded without a lookup, so a nil register context is enough
			if !enforceKubeletSubpathAllowlist(nil, s, w, req, true) {
				t.Fatalf("expected %q to be forwarded, got %d: %s", tt.path, w.Code, w.Body.String())
			}
			if req.URL.RawPath != "" {
				t.Fatalf("expected RawPath to be cleared for %q, got %q", tt.path, req.URL.RawPath)
			}
			if got := req.URL.EscapedPath(); got != tt.wantPath {
				t.Fatalf("expected forwarded path %q, got %q", tt.wantPath, got)
			}
		})
	}
}

func TestKubeletPathHelpers(t *testing.T) {
	tests := []struct {
		path        string
		wantHealthz bool
		wantStats   bool
		wantMetrics bool
		wantPods    bool
	}{
		// node proxy form, used by the node proxy filter
		{path: "/api/v1/nodes/node-1/proxy/healthz", wantHealthz: true},
		{path: "/api/v1/nodes/node-1/proxy/stats/summary", wantStats: true},
		{path: "/api/v1/nodes/node-1/proxy/metrics", wantMetrics: true},
		{path: "/api/v1/nodes/node-1/proxy/metrics/cadvisor", wantMetrics: true},
		{path: "/api/v1/nodes/node-1/proxy/metrics/probes", wantMetrics: true},
		{path: "/api/v1/nodes/node-1/proxy/metrics/resource", wantMetrics: true},
		{path: "/api/v1/nodes/node-1/proxy/metrics/resource/v1alpha1", wantMetrics: true},
		{path: "/api/v1/nodes/node-1/proxy/metrics/resource/v1beta1", wantMetrics: true},
		{path: "/api/v1/nodes/node-1/proxy/pods", wantPods: true},
		{path: "/api/v1/nodes/node-1/proxy/pods/", wantPods: true},
		{path: "/api/v1/nodes/node-1/proxy/runningpods", wantPods: true},
		{path: "/api/v1/nodes/node-1/proxy/logs/x/healthz"},
		{path: "/api/v1/nodes/node-1/proxy/logs/stats/summary"},
		{path: "/api/v1/nodes/node-1/proxy/debug/metrics"},
		{path: "/api/v1/nodes/node-1/proxy/configz/pods"},
		{path: "/api/v1/nodes/node-1/extra/proxy/healthz"},
		{path: "/api/v1/nodes/node-1/proxy"},
		// an empty node name is not a node proxy path; the kubelet authorizer calls these helpers
		// directly, so they must not classify it as an allowed subpath
		{path: "/api/v1/nodes//proxy/healthz"},
		{path: "/api/v1/nodes//proxy/stats/summary"},
		{path: "/api/v1/nodes//proxy/metrics/resource"},
		{path: "/api/v1/nodes//proxy/pods"},
		// kubelet-local form, used by the kubelet authorizer
		{path: "/healthz", wantHealthz: true},
		{path: "/stats/summary", wantStats: true},
		{path: "/metrics/probes", wantMetrics: true},
		{path: "/metrics/resource/v1alpha1", wantMetrics: true},
		{path: "/pods", wantPods: true},
		{path: "/logs/healthz"},
		{path: "/configz/pods"},
		{path: "/logs/stats/summary"},
		{path: "/debug/metrics"},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			if got := IsKubeletHealthz(tt.path); got != tt.wantHealthz {
				t.Errorf("IsKubeletHealthz(%q) = %v, want %v", tt.path, got, tt.wantHealthz)
			}
			if got := IsKubeletStats(tt.path); got != tt.wantStats {
				t.Errorf("IsKubeletStats(%q) = %v, want %v", tt.path, got, tt.wantStats)
			}
			if got := IsKubeletMetrics(tt.path); got != tt.wantMetrics {
				t.Errorf("IsKubeletMetrics(%q) = %v, want %v", tt.path, got, tt.wantMetrics)
			}
			if got := IsKubeletPods(tt.path); got != tt.wantPods {
				t.Errorf("IsKubeletPods(%q) = %v, want %v", tt.path, got, tt.wantPods)
			}
		})
	}
}

func TestHasEmptySegment(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{path: "/api/v1/nodes/node-1/proxy/pods", want: false},
		{path: "/api/v1/nodes/node-1/proxy/pods/", want: false},
		{path: "/api/v1/nodes/node-1/proxy//pods", want: true},
		{path: "/api/v1/nodes/node-1/proxy/stats//summary", want: true},
		{path: "/api/v1/nodes/node-1/proxy/pods//", want: true},
	}

	for _, tt := range tests {
		if got := hasEmptySegment(tt.path); got != tt.want {
			t.Fatalf("hasEmptySegment(%q) = %v, want %v", tt.path, got, tt.want)
		}
	}
}

func TestHasDotSegment(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{path: "/api/v1/nodes/node-1/proxy/pods", want: false},
		{path: "/api/v1/nodes/node-1/proxy/containerLogs/ns/pod/c..d", want: false},
		{path: "/api/v1/nodes/node-1/proxy/containerLogs/ns/pod/c/..", want: true},
		{path: "/api/v1/nodes/node-1/proxy/./pods", want: true},
	}

	for _, tt := range tests {
		if got := hasDotSegment(tt.path); got != tt.want {
			t.Fatalf("hasDotSegment(%q) = %v, want %v", tt.path, got, tt.want)
		}
	}
}

func (noopStoreBackend) List(context.Context) ([]*store.Mapping, error) {
	return []*store.Mapping{}, nil
}

func (noopStoreBackend) Watch(ctx context.Context) <-chan store.BackendWatchResponse {
	ch := make(chan store.BackendWatchResponse)
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch
}

func (noopStoreBackend) Save(context.Context, *store.Mapping) error {
	return nil
}

func (noopStoreBackend) Delete(context.Context, *store.Mapping) error {
	return nil
}

func newMetricsTestSyncContext(t *testing.T, hostNamespace string, virtualObjs, physicalObjs []runtime.Object) *synccontext.SyncContext {
	t.Helper()

	prevTranslator := translate.Default
	translate.Default = translate.NewSingleNamespaceTranslator(hostNamespace)
	t.Cleanup(func() {
		translate.Default = prevTranslator
	})

	pClient := testingutil.NewFakeClient(scheme.Scheme, physicalObjs...)
	vClient := testingutil.NewFakeClient(scheme.Scheme, virtualObjs...)
	vConfig := testingutil.NewFakeConfig()
	vConfig.HostNamespace = hostNamespace

	ctx := t.Context()
	registerCtx := &synccontext.RegisterContext{
		Context:                ctx,
		Config:                 vConfig,
		CurrentNamespace:       hostNamespace,
		CurrentNamespaceClient: pClient,
		VirtualManager:         testingutil.NewFakeManager(vClient),
		HostManager:            testingutil.NewFakeManager(pClient),
	}

	mappingsStore, err := store.NewStoreWithVerifyMapping(
		ctx,
		vClient,
		pClient,
		noopStoreBackend{},
		verify.NewVerifyMapping(registerCtx.ToSyncContext("verify-mapping")),
	)
	if err != nil {
		t.Fatalf("create mappings store: %v", err)
	}
	registerCtx.Mappings = mappings.NewMappingsRegistry(mappingsStore)

	for _, buildMapper := range []resources.BuildMapper{
		resources.CreatePodsMapper,
		resources.CreatePersistentVolumeClaimsMapper,
	} {
		m, err := buildMapper(registerCtx)
		if err != nil {
			t.Fatalf("create mapper: %v", err)
		}
		if err := registerCtx.Mappings.AddMapper(m); err != nil {
			t.Fatalf("add mapper: %v", err)
		}
		if err := m.Migrate(registerCtx, m); err != nil {
			t.Fatalf("migrate mapper: %v", err)
		}
	}

	return registerCtx.ToSyncContext("metrics-test")
}

func newTestMetric(value float64, labels ...[2]string) *dto.Metric {
	pairs := make([]*dto.LabelPair, 0, len(labels))
	for _, kv := range labels {
		name := kv[0]
		val := kv[1]
		pairs = append(pairs, &dto.LabelPair{
			Name:  &name,
			Value: &val,
		})
	}
	v := value
	return &dto.Metric{
		Label: pairs,
		Gauge: &dto.Gauge{Value: &v},
	}
}

func newTestMetricFamily(name string, metrics ...*dto.Metric) *dto.MetricFamily {
	familyName := name
	metricType := dto.MetricType_GAUGE
	return &dto.MetricFamily{
		Name:   &familyName,
		Type:   &metricType,
		Metric: metrics,
	}
}

func metricLabelsToMap(m *dto.Metric) map[string]string {
	out := make(map[string]string, len(m.Label))
	for _, l := range m.Label {
		out[l.GetName()] = l.GetValue()
	}
	return out
}

func TestMetricsRewrite(t *testing.T) {
	const hostNamespace = "vcluster-host-ns"

	otherVClusterPodName := translate.SingleNamespaceHostName("my-pod", "tenant-a", "other-vcluster")
	otherVClusterPVCName := translate.SingleNamespaceHostName("my-pvc", "tenant-a", "other-vcluster")

	virtualObjs := []runtime.Object{
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "my-pod", Namespace: "tenant-a"}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "my-pvc", Namespace: "tenant-a"}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "other-pvc", Namespace: "tenant-b"}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "same-ns-pod", Namespace: hostNamespace}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "same-ns-pvc", Namespace: hostNamespace}},
	}
	physicalObjs := []runtime.Object{
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "foreign-pod", Namespace: hostNamespace}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "other-ns-pod", Namespace: "kube-system"}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{
			Name:      otherVClusterPodName,
			Namespace: hostNamespace,
			Labels:    map[string]string{translate.MarkerLabel: "other-vcluster"},
		}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "foreign-pvc", Namespace: hostNamespace}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "other-ns-pvc", Namespace: "other-host-ns"}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
			Name:      otherVClusterPVCName,
			Namespace: hostNamespace,
			Labels:    map[string]string{translate.MarkerLabel: "other-vcluster"},
		}},
	}

	syncCtx := newMetricsTestSyncContext(t, hostNamespace, virtualObjs, physicalObjs)

	hostPodA := translate.Default.HostName(nil, "my-pod", "tenant-a")
	hostPVCA := translate.Default.HostName(nil, "my-pvc", "tenant-a")
	hostPVCB := translate.Default.HostName(nil, "other-pvc", "tenant-b")
	hostPodSameNS := translate.Default.HostName(nil, "same-ns-pod", hostNamespace)
	hostPVCSameNS := translate.Default.HostName(nil, "same-ns-pvc", hostNamespace)

	tests := []struct {
		name       string
		familyName string
		labels     [][2]string
		wantKept   bool
		wantLabels map[string]string
	}{
		{
			name:       "pod and pvc in single-namespace mode pod before pvc",
			familyName: "custom_pod_volume_bytes",
			labels: [][2]string{
				{"pod", hostPodA.Name},
				{"persistentvolumeclaim", hostPVCA.Name},
				{"namespace", hostNamespace},
				{"container", "app"},
			},
			wantKept: true,
			wantLabels: map[string]string{
				"pod":                   "my-pod",
				"persistentvolumeclaim": "my-pvc",
				"namespace":             "tenant-a",
				"container":             "app",
			},
		},
		{
			name:       "pod and pvc in single-namespace mode pvc before pod",
			familyName: "custom_pod_volume_bytes",
			labels: [][2]string{
				{"persistentvolumeclaim", hostPVCA.Name},
				{"namespace", hostNamespace},
				{"pod", hostPodA.Name},
				{"container", "app"},
			},
			wantKept: true,
			wantLabels: map[string]string{
				"pod":                   "my-pod",
				"persistentvolumeclaim": "my-pvc",
				"namespace":             "tenant-a",
				"container":             "app",
			},
		},
		{
			name:       "pod and pvc when host namespace equals virtual namespace",
			familyName: "custom_pod_volume_bytes",
			labels: [][2]string{
				{"pod", hostPodSameNS.Name},
				{"persistentvolumeclaim", hostPVCSameNS.Name},
				{"namespace", hostNamespace},
			},
			wantKept: true,
			wantLabels: map[string]string{
				"pod":                   "same-ns-pod",
				"persistentvolumeclaim": "same-ns-pvc",
				"namespace":             hostNamespace,
			},
		},
		{
			name:       "pod-only virtual cluster pod retained",
			familyName: "container_cpu_usage_seconds_total",
			labels: [][2]string{
				{"pod", hostPodA.Name},
				{"namespace", hostNamespace},
				{"container", "app"},
			},
			wantKept: true,
			wantLabels: map[string]string{
				"pod":       "my-pod",
				"namespace": "tenant-a",
				"container": "app",
			},
		},
		{
			name:       "pod-only foreign host pod in same host namespace dropped",
			familyName: "container_cpu_usage_seconds_total",
			labels: [][2]string{
				{"pod", "foreign-pod"},
				{"namespace", hostNamespace},
			},
			wantKept: false,
		},
		{
			name:       "pod-only foreign host pod in another host namespace dropped",
			familyName: "container_cpu_usage_seconds_total",
			labels: [][2]string{
				{"pod", "other-ns-pod"},
				{"namespace", "kube-system"},
			},
			wantKept: false,
		},
		{
			name:       "co-located foreign vcluster pod and pvc in same host namespace dropped",
			familyName: "custom_pod_volume_bytes",
			labels: [][2]string{
				{"pod", otherVClusterPodName},
				{"persistentvolumeclaim", otherVClusterPVCName},
				{"namespace", hostNamespace},
			},
			wantKept: false,
		},
		{
			name:       "pvc-only virtual cluster pvc retained",
			familyName: "kubelet_volume_stats_capacity_bytes",
			labels: [][2]string{
				{"persistentvolumeclaim", hostPVCA.Name},
				{"namespace", hostNamespace},
			},
			wantKept: true,
			wantLabels: map[string]string{
				"persistentvolumeclaim": "my-pvc",
				"namespace":             "tenant-a",
			},
		},
		{
			name:       "pvc-only foreign host pvc in same host namespace dropped",
			familyName: "kubelet_volume_stats_capacity_bytes",
			labels: [][2]string{
				{"persistentvolumeclaim", "foreign-pvc"},
				{"namespace", hostNamespace},
			},
			wantKept: false,
		},
		{
			name:       "pvc-only foreign host pvc in another host namespace dropped",
			familyName: "kubelet_volume_stats_capacity_bytes",
			labels: [][2]string{
				{"persistentvolumeclaim", "other-ns-pvc"},
				{"namespace", "other-host-ns"},
			},
			wantKept: false,
		},
		{
			name:       "tenant pod with foreign host pvc dropped",
			familyName: "custom_pod_volume_bytes",
			labels: [][2]string{
				{"pod", hostPodA.Name},
				{"persistentvolumeclaim", "foreign-pvc"},
				{"namespace", hostNamespace},
			},
			wantKept: false,
		},
		{
			name:       "foreign host pod with tenant pvc dropped",
			familyName: "custom_pod_volume_bytes",
			labels: [][2]string{
				{"pod", "foreign-pod"},
				{"persistentvolumeclaim", hostPVCA.Name},
				{"namespace", hostNamespace},
			},
			wantKept: false,
		},
		{
			name:       "tenant pod in tenant-a with tenant pvc in tenant-b dropped",
			familyName: "custom_pod_volume_bytes",
			labels: [][2]string{
				{"pod", hostPodA.Name},
				{"persistentvolumeclaim", hostPVCB.Name},
				{"namespace", hostNamespace},
			},
			wantKept: false,
		},
		{
			name:       "same-ns pod with tenant-b pvc dropped by cross-namespace guard",
			familyName: "custom_pod_volume_bytes",
			labels: [][2]string{
				{"pod", hostPodSameNS.Name},
				{"persistentvolumeclaim", hostPVCB.Name},
				{"namespace", hostNamespace},
			},
			wantKept: false,
		},
		{
			name:       "pod and pvc missing namespace label dropped",
			familyName: "custom_pod_volume_bytes",
			labels: [][2]string{
				{"pod", hostPodA.Name},
				{"persistentvolumeclaim", hostPVCA.Name},
			},
			wantKept: false,
		},
		{
			name:       "pod-only metric with explicit empty pvc label keeps empty pvc label",
			familyName: "container_cpu_usage_seconds_total",
			labels: [][2]string{
				{"pod", hostPodA.Name},
				{"persistentvolumeclaim", ""},
				{"namespace", hostNamespace},
			},
			wantKept: true,
			wantLabels: map[string]string{
				"pod":                   "my-pod",
				"persistentvolumeclaim": "",
				"namespace":             "tenant-a",
			},
		},
		{
			name:       "pvc-only metric with explicit empty pod label keeps empty pod label",
			familyName: "kubelet_volume_stats_capacity_bytes",
			labels: [][2]string{
				{"pod", ""},
				{"persistentvolumeclaim", hostPVCA.Name},
				{"namespace", hostNamespace},
			},
			wantKept: true,
			wantLabels: map[string]string{
				"pod":                   "",
				"persistentvolumeclaim": "my-pvc",
				"namespace":             "tenant-a",
			},
		},
		{
			name:       "pod- and pvc-independent metric preserved unchanged",
			familyName: "process_cpu_seconds_total",
			labels: [][2]string{
				{"mode", "user"},
			},
			wantKept: true,
			wantLabels: map[string]string{
				"mode": "user",
			},
		},
		{
			name:       "system cgroup metric with empty pod and namespace labels preserved unchanged",
			familyName: "container_cpu_usage_seconds_total",
			labels: [][2]string{
				{"id", "/"},
				{"namespace", ""},
				{"pod", ""},
			},
			wantKept: true,
			wantLabels: map[string]string{
				"id":        "/",
				"namespace": "",
				"pod":       "",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			families := []*dto.MetricFamily{
				newTestMetricFamily(tt.familyName, newTestMetric(42, tt.labels...)),
			}

			got, err := MetricsRewrite(syncCtx, families)
			if err != nil {
				t.Fatalf("MetricsRewrite returned unexpected error: %v", err)
			}

			if !tt.wantKept {
				if len(got) != 0 {
					t.Fatalf("expected metric family to be dropped, got %d families: %+v", len(got), got)
				}
				return
			}

			if len(got) != 1 {
				t.Fatalf("expected 1 metric family, got %d", len(got))
			}
			if len(got[0].Metric) != 1 {
				t.Fatalf("expected 1 metric in family %q, got %d", tt.familyName, len(got[0].Metric))
			}
			gotLabels := metricLabelsToMap(got[0].Metric[0])
			if !reflect.DeepEqual(gotLabels, tt.wantLabels) {
				t.Fatalf("expected labels %v, got %v", tt.wantLabels, gotLabels)
			}
		})
	}
}

func TestMetricsRewritePrunesEmptyFamilies(t *testing.T) {
	const hostNamespace = "vcluster-host-ns"

	virtualObjs := []runtime.Object{
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "my-pod", Namespace: "tenant-a"}},
	}
	syncCtx := newMetricsTestSyncContext(t, hostNamespace, virtualObjs, nil)
	hostPod := translate.Default.HostName(nil, "my-pod", "tenant-a")

	families := []*dto.MetricFamily{
		newTestMetricFamily(
			"foreign_only_family",
			newTestMetric(1, [2]string{"pod", "foreign-pod-1"}, [2]string{"namespace", hostNamespace}),
			newTestMetric(2, [2]string{"pod", "foreign-pod-2"}, [2]string{"namespace", "kube-system"}),
		),
		newTestMetricFamily(
			"mixed_family",
			newTestMetric(3, [2]string{"pod", "foreign-pod-1"}, [2]string{"namespace", hostNamespace}),
			newTestMetric(4, [2]string{"pod", hostPod.Name}, [2]string{"namespace", hostNamespace}),
		),
	}

	got, err := MetricsRewrite(syncCtx, families)
	if err != nil {
		t.Fatalf("MetricsRewrite returned unexpected error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 surviving family after pruning, got %d", len(got))
	}
	if got[0].GetName() != "mixed_family" {
		t.Fatalf("expected surviving family %q, got %q", "mixed_family", got[0].GetName())
	}
	if len(got[0].Metric) != 1 {
		t.Fatalf("expected 1 metric in mixed_family, got %d", len(got[0].Metric))
	}
	wantLabels := map[string]string{
		"pod":       "my-pod",
		"namespace": "tenant-a",
	}
	if gotLabels := metricLabelsToMap(got[0].Metric[0]); !reflect.DeepEqual(gotLabels, wantLabels) {
		t.Fatalf("expected labels %v, got %v", wantLabels, gotLabels)
	}
}

func TestMetricsRewriteLabelPointerIsolation(t *testing.T) {
	const hostNamespace = "vcluster-host-ns"

	virtualObjs := []runtime.Object{
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "pod-a", Namespace: "tenant-a"}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "pvc-a", Namespace: "tenant-a"}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "pod-b", Namespace: "tenant-b"}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "pvc-b", Namespace: "tenant-b"}},
	}
	syncCtx := newMetricsTestSyncContext(t, hostNamespace, virtualObjs, nil)

	hostPodA := translate.Default.HostName(nil, "pod-a", "tenant-a")
	hostPVCA := translate.Default.HostName(nil, "pvc-a", "tenant-a")
	hostPodB := translate.Default.HostName(nil, "pod-b", "tenant-b")
	hostPVCB := translate.Default.HostName(nil, "pvc-b", "tenant-b")

	families := []*dto.MetricFamily{
		newTestMetricFamily(
			"custom_pod_volume_bytes",
			newTestMetric(
				10,
				[2]string{"pod", hostPodA.Name},
				[2]string{"persistentvolumeclaim", hostPVCA.Name},
				[2]string{"namespace", hostNamespace},
			),
			newTestMetric(
				20,
				[2]string{"pod", hostPodB.Name},
				[2]string{"persistentvolumeclaim", hostPVCB.Name},
				[2]string{"namespace", hostNamespace},
			),
		),
	}

	got, err := MetricsRewrite(syncCtx, families)
	if err != nil {
		t.Fatalf("MetricsRewrite returned unexpected error: %v", err)
	}
	if len(got) != 1 || len(got[0].Metric) != 2 {
		t.Fatalf("expected 1 family with 2 metrics, got %+v", got)
	}

	m0, m1 := got[0].Metric[0], got[0].Metric[1]
	want0 := map[string]string{"pod": "pod-a", "persistentvolumeclaim": "pvc-a", "namespace": "tenant-a"}
	want1 := map[string]string{"pod": "pod-b", "persistentvolumeclaim": "pvc-b", "namespace": "tenant-b"}
	if got0 := metricLabelsToMap(m0); !reflect.DeepEqual(got0, want0) {
		t.Fatalf("metric 0 labels = %v, want %v", got0, want0)
	}
	if got1 := metricLabelsToMap(m1); !reflect.DeepEqual(got1, want1) {
		t.Fatalf("metric 1 labels = %v, want %v", got1, want1)
	}

	ptrs0 := make(map[string]*string, len(m0.Label))
	for _, l := range m0.Label {
		ptrs0[l.GetName()] = l.Value
	}
	for _, l := range m1.Label {
		if ptrs0[l.GetName()] == l.Value {
			t.Fatalf("label %q shares Value pointer between metrics in same family", l.GetName())
		}
	}
}

func TestMetricsDecode(t *testing.T) {
	t.Run("nil and empty input return empty sorted slice", func(t *testing.T) {
		for _, in := range [][]byte{nil, {}} {
			got, err := MetricsDecode(in)
			if err != nil {
				t.Fatalf("MetricsDecode(%v) unexpected error: %v", in, err)
			}
			if len(got) != 0 {
				t.Fatalf("MetricsDecode(%v) returned %d families, want 0", in, len(got))
			}
		}
	})

	t.Run("sorts decoded families alphabetically without mutating input", func(t *testing.T) {
		raw := []byte("z_metric 2\na_metric 1\n")
		orig := append([]byte(nil), raw...)

		got, err := MetricsDecode(raw)
		if err != nil {
			t.Fatalf("MetricsDecode failed: %v", err)
		}
		if len(got) != 2 || got[0].GetName() != "a_metric" || got[1].GetName() != "z_metric" {
			t.Fatalf("unexpected decoded families: %+v", got)
		}
		if !bytes.Equal(raw, orig) {
			t.Fatalf("MetricsDecode mutated input slice")
		}
	})

	t.Run("returns error on invalid prometheus text", func(t *testing.T) {
		_, err := MetricsDecode([]byte("not_a_valid_metric{unterminated=\"x\" 1\n"))
		if err == nil {
			t.Fatal("expected error for malformed Prometheus text, got nil")
		}
	})
}

func TestRewritePrometheusMetricsRoundTrip(t *testing.T) {
	const hostNamespace = "vcluster-host-ns"

	virtualObjs := []runtime.Object{
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "my-pod", Namespace: "tenant-a"}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "my-pvc", Namespace: "tenant-a"}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "other-pvc", Namespace: "tenant-b"}},
	}
	syncCtx := newMetricsTestSyncContext(t, hostNamespace, virtualObjs, nil)

	hostPodA := translate.Default.HostName(nil, "my-pod", "tenant-a")
	hostPVCA := translate.Default.HostName(nil, "my-pvc", "tenant-a")
	hostPVCB := translate.Default.HostName(nil, "other-pvc", "tenant-b")

	input := fmt.Sprintf(`# HELP container_cpu_usage_seconds_total Cumulative cpu time consumed.
# TYPE container_cpu_usage_seconds_total counter
container_cpu_usage_seconds_total{container="app",namespace="%s",pod="%s"} 12.5
container_cpu_usage_seconds_total{container="app",namespace="%s",pod="foreign-host-pod"} 99.1
# HELP custom_pod_volume_bytes Bytes used by a pod volume.
# TYPE custom_pod_volume_bytes gauge
custom_pod_volume_bytes{container="app",namespace="%s",persistentvolumeclaim="%s",pod="%s"} 524288
custom_pod_volume_bytes{container="app",namespace="%s",persistentvolumeclaim="%s",pod="%s"} 65536
custom_pod_volume_bytes{container="app",namespace="%s",persistentvolumeclaim="foreign-host-pvc",pod="%s"} 131072
# HELP foreign_only_pvc_bytes Bytes used by foreign PVCs.
# TYPE foreign_only_pvc_bytes gauge
foreign_only_pvc_bytes{namespace="other-host-ns",persistentvolumeclaim="foreign-only-pvc"} 1024
# HELP kubelet_volume_stats_capacity_bytes Capacity in bytes of the volume.
# TYPE kubelet_volume_stats_capacity_bytes gauge
kubelet_volume_stats_capacity_bytes{namespace="%s",persistentvolumeclaim="%s"} 1073741824
kubelet_volume_stats_capacity_bytes{namespace="%s",persistentvolumeclaim="foreign-host-pvc"} 2147483648
# HELP process_cpu_seconds_total Total user and system CPU time spent in seconds.
# TYPE process_cpu_seconds_total counter
process_cpu_seconds_total 45.25
`,
		hostNamespace, hostPodA.Name,
		hostNamespace,
		hostNamespace, hostPVCA.Name, hostPodA.Name,
		hostNamespace, hostPVCB.Name, hostPodA.Name,
		hostNamespace, hostPodA.Name,
		hostNamespace, hostPVCA.Name,
		hostNamespace,
	)

	req := httptest.NewRequest(http.MethodGet, "http://vcluster.local/api/v1/nodes/node-1/proxy/metrics", nil)
	req.Header.Set("Accept", "text/plain; version=0.0.4")

	encoded, err := rewritePrometheusMetrics(syncCtx, req, []byte(input))
	if err != nil {
		t.Fatalf("rewritePrometheusMetrics failed: %v", err)
	}

	output := string(encoded)
	for _, forbidden := range []string{
		"foreign-host-pod",
		"foreign-host-pvc",
		"foreign-only-pvc",
		"foreign_only_pvc_bytes",
		"other-pvc",
		hostNamespace,
		hostPodA.Name,
		hostPVCA.Name,
		hostPVCB.Name,
	} {
		if strings.Contains(output, forbidden) {
			t.Fatalf("output unexpectedly contains %q:\n%s", forbidden, output)
		}
	}

	decoded, err := MetricsDecode(encoded)
	if err != nil {
		t.Fatalf("MetricsDecode on rewritten output failed: %v", err)
	}

	wantFamilies := map[string]map[string]string{
		"container_cpu_usage_seconds_total": {
			"container": "app",
			"namespace": "tenant-a",
			"pod":       "my-pod",
		},
		"custom_pod_volume_bytes": {
			"container":             "app",
			"namespace":             "tenant-a",
			"persistentvolumeclaim": "my-pvc",
			"pod":                   "my-pod",
		},
		"kubelet_volume_stats_capacity_bytes": {
			"namespace":             "tenant-a",
			"persistentvolumeclaim": "my-pvc",
		},
		"process_cpu_seconds_total": {},
	}

	if len(decoded) != len(wantFamilies) {
		t.Fatalf("expected %d surviving metric families, got %d:\n%s", len(wantFamilies), len(decoded), output)
	}

	for _, fam := range decoded {
		wantLabels, ok := wantFamilies[fam.GetName()]
		if !ok {
			t.Fatalf("unexpected surviving metric family %q", fam.GetName())
		}
		if len(fam.Metric) != 1 {
			t.Fatalf("expected 1 metric in family %q, got %d", fam.GetName(), len(fam.Metric))
		}
		if gotLabels := metricLabelsToMap(fam.Metric[0]); !reflect.DeepEqual(gotLabels, wantLabels) {
			t.Fatalf("family %q: expected labels %v, got %v", fam.GetName(), wantLabels, gotLabels)
		}
	}
}

func TestExecuteRequest(t *testing.T) {
	t.Run("decompresses valid gzip response and removes Content-Encoding", func(t *testing.T) {
		const payload = "process_cpu_seconds_total 12.34\n"

		var compressed bytes.Buffer
		gz := gzip.NewWriter(&compressed)
		if _, err := gz.Write([]byte(payload)); err != nil {
			t.Fatalf("gzip write failed: %v", err)
		}
		if err := gz.Close(); err != nil {
			t.Fatalf("gzip close failed: %v", err)
		}

		upstream := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Type", "text/plain; version=0.0.4")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(compressed.Bytes())
		})

		req := httptest.NewRequest(http.MethodGet, "http://vcluster.local/metrics", nil)
		code, header, body, err := ExecuteRequest(req, upstream)
		if err != nil {
			t.Fatalf("ExecuteRequest failed: %v", err)
		}
		if code != http.StatusOK {
			t.Fatalf("expected status %d, got %d", http.StatusOK, code)
		}
		if got := header.Get("Content-Encoding"); got != "" {
			t.Fatalf("expected Content-Encoding header to be removed, got %q", got)
		}
		if got := header.Get("Content-Type"); got != "text/plain; version=0.0.4" {
			t.Fatalf("expected Content-Type preserved, got %q", got)
		}
		if string(body) != payload {
			t.Fatalf("expected body %q, got %q", payload, string(body))
		}
	})

	t.Run("returns error on invalid gzip header", func(t *testing.T) {
		upstream := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("not-a-gzip-stream"))
		})

		req := httptest.NewRequest(http.MethodGet, "http://vcluster.local/metrics", nil)
		_, _, _, err := ExecuteRequest(req, upstream)
		if err == nil {
			t.Fatal("expected error for invalid gzip header, got nil")
		}
	})

	t.Run("returns error on truncated gzip payload", func(t *testing.T) {
		var compressed bytes.Buffer
		gz := gzip.NewWriter(&compressed)
		if _, err := gz.Write([]byte(strings.Repeat("metric_value 1\n", 16))); err != nil {
			t.Fatalf("gzip write failed: %v", err)
		}
		if err := gz.Close(); err != nil {
			t.Fatalf("gzip close failed: %v", err)
		}
		truncated := compressed.Bytes()[:len(compressed.Bytes())-6]

		upstream := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(truncated)
		})

		req := httptest.NewRequest(http.MethodGet, "http://vcluster.local/metrics", nil)
		_, _, _, err := ExecuteRequest(req, upstream)
		if err == nil {
			t.Fatal("expected error for truncated gzip payload, got nil")
		}
	})

	t.Run("returns plain uncompressed response unchanged", func(t *testing.T) {
		const payload = "process_cpu_seconds_total 56.78\n"

		upstream := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; version=0.0.4")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(payload))
		})

		req := httptest.NewRequest(http.MethodGet, "http://vcluster.local/metrics", nil)
		code, header, body, err := ExecuteRequest(req, upstream)
		if err != nil {
			t.Fatalf("ExecuteRequest failed: %v", err)
		}
		if code != http.StatusCreated {
			t.Fatalf("expected status %d, got %d", http.StatusCreated, code)
		}
		if got := header.Get("Content-Type"); got != "text/plain; version=0.0.4" {
			t.Fatalf("expected Content-Type preserved, got %q", got)
		}
		if string(body) != payload {
			t.Fatalf("expected body %q, got %q", payload, string(body))
		}
	})
}

func buildBenchmarkMetricsPayload(targetBytes int) []byte {
	var buf bytes.Buffer
	buf.Grow(targetBytes + 1024)

	buf.WriteString("# HELP container_cpu_usage_seconds_total Cumulative cpu time consumed.\n")
	buf.WriteString("# TYPE container_cpu_usage_seconds_total counter\n")
	for i := 0; buf.Len() < targetBytes/2; i++ {
		fmt.Fprintf(
			&buf,
			"container_cpu_usage_seconds_total{container=\"app\",image=\"registry.k8s.io/pause:3.9\",namespace=\"vcluster-host-ns\",pod=\"app-%04d-x-tenant-a-x-vcluster\"} %d.5\n",
			i, i,
		)
	}

	buf.WriteString("# HELP kubelet_volume_stats_used_bytes Used bytes of the volume.\n")
	buf.WriteString("# TYPE kubelet_volume_stats_used_bytes gauge\n")
	for i := 0; buf.Len() < targetBytes; i++ {
		fmt.Fprintf(
			&buf,
			"kubelet_volume_stats_used_bytes{namespace=\"vcluster-host-ns\",persistentvolumeclaim=\"data-%04d-x-tenant-a-x-vcluster\"} %d\n",
			i, (i+1)*4096,
		)
	}

	buf.WriteString("# HELP process_cpu_seconds_total Total user and system CPU time spent in seconds.\n")
	buf.WriteString("# TYPE process_cpu_seconds_total counter\n")
	buf.WriteString("process_cpu_seconds_total 123.45\n")

	return buf.Bytes()
}

func BenchmarkMetricsDecode(b *testing.B) {
	data := buildBenchmarkMetricsPayload(256 * 1024)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		families, err := MetricsDecode(data)
		if err != nil {
			b.Fatal(err)
		}
		benchmarkMetricsDecodeSink = families
	}
}
