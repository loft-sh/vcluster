package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	snapshotapi "github.com/loft-sh/api/v5/pkg/snapshot"
	"github.com/loft-sh/log"
	"github.com/loft-sh/vcluster/pkg/cli/flags"
	"gotest.tools/v3/assert"
)

func TestResolveDockerVolumeName(t *testing.T) {
	tests := []struct {
		name         string
		vClusterName string
		logicalName  string
		expected     string
	}{
		{
			name:         "control plane var volume",
			vClusterName: "my-cluster",
			logicalName:  "cp.var",
			expected:     "vcluster.cp.my-cluster.var",
		},
		{
			name:         "control plane etc volume",
			vClusterName: "my-cluster",
			logicalName:  "cp.etc",
			expected:     "vcluster.cp.my-cluster.etc",
		},
		{
			name:         "worker node var volume",
			vClusterName: "my-cluster",
			logicalName:  "node.worker-0.var",
			expected:     "vcluster.node.my-cluster.worker-0.var",
		},
		{
			name:         "worker node etc volume",
			vClusterName: "test",
			logicalName:  "node.my-node.etc",
			expected:     "vcluster.node.test.my-node.etc",
		},
		{
			name:         "worker node name with dots",
			vClusterName: "test",
			logicalName:  "node.my.dotted.node.var",
			expected:     "vcluster.node.test.my.dotted.node.var",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := resolveDockerVolumeName(tt.vClusterName, tt.logicalName)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestDockerSnapshotMetadataRoundTrip(t *testing.T) {
	original := DockerSnapshotMetadata{
		Name:            "test-cluster",
		CreatedAt:       time.Date(2026, 4, 4, 12, 0, 0, 0, time.UTC),
		VClusterVersion: "v0.33.0",
		Volumes: []SnapshotVolume{
			{LogicalName: "cp.var", ArchivePath: "volumes/cp.var.tar"},
			{LogicalName: "cp.etc", ArchivePath: "volumes/cp.etc.tar"},
			{LogicalName: "node.worker-0.var", ArchivePath: "volumes/node.worker-0.var.tar"},
		},
		ConfigDir: "config",
		Nodes:     []string{"worker-0"},
	}

	data, err := json.Marshal(original)
	assert.NilError(t, err)

	var restored DockerSnapshotMetadata
	err = json.Unmarshal(data, &restored)
	assert.NilError(t, err)

	assert.Equal(t, original.Name, restored.Name)
	assert.Equal(t, original.VClusterVersion, restored.VClusterVersion)
	assert.Equal(t, original.ConfigDir, restored.ConfigDir)
	assert.Equal(t, len(original.Volumes), len(restored.Volumes))
	assert.Equal(t, len(original.Nodes), len(restored.Nodes))

	for i, vol := range original.Volumes {
		assert.Equal(t, vol.LogicalName, restored.Volumes[i].LogicalName)
		assert.Equal(t, vol.ArchivePath, restored.Volumes[i].ArchivePath)
	}
}

func TestAddBytesToTar(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)

	testData := []byte(`{"name": "test"}`)
	err := addBytesToTar(tw, "metadata.json", testData)
	assert.NilError(t, err)
	assert.NilError(t, tw.Close())

	// Read back and verify.
	tr := tar.NewReader(&buf)
	header, err := tr.Next()
	assert.NilError(t, err)
	assert.Equal(t, "metadata.json", header.Name)
	assert.Equal(t, int64(len(testData)), header.Size)

	readBack, err := io.ReadAll(tr)
	assert.NilError(t, err)
	assert.Equal(t, string(testData), string(readBack))
}

func TestAddDirToTar(t *testing.T) {
	// Create a temp directory with some files.
	tmpDir := t.TempDir()
	assert.NilError(t, os.WriteFile(filepath.Join(tmpDir, "vcluster.yaml"), []byte("test: true"), 0644))
	assert.NilError(t, os.MkdirAll(filepath.Join(tmpDir, "subdir"), 0755))
	assert.NilError(t, os.WriteFile(filepath.Join(tmpDir, "subdir", "nested.txt"), []byte("nested"), 0644))

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	err := addDirToTar(tw, tmpDir, "config")
	assert.NilError(t, err)
	assert.NilError(t, tw.Close())

	// Verify archive contents.
	tr := tar.NewReader(&buf)
	files := make(map[string]string)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		assert.NilError(t, err)
		if !header.FileInfo().IsDir() {
			data, err := io.ReadAll(tr)
			assert.NilError(t, err)
			files[header.Name] = string(data)
		}
	}

	assert.Equal(t, "test: true", files["config/vcluster.yaml"])
	assert.Equal(t, "nested", files["config/subdir/nested.txt"])
}

func TestRestoreDockerMetadataParsing(t *testing.T) {
	// Build a minimal snapshot archive in memory.
	metadata := DockerSnapshotMetadata{
		Name:      "test-cluster",
		CreatedAt: time.Now().UTC(),
		Volumes:   []SnapshotVolume{},
		ConfigDir: "config",
	}
	metaBytes, err := json.MarshalIndent(metadata, "", "  ")
	assert.NilError(t, err)

	var archiveBuf bytes.Buffer
	gw := gzip.NewWriter(&archiveBuf)
	tw := tar.NewWriter(gw)

	err = addBytesToTar(tw, "metadata.json", metaBytes)
	assert.NilError(t, err)
	assert.NilError(t, tw.Close())
	assert.NilError(t, gw.Close())

	// Parse it back.
	gr, err := gzip.NewReader(&archiveBuf)
	assert.NilError(t, err)

	tr := tar.NewReader(gr)
	header, err := tr.Next()
	assert.NilError(t, err)
	assert.Equal(t, "metadata.json", header.Name)

	data, err := io.ReadAll(tr)
	assert.NilError(t, err)

	var parsed DockerSnapshotMetadata
	err = json.Unmarshal(data, &parsed)
	assert.NilError(t, err)
	assert.Equal(t, "test-cluster", parsed.Name)
}

// fakeDocker puts a docker CLI on the PATH that runs the given shell script.
func fakeDocker(t *testing.T, script string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake docker CLI is a shell script")
	}

	binDir := t.TempDir()
	assert.NilError(t, os.WriteFile(filepath.Join(binDir, "docker"), []byte("#!/bin/sh\n"+script), 0755))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestSnapshotDockerFailedExportKeepsEarlierSnapshot(t *testing.T) {
	// The control plane container exists but is stopped, and every volume export fails.
	fakeDocker(t, `case "$1" in
inspect) echo false ;;
run) echo "no space left on device" >&2; exit 1 ;;
esac
`)

	dir := t.TempDir()
	snapshotPath := filepath.Join(dir, "snapshot.tar.gz")
	assert.NilError(t, os.WriteFile(snapshotPath, []byte("earlier snapshot"), 0644))

	globalFlags := &flags.GlobalFlags{Config: filepath.Join(t.TempDir(), "config.json")}
	err := SnapshotDocker(t.Context(), globalFlags, &snapshotapi.Options{SnapshotTempDir: t.TempDir()}, "test", snapshotPath, log.Discard)
	assert.ErrorContains(t, err, "failed to export volume")

	content, err := os.ReadFile(snapshotPath)
	assert.NilError(t, err)
	assert.Assert(t, string(content) == "earlier snapshot", "the earlier snapshot should be left alone")

	entries, err := os.ReadDir(dir)
	assert.NilError(t, err)
	assert.Equal(t, 1, len(entries), "the partial archive should be removed")
}

// writeTestSnapshot writes a snapshot whose metadata lists the etc and var volumes of the
// control plane, but which only contains the given ones. Each holds its own name as content.
func writeTestSnapshot(t *testing.T, volumes ...string) string {
	t.Helper()

	metaBytes, err := json.Marshal(DockerSnapshotMetadata{
		Name: "test",
		Volumes: []SnapshotVolume{
			{LogicalName: "cp.etc", ArchivePath: "volumes/cp.etc.tar"},
			{LogicalName: "cp.var", ArchivePath: "volumes/cp.var.tar"},
		},
	})
	assert.NilError(t, err)

	var archive bytes.Buffer
	gw := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gw)
	assert.NilError(t, addBytesToTar(tw, "metadata.json", metaBytes))
	for _, volume := range volumes {
		assert.NilError(t, addBytesToTar(tw, "volumes/cp."+volume+".tar", []byte(volume)))
	}
	assert.NilError(t, addBytesToTar(tw, "config/vcluster.yaml", []byte("test: true")))
	assert.NilError(t, tw.Close())
	assert.NilError(t, gw.Close())

	snapshotPath := filepath.Join(t.TempDir(), "snapshot.tar.gz")
	assert.NilError(t, os.WriteFile(snapshotPath, archive.Bytes(), 0644))
	return snapshotPath
}

