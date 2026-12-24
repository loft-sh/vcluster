package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/loft-sh/log"
	"gotest.tools/v3/assert"
)

// fakeDocker puts a docker script first in PATH. It hands out a new subnet for each probe
// network, and fails the first $failures creates that use --subnet with $message. It returns
// a function that lists the docker commands that were run.
func fakeDocker(t *testing.T, failures int, message string) func() []string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake docker command is a shell script")
	}

	dir := t.TempDir()
	script := `#!/bin/sh
echo "$*" >> "$FAKE_DOCKER_DIR/calls"
case "$*" in
"network create --subnet "*)
  n=$(grep -c -e '^network create --subnet' "$FAKE_DOCKER_DIR/calls")
  if [ "$n" -le "$FAKE_DOCKER_FAILURES" ]; then echo "$FAKE_DOCKER_MESSAGE" >&2; exit 1; fi ;;
"network inspect "*--format*)
  echo "172.$(grep -c -e '--format' "$FAKE_DOCKER_DIR/calls").0.0/16" ;;
"network inspect "*) exit 1 ;;
esac
`
	assert.NilError(t, os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_DOCKER_DIR", dir)
	t.Setenv("FAKE_DOCKER_FAILURES", strconv.Itoa(failures))
	t.Setenv("FAKE_DOCKER_MESSAGE", message)

	return func() []string {
		out, err := os.ReadFile(filepath.Join(dir, "calls"))
		assert.NilError(t, err)
		return strings.Split(strings.TrimSpace(string(out)), "\n")
	}
}

func callsWithPrefix(calls []string, prefix string) []string {
	matches := []string{}
	for _, call := range calls {
		if strings.HasPrefix(call, prefix) {
			matches = append(matches, call)
		}
	}
	return matches
}

func TestCreateNetwork(t *testing.T) {
	const (
		dockerOverlap = "Error response from daemon: invalid pool request: Pool overlaps with other one on this address space"
		podmanOverlap = "Error: subnet 172.1.0.0/16 is already used on the host or by another config"
	)

	tests := []struct {
		name        string
		failures    int
		message     string
		wantErr     string
		wantCreates int
	}{
		{name: "first subnet is free", wantCreates: 1},
		{name: "retries when docker reports an overlap", failures: 2, message: dockerOverlap, wantCreates: 3},
		{name: "retries when podman reports an overlap", failures: 1, message: podmanOverlap, wantCreates: 2},
		{name: "stops after the maximum number of attempts", failures: 100, message: dockerOverlap, wantErr: "Pool overlaps", wantCreates: createNetworkMaxAttempts},
		{name: "does not retry other errors", failures: 1, message: "permission denied", wantErr: "permission denied", wantCreates: 1},
		{name: "accepts a network created by another process", failures: 1, message: "network with name vcluster.test already exists", wantCreates: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := fakeDocker(t, tt.failures, tt.message)

			err := createNetwork(t.Context(), "vcluster.test", log.Discard)
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
			} else {
				assert.NilError(t, err)
			}

			// every attempt has to use a newly discovered, explicit subnet
			creates := callsWithPrefix(calls(), "network create --subnet ")
			assert.Equal(t, len(creates), tt.wantCreates)
			for i, create := range creates {
				assert.Equal(t, create, "network create --subnet 172."+strconv.Itoa(i+1)+".0.0/16 vcluster.test")
			}

			// no probe network may be left behind
			assert.Equal(t, len(callsWithPrefix(calls(), "network create vcluster.test-probe-")), tt.wantCreates)
			assert.Equal(t, len(callsWithPrefix(calls(), "network rm vcluster.test-probe-")), tt.wantCreates)
		})
	}
}
