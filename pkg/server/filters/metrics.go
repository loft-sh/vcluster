package filters

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/loft-sh/vcluster/pkg/constants"
	"github.com/loft-sh/vcluster/pkg/mappings"
	"github.com/loft-sh/vcluster/pkg/mappings/generic"
	"github.com/loft-sh/vcluster/pkg/scheme"
	"github.com/loft-sh/vcluster/pkg/server/handler"
	"github.com/loft-sh/vcluster/pkg/syncer/synccontext"
	requestpkg "github.com/loft-sh/vcluster/pkg/util/request"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/audit"
	"k8s.io/apiserver/pkg/endpoints/handlers/negotiation"
	"k8s.io/apiserver/pkg/endpoints/handlers/responsewriters"
	"k8s.io/apiserver/pkg/endpoints/metrics"
	"k8s.io/apiserver/pkg/endpoints/request"
	apirest "k8s.io/apiserver/pkg/registry/rest"
	statsv1alpha1 "k8s.io/kubelet/pkg/apis/stats/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
)

func WithMetricsProxy(h http.Handler, registerCtx *synccontext.RegisterContext) http.Handler {
	s := serializer.NewCodecFactory(scheme.Scheme)
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		info, ok := request.RequestInfoFrom(req.Context())
		if !ok {
			requestpkg.FailWithStatus(w, req, http.StatusInternalServerError, fmt.Errorf("request info is missing"))
			return
		}

		if isNodesProxy(info) {
			// rewrite node port if there is one
			splitted := strings.Split(req.URL.Path, "/")
			if len(splitted) < 5 {
				responsewriters.ErrorNegotiated(kerrors.NewBadRequest("unexpected url"), s, corev1.SchemeGroupVersion, w, req)
				return
			}

			// make sure we keep the prefix and suffix
			targetNode := splitted[4]
			splittedName := strings.Split(targetNode, ":")
			if len(splittedName) == 2 || len(splittedName) == 3 {
				port := splittedName[1]
				if len(splittedName) == 3 {
					port = splittedName[2]
				}

				// delete port if it is the default one
				if port == strconv.Itoa(int(constants.KubeletPort)) {
					if len(splittedName) == 2 {
						targetNode = splittedName[0]
					} else {
						targetNode = splittedName[0] + ":" + splittedName[1] + ":"
					}
				}
			}

			// exchange node name
			splitted[4] = targetNode
			req.URL.Path = strings.Join(splitted, "/")

			// allowlist: only permitted kubelet subpaths are forwarded
			if !enforceKubeletSubpathAllowlist(registerCtx, s, w, req, registerCtx.Config.Sync.FromHost.Nodes.Enabled) {
				return
			}

			// execute the request
			_, err := handleNodeRequest(registerCtx, w, req)
			if err != nil {
				responsewriters.ErrorNegotiated(err, s, corev1.SchemeGroupVersion, w, req)
				return
			}
			return
		}

		h.ServeHTTP(w, req)
	})
}

func rewritePrometheusMetrics(ctx *synccontext.SyncContext, req *http.Request, respHeader http.Header, data []byte) ([]byte, error) {
	metricsFamilies, err := MetricsDecodeWithHeader(data, respHeader)
	if err != nil {
		return nil, err
	}

	metricsFamilies, err = MetricsRewrite(ctx, metricsFamilies)
	if err != nil {
		return nil, err
	}

	return MetricsEncode(metricsFamilies, expfmt.Negotiate(req.Header))
}