func TestRestoreDockerImportsVolumes(t *testing.T) {
	// Store what is piped into each volume. $5 is the "<volume>:/data" argument of docker run.
	imported := t.TempDir()
	t.Setenv("IMPORTED", imported)
	fakeDocker(t, `case "$1" in
inspect) exit 1 ;;
run) cat >"$IMPORTED/${5%%:*}" ;;
esac
`)

	// The metadata has no vCluster version, so the restore stops before creating the cluster.
	globalFlags := &flags.GlobalFlags{Config: filepath.Join(t.TempDir(), "config.json")}
	err := RestoreDocker(t.Context(), globalFlags, writeTestSnapshot(t, "etc", "var"), "", nil, t.TempDir(), log.Discard)
	assert.ErrorContains(t, err, "snapshot does not contain a vCluster version")

	for _, volume := range []string{"etc", "var"} {
		content, err := os.ReadFile(filepath.Join(imported, getControlPlaneVolumeName("test", volume)))
		assert.NilError(t, err)
		assert.Equal(t, volume, string(content))
	}
	config, err := os.ReadFile(filepath.Join(filepath.Dir(globalFlags.Config), "docker", "vclusters", "test", "vcluster.yaml"))
	assert.NilError(t, err)
	assert.Equal(t, "test: true", string(config))
}

