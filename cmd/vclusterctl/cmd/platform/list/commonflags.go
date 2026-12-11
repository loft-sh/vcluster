package list

import (
	"github.com/loft-sh/vcluster/pkg/cli"
	"github.com/spf13/cobra"
)

func AddCommonFlags(cmd *cobra.Command, options *cli.ListOptions) {
	AddOutputFlag(cmd, &options.Output)
}

// AddOutputFlag registers the --output flag shared by all platform list commands.
func AddOutputFlag(cmd *cobra.Command, output *string) {
	cmd.Flags().StringVar(output, "output", "table", "Choose the format of the output. [table|json]")
}