// enforceKubeletSubpathAllowlist checks req.URL.Path against the permitted kubelet subpaths.
// Returns false (response already written) when the path is blocked or handled by streaming.
// Returns true when the caller should proceed to call handleNodeRequest.
// Must be called after req.URL.Path has been rewritten to the full /api/v1/nodes/{node}/proxy/... form.
func enforceKubeletSubpathAllowlist(
	registerCtx *synccontext.RegisterContext,
	s serializer.CodecFactory,
	w http.ResponseWriter,
	req *http.Request,
	sharedNodes bool,
) bool {
	reqPath := req.URL.Path

	// checks and reject dot segments before classifying the path
	if hasDotSegment(reqPath) {
		responsewriters.ErrorNegotiated(
			kerrors.NewBadRequest("proxy path must not contain '.' or '..' segments"),
			s, corev1.SchemeGroupVersion, w, req,
		)
		return false
	}

	// reject empty segments before classifying the path: "/proxy/%2Fpods" decodes to "//pods"
	if hasEmptySegment(reqPath) {
		responsewriters.ErrorNegotiated(
			kerrors.NewBadRequest("proxy path must not contain empty segments"),
			s, corev1.SchemeGroupVersion, w, req,
		)
		return false
	}

	switch {
	case IsKubeletHealthz(reqPath):
		// allowed — health check, no tenant data, forward as-is in all modes
		// drop the client-supplied encoding so the proxied URL is built from the validated path
		req.URL.RawPath = ""
		return true

	case IsKubeletMetrics(reqPath), IsKubeletStats(reqPath), IsKubeletPods(reqPath):
		// allowed — response is filtered tenant-scoped inside handleNodeRequest
		// drop the client-supplied encoding so the proxied URL is built from the validated path
		req.URL.RawPath = ""
		return true

	case IsKubeletContainerLogs(reqPath):
		// allowed — but validate pod and container ownership before forwarding
		// path format: /api/v1/nodes/{node}/proxy/containerLogs/{namespace}/{pod}/{container}
		// anything before or after that exact form is rejected, so no unvalidated segments
		// are ever forwarded with the host credential
		prefix, vNamespace, vPodName, vContainer, ok := parseKubeletContainerLogsPath(reqPath)
		allowed := false
		if ok {
			syncCtx := registerCtx.ToSyncContext("container-logs-auth")
			nsm, find := generic.VirtualToHostFromStore(
				syncCtx,
				types.NamespacedName{
					Name:      vPodName,
					Namespace: vNamespace,
				},
				mappings.Pods(),
			)
			if find {
				// verify the requested container exists in the virtual pod so injected
				// host-only sidecars (not present in the virtual spec) cannot be read
				vPodObj := &corev1.Pod{}
				getErr := syncCtx.VirtualClient.Get(
					syncCtx,
					types.NamespacedName{Name: vPodName, Namespace: vNamespace},
					vPodObj,
				)
				if getErr != nil && !kerrors.IsNotFound(getErr) {
					// transient API server error — do not conflate with an auth denial
					responsewriters.ErrorNegotiated(getErr, s, corev1.SchemeGroupVersion, w, req)
					return false
				}
				if getErr == nil {
					for _, c := range vPodObj.Spec.Containers {
						if c.Name == vContainer {
							allowed = true
							break
						}
					}
					for _, c := range vPodObj.Spec.InitContainers {
						if c.Name == vContainer {
							allowed = true
							break
						}
					}
					for _, c := range vPodObj.Spec.EphemeralContainers {
						if c.Name == vContainer {
							allowed = true
							break
						}
					}
				}
				if allowed {
					// rewrite virtual -> host coordinates so the kubelet receives the physical pod name/namespace
					hostPath := prefix + kubeletContainerLogsSegment + nsm.Namespace + "/" + nsm.Name + "/" + vContainer
					// re-check the rewritten path so only the exact containerLogs form is forwarded
					if _, _, _, _, stillOK := parseKubeletContainerLogsPath(hostPath); stillOK && path.Clean(hostPath) == hostPath {
						req.URL.Path = hostPath
						// drop the client-supplied encoding so the proxied URL is built from the validated path
						req.URL.RawPath = ""
					} else {
						allowed = false
					}
				}
			}
		}
		if !allowed {
			responsewriters.ErrorNegotiated(
				kerrors.NewForbidden(corev1.Resource("nodes"), "",
					fmt.Errorf("access denied: pod does not belong to this virtual cluster")),
				s, corev1.SchemeGroupVersion, w, req,
			)
			return false
		}
		// stream directly — bypasses httptest.NewRecorder buffering so kubectl logs -f works
		if err := streamNodeRequest(registerCtx, w, req); err != nil {
			responsewriters.ErrorNegotiated(err, s, corev1.SchemeGroupVersion, w, req)
		}
		return false

	default:
		if sharedNodes {
			// shared host nodes: block unknown subpaths to prevent cross-tenant data exposure
			responsewriters.ErrorNegotiated(
				kerrors.NewForbidden(corev1.Resource("nodes"), "",
					fmt.Errorf("proxy subpath not permitted in shared mode")),
				s, corev1.SchemeGroupVersion, w, req,
			)
			return false
		}
		// dedicated/virtual nodes: forward unknown subpaths
		return true
	}
}

