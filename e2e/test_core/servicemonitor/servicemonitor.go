package servicemonitor

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/loft-sh/e2e-framework/pkg/setup/cluster"
	"github.com/loft-sh/vcluster/pkg/util/kubeconfig"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"

	"github.com/loft-sh/vcluster/e2e/constants"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"
	clientpkg "sigs.k8s.io/controller-runtime/pkg/client"
)

// assertMetricsTokenScope uses the published Secret from a host-side scraper,
// bypassing the platform's authenticated tenant proxy.
func (f *fixture) assertMetricsTokenScope(ctx context.Context, monitor *unstructured.Unstructured, secret *corev1.Secret) {
	GinkgoHelper()
	By("Verifying the scrape token can read metrics and cannot change tenant resources", func() {
		target := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: f.name("metrics-scope"), Namespace: f.featureNamespace()}, Data: map[string]string{"value": "unchanged"}}
		Expect(f.tenant.Create(ctx, target)).To(Succeed())
		// The suite owns the tenant and removes this ConfigMap with it. A
		// post-upgrade port-forward ends with the spec context, before cleanup.

		payload, err := json.Marshal(target)
		Expect(err).NotTo(HaveOccurred())
		endpoints, found, err := unstructured.NestedSlice(monitor.Object, "spec", "endpoints")
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue())
		Expect(endpoints).NotTo(BeEmpty())
		baseURL := fmt.Sprintf("https://%s.%s", f.vciName, f.podNamespace)
		var script strings.Builder
		script.WriteString(`set -eu
check() {
 expected="$1"; shift
 actual=$(curl --silent --show-error --cacert /metrics/certificate-authority -H "Authorization: Bearer $(cat /metrics/token)" --output /dev/null --write-out '%{http_code}' "$@")
 test "$actual" = "$expected" || { echo "expected $expected, got $actual"; exit 1; }
}
`)
		for _, item := range endpoints {
			endpoint, ok := item.(map[string]interface{})
			Expect(ok).To(BeTrue(), "ServiceMonitor endpoint must be an object")
			Expect(endpoint["authorization"]).To(Equal(map[string]interface{}{"type": "Bearer", "credentials": map[string]interface{}{"name": secret.Name, "key": kubeconfig.TokenSecretKey}}))
			Expect(endpoint["tlsConfig"]).To(Equal(map[string]interface{}{"ca": map[string]interface{}{"secret": map[string]interface{}{"name": secret.Name, "key": kubeconfig.CADataSecretKey}}}))
			fmt.Fprintf(&script, "check 200 '%s%s'\n", baseURL, endpoint["path"])
		}
		resourceURL := baseURL + "/api/v1/namespaces/" + target.Namespace + "/configmaps"
		fmt.Fprintf(&script, "check 403 -X POST -H 'Content-Type: application/json' -d '%s' '%s'\n", payload, resourceURL)
		fmt.Fprintf(&script, "check 403 -X PUT -H 'Content-Type: application/json' -d '%s' '%s/%s'\n", payload, resourceURL, target.Name)
		fmt.Fprintf(&script, "check 403 -X DELETE '%s/%s'\n", resourceURL, target.Name)
		// The token is metrics-only, so it must not read cluster resources either.
		fmt.Fprintf(&script, "check 403 '%s/%s'\n", resourceURL, target.Name)
		fmt.Fprintf(&script, "check 403 '%s/api/v1/namespaces/%s/secrets'\n", baseURL, target.Namespace)
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: f.name("metrics-token-probe"), Namespace: f.podNamespace}, Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever, AutomountServiceAccountToken: ptr.To(false),
			Containers: []corev1.Container{{Name: "probe", Image: execPodImage, Command: []string{"sh", "-c", script.String()}, VolumeMounts: []corev1.VolumeMount{{Name: "metrics", MountPath: "/metrics", ReadOnly: true}}}},
			Volumes:    []corev1.Volume{{Name: "metrics", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: secret.Name}}}},
		}}
		Expect(f.host.Create(ctx, pod)).To(Succeed())
		DeferCleanup(func(ctx context.Context) { Expect(clientpkg.IgnoreNotFound(f.host.Delete(ctx, pod))).To(Succeed()) })
		Eventually(func(g Gomega) {
			got := &corev1.Pod{}
			g.Expect(f.host.Get(ctx, clientpkg.ObjectKeyFromObject(pod), got)).To(Succeed(), "get metrics probe %s/%s", pod.Namespace, pod.Name)
			if got.Status.Phase == corev1.PodFailed {
				logs, err := f.hostKube.CoreV1().Pods(pod.Namespace).GetLogs(pod.Name, &corev1.PodLogOptions{Container: "probe"}).DoRaw(ctx)
				g.Expect(err).NotTo(HaveOccurred(), "read failed metrics probe logs")
				StopTrying("Metrics token probe failed:\n" + string(logs)).Now()
			}
			g.Expect(got.Status.Phase).To(Equal(corev1.PodSucceeded), "metrics probe %s/%s status: %+v", pod.Namespace, pod.Name, got.Status)
		}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutVeryLong).Should(Succeed())
		unchanged := &corev1.ConfigMap{}
		Expect(f.tenant.Get(ctx, clientpkg.ObjectKeyFromObject(target), unchanged)).To(Succeed())
		Expect(unchanged.Data).To(Equal(target.Data))
	})
}

