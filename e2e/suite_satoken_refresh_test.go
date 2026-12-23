// Suite: satoken-refresh-vcluster and satoken-refresh-secret-vcluster
// vCluster: keeps the service account tokens of synced pods in host pod
// annotations, and in secrets.
// Run:      just run-e2e 'satoken-refresh'
package e2e

import (
	"context"
	_ "embed"

	"github.com/loft-sh/e2e-framework/pkg/setup/cluster"
	"github.com/loft-sh/vcluster/e2e/clusters"
	"github.com/loft-sh/vcluster/e2e/labels"
	"github.com/loft-sh/vcluster/e2e/setup/lazyvcluster"
	test_core "github.com/loft-sh/vcluster/e2e/test_core/sync"
	. "github.com/onsi/ginkgo/v2"
)

//go:embed vcluster-satoken-refresh.yaml
var saTokenRefreshVClusterYAML string

//go:embed vcluster-satoken-refresh-secret.yaml
var saTokenRefreshSecretVClusterYAML string

const (
	saTokenRefreshVClusterName       = "satoken-refresh-vcluster"
	saTokenRefreshSecretVClusterName = "satoken-refresh-secret-vcluster"
)

func init() { suiteSATokenRefreshVCluster() }

func suiteSATokenRefreshVCluster() {
	// BeforeAll needs an Ordered container. The specs use the one vCluster that
	// BeforeAll creates, and no spec uses the result of another spec.
	Describe("satoken-refresh-vcluster", labels.SATokenRefresh, Ordered,
		cluster.Use(clusters.HostCluster),
		func() {
			BeforeAll(func(ctx context.Context) context.Context {
				return lazyvcluster.LazyVCluster(ctx, saTokenRefreshVClusterName, saTokenRefreshVClusterYAML)
			})

			test_core.PodTokenRefreshSpec(false)
		},
	)

	// BeforeAll needs an Ordered container. The specs use the one vCluster that
	// BeforeAll creates, and no spec uses the result of another spec.
	Describe("satoken-refresh-secret-vcluster", labels.SATokenRefresh, Ordered,
		cluster.Use(clusters.HostCluster),
		func() {
			BeforeAll(func(ctx context.Context) context.Context {
				return lazyvcluster.LazyVCluster(ctx, saTokenRefreshSecretVClusterName, saTokenRefreshSecretVClusterYAML)
			})

			test_core.PodTokenRefreshSpec(true)
		},
	)
}