// streamNodeRequest proxies req directly to the host API server, writing to the ResponseWriter without buffering.
// Use this for streaming responses (e.g. containerLogs) where ExecuteRequest/httptest.NewRecorder
// would buffer the entire body and break kubectl logs -f.
func streamNodeRequest(ctx *synccontext.RegisterContext, w http.ResponseWriter, req *http.Request) error {
	req.Header.Del("Authorization")
	h, err := handler.Handler("", ctx.HostManager.GetConfig(), nil)
	if err != nil {
		return err
	}
	h.ServeHTTP(w, req)
	return nil
}

func handleNodeRequest(ctx *synccontext.RegisterContext, w http.ResponseWriter, req *http.Request) (bool, error) {
	// authorization was done here already so we will just go forward with the rewrite
	req.Header.Del("Authorization")
	h, err := handler.Handler("", ctx.HostManager.GetConfig(), nil)
	if err != nil {
		return false, err
	}

	code, header, data, err := ExecuteRequest(req, h)
	if err != nil {
		return false, err
	} else if code != http.StatusOK {
		WriteWithHeader(w, code, header, data)
		return false, nil
	}

	// now rewrite the metrics
	newData := data
	if IsKubeletMetrics(req.URL.Path) {
		newData, err = rewritePrometheusMetrics(ctx.ToSyncContext("node-request"), req, header, data)
		if err != nil {
			return false, err
		}
	} else if IsKubeletStats(req.URL.Path) {
		newData, err = rewriteStats(ctx.ToSyncContext("node-request"), data)
		if err != nil {
			return false, err
		}
	} else if IsKubeletPods(req.URL.Path) {
		newData, err = rewritePods(ctx.ToSyncContext("node-request"), data)
		if err != nil {
			return false, err
		}
	}

	// only override Content-Type for Prometheus metrics — other paths (pods, stats) are JSON
	// and must carry the kubelet's original headers so clients decode them correctly
	if IsKubeletMetrics(req.URL.Path) {
		w.Header().Set("Content-Type", string(expfmt.Negotiate(req.Header)))
		w.WriteHeader(code)
		_, _ = w.Write(newData)
	} else {
		// rewriting changes body size, so the kubelet's Content-Length is now wrong — strip it
		header.Del("Content-Length")
		WriteWithHeader(w, code, header, newData)
	}
	return true, nil
}

func rewriteStats(ctx *synccontext.SyncContext, data []byte) ([]byte, error) {
	stats := &statsv1alpha1.Summary{}
	err := json.Unmarshal(data, stats)
	if err != nil {
		return nil, err
	}

	// rewrite pods
	newPods := []statsv1alpha1.PodStats{}
	for _, pod := range stats.Pods {
		// search if we can find the pod by name in the virtual cluster
		name := mappings.HostToVirtual(ctx, pod.PodRef.Name, pod.PodRef.Namespace, nil, mappings.Pods())
		if name.Name == "" {
			continue
		}

		// query the pod from the virtual cluster
		vPod := &corev1.Pod{}
		err := ctx.VirtualClient.Get(ctx, name, vPod)
		if err != nil {
			if kerrors.IsNotFound(err) {
				continue
			}

			return nil, err
		}

		pod.PodRef.Name = vPod.Name
		pod.PodRef.Namespace = vPod.Namespace
		pod.PodRef.UID = string(vPod.UID)

		newVolumes := []statsv1alpha1.VolumeStats{}
		for _, volume := range pod.VolumeStats {
			if volume.PVCRef != nil {
				vPVC := mappings.HostToVirtual(ctx, volume.PVCRef.Name, volume.PVCRef.Namespace, nil, mappings.PersistentVolumeClaims())
				if vPVC.Name == "" {
					continue
				}

				volume.PVCRef.Name = vPVC.Name
				volume.PVCRef.Namespace = vPVC.Namespace
			}

			newVolumes = append(newVolumes, volume)
		}
		pod.VolumeStats = newVolumes

		newPods = append(newPods, pod)
	}
	stats.Pods = newPods

	out, err := json.MarshalIndent(stats, "", "  ")
	if err != nil {
		return nil, err
	}

	return out, nil
}
func isNodesProxy(r *request.RequestInfo) bool {
	if !r.IsResourceRequest {
		return false
	}

	return r.APIGroup == corev1.SchemeGroupVersion.Group &&
		r.APIVersion == corev1.SchemeGroupVersion.Version &&
		r.Resource == "nodes" &&
		r.Subresource == "proxy"
}