var serviceMonitorListGVK = schema.GroupVersionKind{Group: "monitoring.coreos.com", Version: "v1", Kind: "ServiceMonitorList"}

const (
	execPodImage          = "curlimages/curl:8.22.0"
	hostPrometheusService = "prometheus-operated"
	hostPrometheusPort    = "9090"
	prometheusQueryPath   = "/api/v1/query"
)

type fixture struct {
	host                clientpkg.Client
	hostKube            kubernetes.Interface
	tenant              clientpkg.Client
	vciName             string
	podNamespace        string
	prometheusNamespace string
	suffix              string
}

func (f *fixture) name(prefix string) string { return prefix + "-" + f.suffix }
func (f *fixture) featureNamespace() string  { return "default" }

// DefaultPaths are the endpoints of a tenant with the default config (kine, no scheduler).
var DefaultPaths = []string{"/metrics", "/metrics/controller-manager", "/metrics/syncer", "/metrics/kine"}

// ScrapeSpec verifies a fresh cluster without changing discovery resources or restarting its scraper.
func ScrapeSpec(prometheusNamespace func() string, hostNamespace string, expectedPaths []string) {
	It("scrapes every endpoint with a token that cannot change cluster resources", func(ctx context.Context) {
		name := cluster.CurrentClusterNameFrom(ctx)
		f := &fixture{host: cluster.ControllerRuntimeClientFrom(ctx, constants.GetHostClusterName()), hostKube: cluster.KubeClientFrom(ctx, constants.GetHostClusterName()), tenant: cluster.CurrentClusterClientFrom(ctx), vciName: name, podNamespace: hostNamespace, suffix: strings.TrimPrefix(prometheusNamespace(), "metrics-scrape-"), prometheusNamespace: prometheusNamespace()}
		f.assertServiceMonitorScraped(ctx, expectedPaths)
	})
}

