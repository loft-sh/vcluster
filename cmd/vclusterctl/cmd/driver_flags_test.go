package cmd

import (
	"strings"
	"testing"

	"github.com/loft-sh/vcluster/pkg/cli/config"
	"github.com/spf13/cobra"
)

func commandWithNamespace(t *testing.T, set bool) *cobra.Command {
	t.Helper()
	cobraCmd := &cobra.Command{Use: "test"}
	cobraCmd.Flags().String("namespace", "", "")
	if set {
		if err := cobraCmd.Flags().Set("namespace", "foo"); err != nil {
			t.Fatal(err)
		}
	}
	return cobraCmd
}

func TestValidateNamespaceForDriver(t *testing.T) {
	tests := []struct {
		name    string
		cmd     func(t *testing.T) *cobra.Command
		driver  config.DriverType
		allowed []config.DriverType
		wantErr bool
	}{
		{
			name:    "create docker with namespace is rejected",
			cmd:     func(t *testing.T) *cobra.Command { return commandWithNamespace(t, true) },
			driver:  config.DockerDriver,
			allowed: []config.DriverType{config.HelmDriver, config.PlatformDriver},
			wantErr: true,
		},
		{
			name:   "docker without namespace is allowed",
			cmd:    func(t *testing.T) *cobra.Command { return commandWithNamespace(t, false) },
			driver:  config.DockerDriver,
			allowed: []config.DriverType{config.HelmDriver, config.PlatformDriver},
		},
		{
			name:   "create helm with namespace is allowed",
			cmd:    func(t *testing.T) *cobra.Command { return commandWithNamespace(t, true) },
			driver:  config.HelmDriver,
			allowed: []config.DriverType{config.HelmDriver, config.PlatformDriver},
		},
		{
			name:   "create platform with namespace is allowed",
			cmd:    func(t *testing.T) *cobra.Command { return commandWithNamespace(t, true) },
			driver:  config.PlatformDriver,
			allowed: []config.DriverType{config.HelmDriver, config.PlatformDriver},
		},
		{
			name:    "delete helm with namespace is allowed",
			cmd:     func(t *testing.T) *cobra.Command { return commandWithNamespace(t, true) },
			driver:  config.HelmDriver,
			allowed: []config.DriverType{config.HelmDriver},
		},
		{
			name:    "delete platform with namespace is rejected",
			cmd:     func(t *testing.T) *cobra.Command { return commandWithNamespace(t, true) },
			driver:  config.PlatformDriver,
			allowed: []config.DriverType{config.HelmDriver},
			wantErr: true,
		},
		{
			name:    "delete docker with namespace is rejected",
			cmd:     func(t *testing.T) *cobra.Command { return commandWithNamespace(t, true) },
			driver:  config.DockerDriver,
			allowed: []config.DriverType{config.HelmDriver},
			wantErr: true,
		},
		{
			name:    "docker without namespace flag is allowed",
			cmd:    func(t *testing.T) *cobra.Command { return &cobra.Command{Use: "test"} },
			driver:  config.DockerDriver,
			allowed: []config.DriverType{config.HelmDriver, config.PlatformDriver},
		},
		{
			name: "docker with inherited namespace is rejected",
			cmd: func(t *testing.T) *cobra.Command {
				parent := &cobra.Command{Use: "parent"}
				parent.PersistentFlags().String("namespace", "", "")
				child := &cobra.Command{Use: "child"}
				parent.AddCommand(child)
				if err := parent.PersistentFlags().Set("namespace", "foo"); err != nil {
					t.Fatal(err)
				}
				return child
			},
			driver:  config.DockerDriver,
			allowed: []config.DriverType{config.HelmDriver, config.PlatformDriver},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateNamespaceForDriver(tt.cmd(t), tt.driver, tt.allowed...)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if !strings.Contains(err.Error(), "--namespace") || !strings.Contains(err.Error(), string(tt.driver)) {
					t.Fatalf("error should mention --namespace and the driver, got: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("expected no error, got: %v", err)
			}
		})
	}
}
