package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/loft-sh/log"
	"github.com/loft-sh/vcluster/pkg/cli/flags"
	"github.com/loft-sh/vcluster/pkg/util/osutil"
	"gotest.tools/v3/assert"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

const (
	defaultContextName = "my-vcluster"
)

func TestExchangeContextName(t *testing.T) {
	vclusterName := "vcluster-name"
	namespace := "default"
	defaultContext := &clientcmdapi.Config{
		Clusters: map[string]*clientcmdapi.Cluster{
			defaultContextName: {Server: "foo"},
		},
		AuthInfos: map[string]*clientcmdapi.AuthInfo{
			defaultContextName: {
				Token: "foo",
			},
		},
		Contexts: map[string]*clientcmdapi.Context{
			defaultContextName: {
				Cluster:  defaultContextName,
				AuthInfo: defaultContextName,
			},
		},
		CurrentContext: defaultContextName,
	}
	testTable := []struct {
		config         *clientcmdapi.Config
		expectedConfig *clientcmdapi.Config
		desc           string
		newContextName string
	}{
		{
			desc:           "KubeConfigContextName specified",
			newContextName: "new-context",
			config:         defaultContext.DeepCopy(),
			expectedConfig: &clientcmdapi.Config{
				Clusters: map[string]*clientcmdapi.Cluster{
					"new-context": {Server: "foo"},
				},
				AuthInfos: map[string]*clientcmdapi.AuthInfo{
					"new-context": {
						Token: "foo",
					},
				},
				Contexts: map[string]*clientcmdapi.Context{
					"new-context": {
						Cluster:  "new-context",
						AuthInfo: "new-context",
					},
				},
				CurrentContext: "new-context",
			},
		},
		{
			desc:           "KubeConfigContextName same as default",
			newContextName: defaultContextName,
			config:         defaultContext.DeepCopy(),
			expectedConfig: &clientcmdapi.Config{
				Clusters: map[string]*clientcmdapi.Cluster{
					defaultContextName: {Server: "foo"},
				},
				AuthInfos: map[string]*clientcmdapi.AuthInfo{
					defaultContextName: {
						Token: "foo",
					},
				},
				Contexts: map[string]*clientcmdapi.Context{
					defaultContextName: {
						Cluster:  defaultContextName,
						AuthInfo: defaultContextName,
					},
				},
				CurrentContext: defaultContextName,
			},
		},
	}

	for _, testCase := range testTable {
		cmd := &connectHelm{
			GlobalFlags: &flags.GlobalFlags{
				Namespace: namespace,
			},
			ConnectOptions: &ConnectOptions{
				KubeConfigContextName: testCase.newContextName,
			},
		}
		assert.NilError(t, cmd.exchangeContextName(testCase.config, vclusterName))
		newConfig := testCase.config.DeepCopy()

		assert.DeepEqual(t, newConfig, testCase.expectedConfig)
	}
}

func TestPortForwardServer(t *testing.T) {
	tests := []struct {
		name           string
		server         string
		localPort      int
		expectedServer string
		expectedPort   string
	}{
		{
			name:           "server with explicit port",
			server:         "https://example.com:443",
			localPort:      10443,
			expectedServer: "https://localhost:10443",
			expectedPort:   "443",
		},
		{
			name:           "server without explicit port",
			server:         "https://example.com",
			localPort:      10443,
			expectedServer: "https://localhost:10443",
			expectedPort:   "8443",
		},
		{
			name:           "http server without explicit port",
			server:         "http://example.com",
			localPort:      10080,
			expectedServer: "http://localhost:10080",
			expectedPort:   "8443",
		},
		{
			name:           "ipv6 server with explicit port",
			server:         "https://[2001:db8::1]:9443",
			localPort:      10443,
			expectedServer: "https://localhost:10443",
			expectedPort:   "9443",
		},
		{
			name:           "server with path",
			server:         "https://example.com:443/prefix",
			localPort:      10443,
			expectedServer: "https://localhost:10443",
			expectedPort:   "443",
		},
		{
			name:           "server with path and no explicit port",
			server:         "https://example.com/prefix/deeper",
			localPort:      10443,
			expectedServer: "https://localhost:10443",
			expectedPort:   "8443",
		},
		{
			name:           "server with query and user info",
			server:         "https://user:pw@example.com:443/prefix?foo=bar",
			localPort:      10443,
			expectedServer: "https://localhost:10443",
			expectedPort:   "443",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, port, err := portForwardServer(tt.server, tt.localPort)
			assert.NilError(t, err)
			assert.Equal(t, server, tt.expectedServer)
			assert.Equal(t, port, tt.expectedPort)
		})
	}
}

func TestPortForwardServerInvalid(t *testing.T) {
	_, _, err := portForwardServer("example.com", 10443)
	assert.Error(t, err, "unexpected server in kubeconfig: example.com")
}

// TestWriteKubeConfigToFileIsOwnerOnly covers the --kube-config branch the
// helm, docker and platform connect drivers share: it holds admin credentials.
func TestWriteKubeConfigToFileIsOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no POSIX file modes")
	}
	// FixFileOwnershipUnderSudo must not act if the tests run under sudo
	t.Setenv("SUDO_USER", "")

	kubeConfig := clientcmdapi.NewConfig()
	kubeConfig.Clusters["my-vcluster"] = &clientcmdapi.Cluster{Server: "https://127.0.0.1:8443"}
	kubeConfig.AuthInfos["my-vcluster"] = &clientcmdapi.AuthInfo{Token: "admin-token"}
	kubeConfig.Contexts["my-vcluster"] = &clientcmdapi.Context{Cluster: "my-vcluster", AuthInfo: "my-vcluster"}
	kubeConfig.CurrentContext = "my-vcluster"

	// a kubeconfig an older CLI left world-readable and writable; os.WriteFile
	// alone would keep that mode
	path := filepath.Join(t.TempDir(), "kubeconfig.yaml")
	assert.NilError(t, os.WriteFile(path, []byte("old"), 0o600))
	assert.NilError(t, os.Chmod(path, 0o666))

	options := &ConnectOptions{KubeConfig: path, UpdateCurrent: false, Server: "https://127.0.0.1:8443"}
	err := writeKubeConfig(kubeConfig, "my-vcluster", options, &flags.GlobalFlags{}, false, log.Discard)
	assert.NilError(t, err)

	info, err := os.Stat(path)
	assert.NilError(t, err)
	assert.Equal(t, info.Mode().Perm(), osutil.OwnerOnlyFileMode)

	want, err := clientcmd.Write(*kubeConfig)
	assert.NilError(t, err)
	got, err := os.ReadFile(path)
	assert.NilError(t, err)
	assert.Equal(t, string(got), string(want))
}
