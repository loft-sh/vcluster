//go:build !windows

package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/loft-sh/vcluster/pkg/cli/flags"
	"github.com/loft-sh/vcluster/pkg/util/osutil"
	"gotest.tools/v3/assert"
)

func TestEnsureVClusterJoinToken(t *testing.T) {
	const existingToken = "existing-token-written-by-an-older-cli"

	tests := []struct {
		name string
		// existingMode is the mode of a token already on disk; 0 means none
		existingMode os.FileMode
		create       bool
		// wantToken is the expected token; empty means a newly generated one
		wantToken   string
		wantMissing bool
	}{
		{
			name:   "new token is owner-only",
			create: true,
		},
		{
			// vcluster delete reads the token this way
			name:         "existing world-readable token is tightened on read",
			existingMode: 0o644,
			create:       false,
			wantToken:    existingToken,
		},
		{
			// vcluster delete treats this as nothing to clean up in the platform
			name:        "missing token without create",
			create:      false,
			wantMissing: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// FixFileOwnershipUnderSudo must not act if the tests run under sudo
			t.Setenv("SUDO_USER", "")

			globalFlags := &flags.GlobalFlags{Config: filepath.Join(t.TempDir(), "config.json")}
			tokenPath := filepath.Join(filepath.Dir(globalFlags.Config), "docker", "vclusters", "my-vcluster", "token.txt")
			// vcluster create makes this directory before it writes the token
			assert.NilError(t, os.MkdirAll(filepath.Dir(tokenPath), 0o755))
			if tt.existingMode != 0 {
				assert.NilError(t, os.WriteFile(tokenPath, []byte(existingToken), tt.existingMode))
				assert.NilError(t, os.Chmod(tokenPath, tt.existingMode))
			}

			token, err := ensureVClusterJoinToken(globalFlags, "my-vcluster", tt.create)

			if tt.wantMissing {
				assert.Assert(t, os.IsNotExist(err), "want a not-exist error, got %v", err)
				_, statErr := os.Stat(tokenPath)
				assert.Assert(t, os.IsNotExist(statErr), "no token may be created without create")
				return
			}
			assert.NilError(t, err)

			if tt.wantToken == "" {
				assert.Equal(t, len(token), 64)
			} else {
				assert.Equal(t, token, tt.wantToken)
			}

			onDisk, err := os.ReadFile(tokenPath)
			assert.NilError(t, err)
			assert.Equal(t, string(onDisk), token, "the returned token must be the one on disk")

			info, err := os.Stat(tokenPath)
			assert.NilError(t, err)
			assert.Equal(t, info.Mode().Perm(), osutil.OwnerOnlyFileMode)
		})
	}
}