var kubeletMetricsSubpaths = map[string]bool{
	"/metrics":                   true,
	"/metrics/cadvisor":          true,
	"/metrics/probes":            true,
	"/metrics/resource":          true,
	"/metrics/resource/v1alpha1": true,
	"/metrics/resource/v1beta1":  true,
}

// kubeletSubpath returns the kubelet-local path for p. A node proxy path
// (/api/v1/nodes/{node}/proxy/...) is reduced to the part after /proxy; any other
// path is returned unchanged and treated as already kubelet-local.
func kubeletSubpath(p string) string {
	parts := strings.SplitN(p, "/", 7)
	if len(parts) < 6 || parts[0] != "" || parts[1] != "api" || parts[2] != "v1" || parts[3] != "nodes" || parts[4] == "" || parts[5] != "proxy" {
		return p
	}
	if len(parts) == 6 {
		return ""
	}
	return "/" + parts[6]
}

func IsKubeletHealthz(path string) bool {
	return kubeletSubpath(path) == "/healthz"
}

func IsKubeletStats(path string) bool {
	return kubeletSubpath(path) == "/stats/summary"
}

func IsKubeletMetrics(path string) bool {
	return kubeletMetricsSubpaths[kubeletSubpath(path)]
}

func IsKubeletPods(path string) bool {
	p := strings.TrimRight(kubeletSubpath(path), "/")
	return p == "/pods" || p == "/runningpods"
}

const kubeletContainerLogsSegment = "/proxy/containerLogs/"

// IsKubeletContainerLogs classifies any path that mentions containerLogs, so malformed variants
// are denied by the containerLogs check instead of falling through to the default branch.
// Use parseKubeletContainerLogsPath to validate the exact form.
func IsKubeletContainerLogs(path string) bool {
	return strings.Contains(path, kubeletContainerLogsSegment)
}

// parseKubeletContainerLogsPath splits /api/v1/nodes/{node}/proxy/containerLogs/{namespace}/{pod}/{container}
// into the prefix before /proxy/containerLogs/ and the three coordinates. It returns ok=false unless the
// path has exactly that form: three non-empty segments after containerLogs, nothing after the container.
func parseKubeletContainerLogsPath(reqPath string) (prefix, namespace, pod, container string, ok bool) {
	idx := strings.Index(reqPath, kubeletContainerLogsSegment)
	if idx < 0 {
		return "", "", "", "", false
	}

	prefix = reqPath[:idx]
	prefixParts := strings.Split(prefix, "/")
	if len(prefixParts) != 5 || prefixParts[0] != "" || prefixParts[1] != "api" || prefixParts[2] != "v1" || prefixParts[3] != "nodes" || prefixParts[4] == "" {
		return "", "", "", "", false
	}

	parts := strings.Split(reqPath[idx+len(kubeletContainerLogsSegment):], "/")
	if len(parts) != 3 {
		return "", "", "", "", false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", "", "", "", false
		}
	}

	return prefix, parts[0], parts[1], parts[2], true
}

