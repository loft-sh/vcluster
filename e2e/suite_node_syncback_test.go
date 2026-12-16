// Suite: node-syncback-vcluster
// vCluster: all host nodes synced, node changes synced back to the host.
// Run:      just run-e2e 'nodesyncback'
package e2e

import (
	"context"
	_ "embed"

	"github.com/loft-sh/e2e-framework/pkg/setup/cluster"
	"github.com/loft-sh/vcluster/e2e/clusters"
	"github.com/loft-sh/vcluster/e2e/labels"
	"github.com/loft-sh/vcluster/e2e/setup/lazyvcluster"
	"github.com/loft-sh/vcluster/e2e/test_security/proxyauthz"
	. "github.com/onsi/ginkgo/v2"
)

//go:embed vcluster-node-syncback.yaml
var nodeSyncBackVClusterYAML string

const nodeSyncBackVClusterName = "node-syncback-vcluster"

func init() { suiteNodeSyncBackVCluster() }

func suiteNodeSyncBackVCluster() {
	// Serial: the node specs cordon the host node, which every other suite schedules on.
	Describe("node-syncback-vcluster", labels.PR, labels.NodeSyncBack, Ordered, Serial,
		cluster.Use(clusters.HostCluster),
		func() {
			BeforeAll(func(ctx context.Context) context.Context {
				return lazyvcluster.LazyVCluster(ctx, nodeSyncBackVClusterName, nodeSyncBackVClusterYAML)
			})

			proxyauthz.NodeWriteAuthorizationSpec()
			proxyauthz.ServiceWriteAuthorizationSpec()
		},
	)
}
