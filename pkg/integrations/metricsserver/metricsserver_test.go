package metricsserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"gotest.tools/v3/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	"sigs.k8s.io/yaml"
)

// A node that exists in the host cluster but is not synced into the virtual
// cluster must be reported as not found, not panic the request handler.
func TestRewriteNodeMetricsGetNodeNotInVCluster(t *testing.T) {
	recorder := httptest.NewRecorder()
	p := &serverProxy{
		verb:            RequestVerbGet,
		resourceType:    NodeResource,
		responseWriter:  recorder,
		request:         httptest.NewRequest(http.MethodGet, "/apis/metrics.k8s.io/v1beta1/nodes/host-node", nil),
		nodesInVCluster: []corev1.Node{{ObjectMeta: metav1.ObjectMeta{Name: "synced-node"}}},
	}

	p.rewriteNodeMetricsList(encodeNodeMetrics(t, "host-node"))

	assert.Equal(t, recorder.Code, http.StatusNotFound)

	status := &metav1.Status{}
	assert.NilError(t, json.Unmarshal(recorder.Body.Bytes(), status))
	assert.Equal(t, status.Reason, metav1.StatusReasonNotFound)
	assert.Equal(t, status.Message, `node "host-node" not found`)
}

func TestRewriteNodeMetricsGetNodeInVCluster(t *testing.T) {
	recorder := httptest.NewRecorder()
	p := &serverProxy{
		verb:           RequestVerbGet,
		resourceType:   NodeResource,
		responseWriter: recorder,
		request:        httptest.NewRequest(http.MethodGet, "/apis/metrics.k8s.io/v1beta1/nodes/synced-node", nil),
		nodesInVCluster: []corev1.Node{{ObjectMeta: metav1.ObjectMeta{
			Name:   "synced-node",
			Labels: map[string]string{"virtual": "label"},
		}}},
	}

	p.rewriteNodeMetricsList(encodeNodeMetrics(t, "synced-node"))

	assert.Equal(t, recorder.Code, http.StatusOK)

	nodeMetrics := &metricsv1beta1.NodeMetrics{}
	assert.NilError(t, json.Unmarshal(recorder.Body.Bytes(), nodeMetrics))
	assert.Equal(t, nodeMetrics.Name, "synced-node")
	// labels are replaced with the ones from the virtual node
	assert.Equal(t, nodeMetrics.Labels["virtual"], "label")
	assert.Equal(t, nodeMetrics.Labels["host"], "")
}

// A list response keeps only the nodes that are synced into the virtual cluster.
func TestRewriteNodeMetricsListFiltersUnsyncedNodes(t *testing.T) {
	nodeMetricsList := &metricsv1beta1.NodeMetricsList{
		TypeMeta: metav1.TypeMeta{APIVersion: "metrics.k8s.io/v1beta1", Kind: "NodeMetricsList"},
		Items: []metricsv1beta1.NodeMetrics{
			{ObjectMeta: metav1.ObjectMeta{Name: "synced-node"}},
			{ObjectMeta: metav1.ObjectMeta{Name: "host-node"}},
		},
	}
	data, err := yaml.Marshal(nodeMetricsList)
	assert.NilError(t, err)

	recorder := httptest.NewRecorder()
	p := &serverProxy{
		verb:            RequestVerbList,
		resourceType:    NodeResource,
		responseWriter:  recorder,
		request:         httptest.NewRequest(http.MethodGet, "/apis/metrics.k8s.io/v1beta1/nodes", nil),
		nodesInVCluster: []corev1.Node{{ObjectMeta: metav1.ObjectMeta{Name: "synced-node"}}},
	}

	p.rewriteNodeMetricsList(data)

	assert.Equal(t, recorder.Code, http.StatusOK)

	got := &metricsv1beta1.NodeMetricsList{}
	assert.NilError(t, json.Unmarshal(recorder.Body.Bytes(), got))
	assert.Equal(t, len(got.Items), 1)
	assert.Equal(t, got.Items[0].Name, "synced-node")
}

func encodeNodeMetrics(t *testing.T, name string) []byte {
	t.Helper()

	data, err := yaml.Marshal(&metricsv1beta1.NodeMetrics{
		TypeMeta:   metav1.TypeMeta{APIVersion: "metrics.k8s.io/v1beta1", Kind: "NodeMetrics"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"host": "label"}},
	})
	assert.NilError(t, err)

	return data
}