func TestRestoreDockerRejectsMissingVolumes(t *testing.T) {
	// No control plane container exists yet, and volume imports succeed.
	dockerCalls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("DOCKER_CALLS", dockerCalls)
	fakeDocker(t, `echo "$*" >>"$DOCKER_CALLS"
case "$1" in
inspect) exit 1 ;;
run) cat >/dev/null ;;
esac
`)

	snapshotPath := writeTestSnapshot(t, "etc")

	globalFlags := &flags.GlobalFlags{Config: filepath.Join(t.TempDir(), "config.json")}
	err := RestoreDocker(t.Context(), globalFlags, snapshotPath, "", nil, t.TempDir(), log.Discard)
	assert.ErrorContains(t, err, "snapshot is incomplete, missing volumes: cp.var")

	calls, err := os.ReadFile(dockerCalls)
	assert.NilError(t, err)
	for call := range strings.Lines(string(calls)) {
		assert.Assert(t, !strings.HasPrefix(call, "volume ") && !strings.HasPrefix(call, "run "),
			"no volume should be created or imported, got: docker %s", call)
	}
	_, err = os.Stat(filepath.Join(filepath.Dir(globalFlags.Config), "docker", "vclusters", "test"))
	assert.Assert(t, os.IsNotExist(err), "no config directory should be created")
}