func (f *fixture) assertServiceMonitorScraped(ctx context.Context, expectedPaths []string) {
	GinkgoHelper()
	var monitor unstructured.Unstructured
	var metricsSecret corev1.Secret
	By("Waiting for the ServiceMonitor and its scoped credentials", func() {
		monitor.SetGroupVersionKind(serviceMonitorListGVK.GroupVersion().WithKind("ServiceMonitor"))
		Eventually(func(g Gomega) {
			g.Expect(f.host.Get(ctx, clientpkg.ObjectKey{Namespace: f.podNamespace, Name: "vc-" + f.vciName}, &monitor)).To(Succeed(), "get ServiceMonitor for %s", f.vciName)
			g.Expect(f.host.Get(ctx, clientpkg.ObjectKey{Namespace: f.podNamespace, Name: "vc-" + f.vciName + "-metrics"}, &metricsSecret)).To(Succeed(), "get metrics Secret for %s", f.vciName)
			g.Expect(monitor.GetOwnerReferences()).To(ConsistOf(metav1.OwnerReference{APIVersion: "v1", Kind: "Secret", Name: metricsSecret.Name, UID: metricsSecret.UID}), "ServiceMonitor must be owned by its metrics Secret")
			g.Expect(metricsSecret.OwnerReferences).NotTo(BeEmpty(), "metrics Secret owner reference")
			keys := make([]string, 0, len(metricsSecret.Data))
			for key := range metricsSecret.Data {
				keys = append(keys, key)
			}
			g.Expect(keys).To(ConsistOf(kubeconfig.TokenSecretKey, kubeconfig.CADataSecretKey), "metrics Secret must contain only token and CA")
			g.Expect(metricsSecret.Data[kubeconfig.TokenSecretKey]).NotTo(BeEmpty(), "metrics token is missing")
			g.Expect(metricsSecret.Data[kubeconfig.CADataSecretKey]).NotTo(BeEmpty(), "metrics CA is missing")
		}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
	})
	// API timestamps have second precision. The controller unit test intercepts
	// monitor creation to prove credentials are already persisted at that point.
	endpoints, _, err := unstructured.NestedSlice(monitor.Object, "spec", "endpoints")
	Expect(err).NotTo(HaveOccurred())
	paths := make([]string, 0, len(endpoints))
	for _, item := range endpoints {
		endpoint, ok := item.(map[string]interface{})
		Expect(ok).To(BeTrue(), "ServiceMonitor endpoint must be an object")
		path, ok := endpoint["path"].(string)
		Expect(ok).To(BeTrue(), "ServiceMonitor endpoint must have a path")
		paths = append(paths, path)
	}
	Expect(paths).To(ConsistOf(expectedPaths), "ServiceMonitor %s/vc-%s must render exactly the endpoints for its config", f.podNamespace, f.vciName)
	f.assertMetricsTokenScope(ctx, &monitor, &metricsSecret)

	By("Waiting for fresh healthy samples from every control-plane endpoint", func() {
		// timestamp() returns the sample's own scrape time, not the query time:
		// requiring it to pass the check start proves prometheus scrapes the
		// tenant NOW, so a post-upgrade run cannot pass on a pre-upgrade sample
		scrapedSince := time.Now().Truncate(time.Second)
		// The oldest sample must be fresh, and every rendered endpoint must be up.
		endpoints, _, err := unstructured.NestedSlice(monitor.Object, "spec", "endpoints")
		Expect(err).NotTo(HaveOccurred())
		expectedEndpoints := make([]string, 0, len(endpoints))
		for _, item := range endpoints {
			endpoint, ok := item.(map[string]interface{})
			Expect(ok).To(BeTrue(), "ServiceMonitor endpoint must be an object")
			path, ok := endpoint["path"].(string)
			Expect(ok).To(BeTrue(), "ServiceMonitor endpoint must have a path")
			name := strings.TrimPrefix(path, "/metrics/")
			if path == "/metrics" {
				name = "apiserver"
			}
			expectedEndpoints = append(expectedEndpoints, name)
		}
		query := fmt.Sprintf("min by (endpoint) (timestamp(up{namespace=%q} == 1)) and on(endpoint) (min by (endpoint) (up{namespace=%q}) == 1)", f.podNamespace, f.podNamespace)
		Eventually(func(g Gomega) {
			raw, err := f.hostKube.CoreV1().Services(f.prometheusNamespace).ProxyGet(
				"http", hostPrometheusService, hostPrometheusPort, prometheusQueryPath, map[string]string{"query": query},
			).DoRaw(ctx)
			g.Expect(err).NotTo(HaveOccurred(), "query prometheus for %s", f.podNamespace)
			var resp struct {
				Status string `json:"status"`
				Data   struct {
					Result []struct {
						Metric map[string]string `json:"metric"`
						Value  []any             `json:"value"`
					} `json:"result"`
				} `json:"data"`
			}
			g.Expect(json.Unmarshal(raw, &resp)).To(Succeed(), "prometheus response: %s", string(raw))
			g.Expect(resp.Status).To(Equal("success"), "prometheus response: %s", string(raw))
			scrapedEndpoints := make([]string, 0, len(resp.Data.Result))
			// Collect every stale endpoint so one failed attempt reports all of them.
			staleEndpoints := map[string]string{}
			for _, result := range resp.Data.Result {
				scrapedEndpoints = append(scrapedEndpoints, result.Metric["endpoint"])
				g.Expect(result.Value).To(HaveLen(2), "sample for endpoint %s", result.Metric["endpoint"])
				sampleSeconds, err := strconv.ParseFloat(fmt.Sprintf("%v", result.Value[1]), 64)
				g.Expect(err).NotTo(HaveOccurred(), "parse timestamp for endpoint %s", result.Metric["endpoint"])
				if sampledAt := time.Unix(int64(sampleSeconds), 0); sampledAt.Before(scrapedSince) {
					staleEndpoints[result.Metric["endpoint"]] = sampledAt.UTC().Format(time.RFC3339)
				}
			}
			g.Expect(scrapedEndpoints).To(ConsistOf(expectedEndpoints), "all rendered endpoints must have fresh healthy samples")
			g.Expect(staleEndpoints).To(BeEmpty(), "oldest samples predate check start %s", scrapedSince.UTC().Format(time.RFC3339))
		}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutVeryLong).Should(Succeed())
	})
}
