package e2e

import (
	"context"
	_ "embed"
	"os"

	providervcluster "github.com/loft-sh/e2e-framework/pkg/provider/vcluster"
	"github.com/loft-sh/e2e-framework/pkg/setup/cluster"
	"github.com/loft-sh/vcluster/e2e/clusters"
	"github.com/loft-sh/vcluster/e2e/constants"
	"github.com/loft-sh/vcluster/e2e/labels"
	"github.com/loft-sh/vcluster/e2e/setup"
	"github.com/loft-sh/vcluster/e2e/setup/lazyvcluster"
	"github.com/loft-sh/vcluster/e2e/setup/template"
	"github.com/loft-sh/vcluster/e2e/test_core/servicemonitor"
	"github.com/loft-sh/vcluster/pkg/util/random"
	. "github.com/onsi/ginkgo/v2"
)

//go:embed vcluster-servicemonitor.yaml
var serviceMonitorVClusterYAML string

//go:embed vcluster-servicemonitor-scheduler.yaml
var serviceMonitorSchedulerYAML string

//go:embed vcluster-servicemonitor-disabled.yaml
var serviceMonitorDisabledYAML string

const (
	serviceMonitorVClusterName = "oss-servicemonitor-vcluster"
	serviceMonitorNamespace    = "vcluster-oss-servicemonitor-vcluster"
)

func init() { suiteServiceMonitor() }

func suiteServiceMonitor() {
	for _, conditional := range []bool{false, true} {
		name, namespace, values := serviceMonitorVClusterName, serviceMonitorNamespace, serviceMonitorVClusterYAML
		expectedPaths := servicemonitor.DefaultPaths
		if conditional {
			name += "-scheduler"
			namespace += "-scheduler"
			// Embedded etcd is a Pro feature; the Pro suite covers its metrics.
			values = serviceMonitorSchedulerYAML
			expectedPaths = []string{"/metrics", "/metrics/controller-manager", "/metrics/syncer", "/metrics/scheduler", "/metrics/kine"}
		}
		// Ordered: RepairSpec and DisableSpec reuse the tenant and Prometheus that BeforeAll creates and ScrapeSpec verifies; DisableSpec runs last because it turns monitoring off.
		Describe(name, labels.ServiceMonitor, labels.PR, Ordered, Serial, cluster.Use(clusters.HostCluster), func() {
			var prometheusNamespace string
			BeforeAll(func(ctx context.Context) context.Context {
				prometheusNamespace = "metrics-scrape-" + random.String(6)
				return lazyvcluster.LazyVCluster(ctx, name, values,
					lazyvcluster.WithPreSetup(func(ctx context.Context) error { return setup.InstallPrometheus(ctx, prometheusNamespace) }),
					lazyvcluster.WithExtraClusterOpts(providervcluster.WithNamespace(namespace), providervcluster.WithBackgroundProxyImage(constants.GetVClusterImage())),
				)
			})
			servicemonitor.ScrapeSpec(func() string { return prometheusNamespace }, namespace, expectedPaths)
			// Repair and disable rewrite or remove the whole monitor regardless of which
			// endpoints it renders, so the plain variant covers them for both.
			if !conditional {
				servicemonitor.RepairSpec(func() string { return prometheusNamespace }, namespace)
				servicemonitor.DisableSpec(namespace, func(ctx context.Context) {
					file, cleanup := template.MustRender(serviceMonitorDisabledYAML, map[string]any{"Repository": constants.GetRepository(), "Tag": constants.GetTag()})
					DeferCleanup(cleanup)
					chartDir := os.Getenv("VCLUSTER_CHART_DIR")
					if chartDir == "" {
						chartDir = "../chart"
					}
					servicemonitor.Upgrade(ctx, file, chartDir, namespace)
				})
			}
		})
	}
}
