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
		wantErr bool
	}{
		{
			name:    "docker with namespace is rejected",
			cmd:     func(t *testing.T) *cobra.Command { return commandWithNamespace(t, true) },
			driver:  config.DockerDriver,
			wantErr: true,
		},
		{
			name:   "docker without namespace is allowed",
			cmd:    func(t *testing.T) *cobra.Command { return commandWithNamespace(t, false) },
			driver: config.DockerDriver,
		},
		{
			name:   "helm with namespace is allowed",
			cmd:    func(t *testing.T) *cobra.Command { return commandWithNamespace(t, true) },
			driver: config.HelmDriver,
		},
		{
			name:   "platform with namespace is allowed",
			cmd:    func(t *testing.T) *cobra.Command { return commandWithNamespace(t, true) },
			driver: config.PlatformDriver,
		},
		{
			name:   "docker without namespace flag is allowed",
			cmd:    func(t *testing.T) *cobra.Command { return &cobra.Command{Use: "test"} },
			driver: config.DockerDriver,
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
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateNamespaceForDriver(tt.cmd(t), tt.driver)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if !strings.Contains(err.Error(), "--namespace") || !strings.Contains(err.Error(), "docker") {
					t.Fatalf("error should mention --namespace and docker, got: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("expected no error, got: %v", err)
			}
		})
	}
}