// hasDotSegment reports whether any "/"-separated segment of reqPath is "." or "..".
func hasDotSegment(reqPath string) bool {
	for _, seg := range strings.Split(reqPath, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

// hasEmptySegment reports whether reqPath contains an empty "/"-separated segment, such as the
// one in "/proxy//pods"
func hasEmptySegment(reqPath string) bool {
	return strings.Contains(reqPath, "//")
}

func rewritePods(ctx *synccontext.SyncContext, data []byte) ([]byte, error) {
	podList := &corev1.PodList{}
	if err := json.Unmarshal(data, podList); err != nil {
		return nil, err
	}

	filtered := podList.Items[:0]
	for _, pod := range podList.Items {
		name := mappings.HostToVirtual(ctx, pod.Name, pod.Namespace, nil, mappings.Pods())
		if name.Name == "" {
			continue
		}

		vPod := &corev1.Pod{}
		if err := ctx.VirtualClient.Get(ctx, name, vPod); err != nil {
			if kerrors.IsNotFound(err) {
				continue
			}
			return nil, err
		}

		// use the virtual pod as-is: correct virtual spec/status, no host-cluster fields
		filtered = append(filtered, *vPod.DeepCopy())
	}
	podList.Items = filtered

	return json.MarshalIndent(podList, "", "  ")
}

const protobufMediaType = "application/vnd.google.protobuf"

// MetricsDecodeWithHeader decodes Prometheus metrics according to the Content-Type of the
// upstream response. Delimited protobuf is decoded as such, the non-delimited protobuf encodings
// (text, compact-text) are rejected as unsupported and everything else is treated as Prometheus
// text format.
func MetricsDecodeWithHeader(data []byte, header http.Header) ([]*dto.MetricFamily, error) {
	format := expfmt.ResponseFormat(header)
	if format.FormatType() != expfmt.TypeProtoDelim {
		// expfmt.ResponseFormat reports non-delimited protobuf encodings as unknown, so check the
		// media type to avoid feeding them to the text parser
		if mediaType, _, err := mime.ParseMediaType(header.Get("Content-Type")); err == nil && mediaType == protobufMediaType {
			return nil, fmt.Errorf("unsupported upstream metrics format %q", header.Get("Content-Type"))
		}

		return MetricsDecode(data)
	}

	// accept UTF-8 names; ResponseFormat drops escaping, so NewDecoder would validate as legacy
	decoder := expfmt.NewDecoder(bytes.NewReader(data), format.WithEscapingScheme(model.NoEscaping))
	metricFamilies := []*dto.MetricFamily{}
	for {
		fam := &dto.MetricFamily{}
		if err := decoder.Decode(fam); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}

			return nil, fmt.Errorf("reading protobuf format failed: %w", err)
		}

		metricFamilies = append(metricFamilies, fam)
	}

	sortMetricFamilies(metricFamilies)
	return metricFamilies, nil
}

func sortMetricFamilies(fams []*dto.MetricFamily) {
	sort.Slice(fams, func(i, j int) bool {
		return fams[i].GetName() < fams[j].GetName()
	})
}

func MetricsDecode(data []byte) ([]*dto.MetricFamily, error) {
	parser := expfmt.NewTextParser(model.UTF8Validation)
	metricFamilies, err := parser.TextToMetricFamilies(strings.NewReader(string(data)))
	if err != nil {
		return nil, fmt.Errorf("reading text format failed: %w", err)
	}

	// sort metrics alphabetically
	metricFamiliesArr := []*dto.MetricFamily{}
	for k, fam := range metricFamilies {
		name := k
		if fam.Name == nil {
			fam.Name = &name
		}

		metricFamiliesArr = append(metricFamiliesArr, fam)
	}
	sortMetricFamilies(metricFamiliesArr)

	return metricFamiliesArr, nil
}

func MetricsEncode(metricsFamilies []*dto.MetricFamily, format expfmt.Format) ([]byte, error) {
	buffer := &bytes.Buffer{}
	encoder := expfmt.NewEncoder(buffer, format)
	for _, fam := range metricsFamilies {
		if len(fam.Metric) > 0 {
			err := encoder.Encode(fam)
			if err != nil {
				return nil, err
			}
		}
	}

	return buffer.Bytes(), nil
}

func MetricsRewrite(ctx *synccontext.SyncContext, metricsFamilies []*dto.MetricFamily) ([]*dto.MetricFamily, error) {
	resultMetricsFamily := []*dto.MetricFamily{}

	// rewrite metrics
	for _, fam := range metricsFamilies {
		newMetrics := []*dto.Metric{}
		for _, m := range fam.Metric {
			var (
				pod                   string
				persistentColumeClaim string
				namespace             string
			)
			for _, l := range m.Label {
				if l.GetName() == "pod" {
					pod = l.GetValue()
				} else if l.GetName() == "namespace" {
					namespace = l.GetValue()
				} else if l.GetName() == "persistentvolumeclaim" {
					persistentColumeClaim = l.GetValue()
				}
			}

			// Add metrics that are pod and namespace independent
			if persistentColumeClaim == "" && pod == "" {
				newMetrics = append(newMetrics, m)
				continue
			}

			// rewrite pod
			if pod != "" {
				// search if we can find the pod by name in the virtual cluster
				name := mappings.HostToVirtual(ctx, pod, namespace, nil, mappings.Pods())
				if name.Name == "" {
					continue
				}

				pod = name.Name
				namespace = name.Namespace
			}

			// rewrite persistentvolumeclaim
			if persistentColumeClaim != "" {
				// search if we can find the pvc by name in the virtual cluster
				pvcName := mappings.HostToVirtual(ctx, persistentColumeClaim, namespace, nil, mappings.PersistentVolumeClaims())
				if pvcName.Name == "" {
					continue
				}

				persistentColumeClaim = pvcName.Name
				namespace = pvcName.Namespace
			}

			// exchange label values
			for _, l := range m.Label {
				if l.GetName() == "pod" {
					l.Value = &pod
				}
				if l.GetName() == "namespace" {
					l.Value = &namespace
				}
				if l.GetName() == "persistentvolumeclaim" {
					l.Value = &persistentColumeClaim
				}
			}

			// add the rewritten metric
			newMetrics = append(newMetrics, m)
		}

		fam.Metric = newMetrics
		if len(fam.Metric) > 0 {
			resultMetricsFamily = append(resultMetricsFamily, fam)
		}
	}

	return resultMetricsFamily, nil
}