func TestSnapshotDockerDestination(t *testing.T) {
	const earlier = "earlier snapshot"

	tests := []struct {
		name string
		// setup prepares the directory and returns the snapshot path passed to the command.
		setup func(t *testing.T, dir string) string
		// expectedFile is the regular file that should hold the new snapshot.
		expectedFile string
		expectedMode os.FileMode
		expectedLink string
		expectedErr  string
	}{
		{
			name: "keeps restricted permissions",
			setup: func(t *testing.T, dir string) string {
				path := filepath.Join(dir, "snapshot.tar.gz")
				assert.NilError(t, os.WriteFile(path, []byte(earlier), 0600))
				return path
			},
			expectedFile: "snapshot.tar.gz",
			expectedMode: 0600,
		},
		{
			name: "keeps permissions wider than the umask and ignores those of a stale partial file",
			setup: func(t *testing.T, dir string) string {
				path := filepath.Join(dir, "snapshot.tar.gz")
				assert.NilError(t, os.WriteFile(path, []byte(earlier), 0600))
				assert.NilError(t, os.Chmod(path, 0666))
				assert.NilError(t, os.WriteFile(path+".partial", []byte("stale"), 0600))
				return path
			},
			expectedFile: "snapshot.tar.gz",
			expectedMode: 0666,
		},
		{
			name: "writes through a symlink",
			setup: func(t *testing.T, dir string) string {
				assert.NilError(t, os.Mkdir(filepath.Join(dir, "backups"), 0755))
				assert.NilError(t, os.WriteFile(filepath.Join(dir, "backups", "real.tar.gz"), []byte(earlier), 0600))
				link := filepath.Join(dir, "latest.tar.gz")
				assert.NilError(t, os.Symlink(filepath.Join("backups", "real.tar.gz"), link))
				return link
			},
			expectedFile: filepath.Join("backups", "real.tar.gz"),
			expectedMode: 0600,
			expectedLink: "latest.tar.gz",
		},
		{
			name: "creates the missing target of a symlink",
			setup: func(t *testing.T, dir string) string {
				assert.NilError(t, os.Mkdir(filepath.Join(dir, "backups"), 0755))
				link := filepath.Join(dir, "latest.tar.gz")
				assert.NilError(t, os.Symlink(filepath.Join("backups", "real.tar.gz"), link))
				return link
			},
			expectedFile: filepath.Join("backups", "real.tar.gz"),
			expectedLink: "latest.tar.gz",
		},
		{
			name: "rejects a symlink loop",
			setup: func(t *testing.T, dir string) string {
				link := filepath.Join(dir, "loop.tar.gz")
				assert.NilError(t, os.Symlink("loop.tar.gz", link))
				return link
			},
			expectedErr: "too many levels of symbolic links",
		},
		{
			name: "rejects a directory",
			setup: func(_ *testing.T, dir string) string {
				return dir
			},
			expectedErr: "is not a regular file",
		},
		{
			name: "rejects a read-only file",
			setup: func(t *testing.T, dir string) string {
				if os.Geteuid() == 0 {
					t.Skip("root can write to read-only files")
				}
				path := filepath.Join(dir, "snapshot.tar.gz")
				assert.NilError(t, os.WriteFile(path, []byte(earlier), 0400))
				return path
			},
			expectedErr: "permission denied",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The control plane container exists but is stopped, and volume exports succeed.
			fakeDocker(t, `case "$1" in
inspect) echo false ;;
run) echo data ;;
esac
`)

			dir := t.TempDir()
			snapshotPath := tt.setup(t, dir)

			globalFlags := &flags.GlobalFlags{Config: filepath.Join(t.TempDir(), "config.json")}
			err := SnapshotDocker(t.Context(), globalFlags, &snapshotapi.Options{SnapshotTempDir: t.TempDir()}, "test", snapshotPath, log.Discard)
			if tt.expectedErr != "" {
				assert.ErrorContains(t, err, tt.expectedErr)
				return
			}
			assert.NilError(t, err)

			file := filepath.Join(dir, tt.expectedFile)
			info, err := os.Lstat(file)
			assert.NilError(t, err)
			assert.Assert(t, info.Mode().IsRegular())
			if tt.expectedMode != 0 {
				assert.Equal(t, tt.expectedMode, info.Mode().Perm())
			}

			content, err := os.ReadFile(file)
			assert.NilError(t, err)
			assert.Assert(t, bytes.HasPrefix(content, []byte{0x1f, 0x8b}), "the file should hold the new gzip archive")

			if tt.expectedLink != "" {
				info, err := os.Lstat(filepath.Join(dir, tt.expectedLink))
				assert.NilError(t, err)
				assert.Assert(t, info.Mode()&os.ModeSymlink != 0, "the symlink should be left in place")
			}

			_, err = os.Stat(file + ".partial")
			assert.Assert(t, os.IsNotExist(err), "the partial archive should be gone")
		})
	}
}
