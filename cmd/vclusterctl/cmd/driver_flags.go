package cmd

import (
	"fmt"
	"slices"

	"github.com/loft-sh/vcluster/pkg/cli/config"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// validateNamespaceForDriver rejects an explicitly set --namespace flag when
// driverType is not one of allowedDrivers for the command, so
// silently ignoring the flag could make a command act on a different
// vCluster than the user intended (for example, deleting the local instance
// that happens to share the given name). Create allows helm and platform,
// while delete allows only helm.
func validateNamespaceForDriver(cobraCmd *cobra.Command, driverType config.DriverType, allowedDrivers ...config.DriverType) error {
	if cobraCmd == nil || slices.Contains(allowedDrivers, driverType) {
		return nil
	}

	for _, flags := range []*pflag.FlagSet{cobraCmd.Flags(), cobraCmd.InheritedFlags()} {
		if flag := flags.Lookup("namespace"); flag != nil && flag.Changed {
			return fmt.Errorf("--namespace is not supported with the %s driver for this command: remove the --namespace flag or use a driver that supports it", driverType)
		}
	}

	return nil
}