func WriteObjectNegotiatedWithMediaType(w http.ResponseWriter, req *http.Request, object runtime.Object, scheme *runtime.Scheme, overrideMediaType string) {
	s := serializer.NewCodecFactory(scheme)
	gvk, err := apiutil.GVKForObject(object, scheme)
	if err != nil {
		responsewriters.ErrorNegotiated(err, s, corev1.SchemeGroupVersion, w, req)
		return
	}

	WriteObjectNegotiatedWithGVK(w, req, object, scheme, gvk.GroupVersion(), overrideMediaType)
}

func WriteObjectNegotiated(w http.ResponseWriter, req *http.Request, object runtime.Object, scheme *runtime.Scheme) {
	WriteObjectNegotiatedWithMediaType(w, req, object, scheme, "")
}

func WriteObjectNegotiatedWithGVK(w http.ResponseWriter, req *http.Request, object runtime.Object, scheme *runtime.Scheme, groupVersion schema.GroupVersion, overrideMediaType string) {
	s := serializer.NewCodecFactory(scheme)
	statusCode := http.StatusOK
	stream, ok := object.(apirest.ResourceStreamer)
	if ok {
		requestInfo, _ := request.RequestInfoFrom(req.Context())
		metrics.RecordLongRunning(req, requestInfo, metrics.APIServerComponent, func() {
			responsewriters.StreamObject(statusCode, groupVersion, s, stream, w, req)
		})
		return
	}

	_, serializer, err := negotiation.NegotiateOutputMediaType(req, s, negotiation.DefaultEndpointRestrictions)
	if err != nil {
		status := responsewriters.ErrorToAPIStatus(err)
		responsewriters.WriteRawJSON(int(status.Code), status, w)
		return
	}

	audit.LogResponseObject(req.Context(), object, groupVersion, s)

	encoder := s.EncoderForVersion(serializer.Serializer, groupVersion)
	request.TrackSerializeResponseObjectLatency(req.Context(), func() {
		if overrideMediaType != "" {
			responsewriters.SerializeObject(overrideMediaType, encoder, w, req, statusCode, object)
		} else {
			responsewriters.SerializeObject(serializer.MediaType, encoder, w, req, statusCode, object)
		}
	})
}

func ExecuteRequest(req *http.Request, h http.Handler) (int, http.Header, []byte, error) {
	clonedRequest := req.Clone(req.Context())
	fakeWriter := httptest.NewRecorder()
	h.ServeHTTP(fakeWriter, clonedRequest)

	// Check that the server actually sent compressed data
	var responseBytes []byte
	switch fakeWriter.Header().Get("Content-Encoding") {
	case "gzip":
		reader, err := gzip.NewReader(fakeWriter.Body)
		if err != nil {
			return 0, nil, nil, err
		}

		responseBytes, err = io.ReadAll(reader)
		if err != nil {
			return 0, nil, nil, err
		}

		fakeWriter.Header().Del("Content-Encoding")
	default:
		responseBytes = fakeWriter.Body.Bytes()
	}

	return fakeWriter.Code, fakeWriter.Header(), responseBytes, nil
}

func WriteWithHeader(w http.ResponseWriter, code int, header http.Header, body []byte) {
	// delete old header
	for k := range w.Header() {
		w.Header().Del(k)
	}
	for k, v := range header {
		for _, s := range v {
			w.Header().Add(k, s)
		}
	}

	w.WriteHeader(code)
	_, _ = w.Write(body)
}
