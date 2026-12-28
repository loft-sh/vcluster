package cmd

import (
	"fmt"

	"github.com/loft-sh/vcluster/pkg/cli/config"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// validateNamespaceForDriver rejects an explicitly set --namespace flag when
// the docker driver is in use. Docker-driver vClusters are not namespaced, so
// silently ignoring the flag could make a command act on a different
// vCluster than the user intended (for example, deleting the local instance
// that happens to share the given name). Other drivers keep accepting it.
func validateNamespaceForDriver(cobraCmd *cobra.Command, driverType config.DriverType) error {
	if driverType != config.DockerDriver || cobraCmd == nil {
		return nil
	}

	for _, flags := range []*pflag.FlagSet{cobraCmd.Flags(), cobraCmd.InheritedFlags()} {
		if flag := flags.Lookup("namespace"); flag != nil && flag.Changed {
			return fmt.Errorf("--namespace is not supported with the docker driver: docker-driver vClusters are not namespaced, remove the --namespace flag or use --driver helm")
		}
	}

	return nil
}
