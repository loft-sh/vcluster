//go:build !windows

package osutil

import (
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"

	"gotest.tools/v3/assert"
)

func owner(t *testing.T, path string) (uid, gid int) {
	t.Helper()
	info, err := os.Stat(path)
	assert.NilError(t, err)
	stat := info.Sys().(*syscall.Stat_t)
	return int(stat.Uid), int(stat.Gid)
}

// sudoTarget returns a uid and gid that differ from path's current owner and
// that this process may chown to: anything as root, otherwise the own uid and
// another group the user belongs to.
func sudoTarget(t *testing.T, path string) (uid, gid int) {
	t.Helper()
	if os.Geteuid() == 0 {
		return 12345, 12345
	}

	_, currentGID := owner(t, path)
	groups, err := os.Getgroups()
	assert.NilError(t, err)
	for _, g := range groups {
		if g != currentGID {
			return os.Getuid(), g
		}
	}

	t.Skip("needs root or a user in more than one group to observe an ownership change")
	return 0, 0
}

// fakeSudo makes the process look like it runs under sudo, invoked by a user
// whose home is home.
func fakeSudo(t *testing.T, home string, uid, gid int) {
	t.Helper()
	t.Setenv("SUDO_UID", strconv.Itoa(uid))
	t.Setenv("SUDO_GID", strconv.Itoa(gid))
	t.Setenv("SUDO_USER", "invoking-user")

	saved := lookupUser
	lookupUser = func(name string) (*user.User, error) {
		assert.Equal(t, name, "invoking-user")
		return &user.User{Username: name, HomeDir: home}, nil
	}
	t.Cleanup(func() { lookupUser = saved })
}

func TestFixFileOwnershipUnderSudo(t *testing.T) {
	t.Run("file under the invoking user's home", func(t *testing.T) {
		home := t.TempDir()
		dir := filepath.Join(home, ".vcluster")
		path := filepath.Join(dir, "config.json")
		assert.NilError(t, MkdirAllOwnerOnly(dir))
		assert.NilError(t, WriteOwnerOnlyFile(path, []byte("{}")))
		uid, gid := sudoTarget(t, path)
		fakeSudo(t, home, uid, gid)

		FixFileOwnershipUnderSudo(path, StatBefore(path))

		gotUID, gotGID := owner(t, path)
		assert.Equal(t, gotUID, uid)
		assert.Equal(t, gotGID, gid)
		gotUID, gotGID = owner(t, dir)
		assert.Equal(t, gotUID, uid)
		assert.Equal(t, gotGID, gid)
		// ownership changes, the owner-only mode stays
		assertMode(t, path, OwnerOnlyFileMode)
	})

	// An earlier sudo run wrote these as this process; the cases differ in
	// whether the invoking user could read them before they were tightened.
	outsideHome := []struct {
		name     string
		mode     os.FileMode
		giveBack bool
	}{
		{name: "world-readable file from an older version", mode: 0o644, giveBack: true},
		{name: "world-writable file from an older version", mode: 0o666, giveBack: true},
		// the file's group is not the invoking user's group
		{name: "file readable to another group", mode: 0o640},
		// like kubeadm's /etc/kubernetes/admin.conf
		{name: "private file", mode: 0o600},
	}
	for _, tt := range outsideHome {
		t.Run("existing "+tt.name+" outside the invoking user's home", func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(t.TempDir(), "kubeconfig.yaml")
			assert.NilError(t, os.WriteFile(path, []byte("old"), tt.mode))
			assert.NilError(t, os.Chmod(path, tt.mode))
			wantUID, wantGID := owner(t, path)
			uid, gid := sudoTarget(t, path)
			fakeSudo(t, home, uid, gid)
			if tt.giveBack {
				wantUID, wantGID = uid, gid
			}

			assert.NilError(t, WriteFileForInvokingUser(path, []byte("{}")))

			gotUID, gotGID := owner(t, path)
			assert.Equal(t, gotUID, wantUID)
			assert.Equal(t, gotGID, wantGID)
			assertMode(t, path, OwnerOnlyFileMode)
		})
	}

	t.Run("existing token tightened on read outside the invoking user's home", func(t *testing.T) {
		home := t.TempDir()
		path := filepath.Join(t.TempDir(), "token.txt")
		assert.NilError(t, os.WriteFile(path, []byte("token"), 0o644))
		assert.NilError(t, os.Chmod(path, 0o644))
		uid, gid := sudoTarget(t, path)
		fakeSudo(t, home, uid, gid)

		before := StatBefore(path)
		assert.NilError(t, RestrictFileToOwner(path))
		FixFileOwnershipUnderSudo(path, before)

		gotUID, gotGID := owner(t, path)
		assert.Equal(t, gotUID, uid)
		assert.Equal(t, gotGID, gid)
		assertMode(t, path, OwnerOnlyFileMode)
	})

	t.Run("new file outside the invoking user's home", func(t *testing.T) {
		home := t.TempDir()
		dir := t.TempDir()
		path := filepath.Join(dir, "kubeconfig.yaml")
		wantDirUID, wantDirGID := owner(t, dir)
		uid, gid := sudoTarget(t, dir)
		fakeSudo(t, home, uid, gid)

		assert.NilError(t, WriteFileForInvokingUser(path, []byte("{}")))

		gotUID, gotGID := owner(t, path)
		assert.Equal(t, gotUID, uid)
		assert.Equal(t, gotGID, gid)
		assertMode(t, path, OwnerOnlyFileMode)
		// directories outside the home are never touched
		gotUID, gotGID = owner(t, dir)
		assert.Equal(t, gotUID, wantDirUID)
		assert.Equal(t, gotGID, wantDirGID)
	})

	t.Run("not running under sudo", func(t *testing.T) {
		home := t.TempDir()
		path := filepath.Join(home, "config.json")
		assert.NilError(t, WriteOwnerOnlyFile(path, []byte("{}")))
		wantUID, wantGID := owner(t, path)
		uid, gid := sudoTarget(t, path)
		fakeSudo(t, home, uid, gid)
		t.Setenv("SUDO_USER", "")

		FixFileOwnershipUnderSudo(path, FileBefore{})

		gotUID, gotGID := owner(t, path)
		assert.Equal(t, gotUID, wantUID)
		assert.Equal(t, gotGID, wantGID)
	})
}
