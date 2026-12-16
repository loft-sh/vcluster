//go:build !windows

package osutil

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"gotest.tools/v3/assert"
)

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	assert.NilError(t, err)
	assert.Equal(t, info.Mode().Perm(), want, path)
}

func TestWriteOwnerOnlyFile(t *testing.T) {
	dir := t.TempDir()

	t.Run("new file", func(t *testing.T) {
		path := filepath.Join(dir, "new.yaml")
		assert.NilError(t, WriteOwnerOnlyFile(path, []byte("secret")))
		assertMode(t, path, OwnerOnlyFileMode)
	})

	t.Run("existing world readable file", func(t *testing.T) {
		path := filepath.Join(dir, "existing.yaml")
		assert.NilError(t, os.WriteFile(path, []byte("old"), 0o644))
		assert.NilError(t, os.Chmod(path, 0o666))

		assert.NilError(t, WriteOwnerOnlyFile(path, []byte("secret")))

		assertMode(t, path, OwnerOnlyFileMode)
		content, err := os.ReadFile(path)
		assert.NilError(t, err)
		assert.Equal(t, string(content), "secret")
	})
}

func TestMkdirAllOwnerOnly(t *testing.T) {
	dir := t.TempDir()

	t.Run("new directory", func(t *testing.T) {
		path := filepath.Join(dir, "a", "b")
		assert.NilError(t, MkdirAllOwnerOnly(path))
		assertMode(t, path, OwnerOnlyDirMode)
	})

	t.Run("existing world writable directory", func(t *testing.T) {
		path := filepath.Join(dir, "existing")
		assert.NilError(t, os.Mkdir(path, 0o755))
		assert.NilError(t, os.Chmod(path, 0o777))

		assert.NilError(t, MkdirAllOwnerOnly(path))
		assertMode(t, path, OwnerOnlyDirMode)
	})
}

func TestRestrictTreeToOwner(t *testing.T) {
	t.Run("tightens directories and files", func(t *testing.T) {
		dir := t.TempDir()
		sub := filepath.Join(dir, "etcd")
		assert.NilError(t, os.Mkdir(sub, 0o755))
		key := filepath.Join(dir, "ca.key")
		nested := filepath.Join(sub, "ca.key")
		assert.NilError(t, os.WriteFile(key, []byte("k"), 0o644))
		assert.NilError(t, os.WriteFile(nested, []byte("k"), 0o644))
		assert.NilError(t, os.Chmod(dir, 0o777))
		assert.NilError(t, os.Chmod(sub, 0o777))
		assert.NilError(t, os.Chmod(key, 0o666))
		assert.NilError(t, os.Chmod(nested, 0o666))

		assert.NilError(t, RestrictTreeToOwner(dir))

		assertMode(t, dir, OwnerOnlyDirMode)
		assertMode(t, sub, OwnerOnlyDirMode)
		assertMode(t, key, OwnerOnlyFileMode)
		assertMode(t, nested, OwnerOnlyFileMode)
	})

	t.Run("does not follow symlinks", func(t *testing.T) {
		dir := t.TempDir()
		outside := filepath.Join(t.TempDir(), "outside")
		assert.NilError(t, os.WriteFile(outside, []byte("x"), 0o644))
		assert.NilError(t, os.Symlink(outside, filepath.Join(dir, "link")))

		assert.NilError(t, RestrictTreeToOwner(dir))
		assertMode(t, outside, 0o644)
	})

	t.Run("missing directory", func(t *testing.T) {
		assert.NilError(t, RestrictTreeToOwner(filepath.Join(t.TempDir(), "missing")))
	})
}

func TestChmodOwnerOnlyPathOfAnotherUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may change the mode of any path")
	}

	// "/" belongs to root. Passing its current mode keeps the call harmless
	// even if the chmod went through, but as a non-root user it fails with
	// EPERM, which must be tolerated.
	info, err := os.Stat("/")
	assert.NilError(t, err)
	assert.NilError(t, chmodOwnerOnly("/", info.Mode().Perm()))
}

func TestChmodOwnerOnlyIsBestEffort(t *testing.T) {
	tests := []struct {
		name    string
		err     error
		wantErr bool
	}{
		{name: "filesystem without chmod support", err: syscall.ENOTSUP},
		{name: "read-only filesystem", err: syscall.EROFS},
		{name: "path of another user", err: syscall.EPERM},
		{name: "missing path", err: syscall.ENOENT, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			saved := chmod
			chmod = func(name string, _ os.FileMode) error {
				return &fs.PathError{Op: "chmod", Path: name, Err: tt.err}
			}
			t.Cleanup(func() { chmod = saved })

			// the write itself succeeds, only tightening the mode fails
			path := filepath.Join(t.TempDir(), "ca.key")
			err := WriteOwnerOnlyFile(path, []byte("key"))
			if tt.wantErr {
				assert.ErrorIs(t, err, fs.ErrNotExist)
				return
			}
			assert.NilError(t, err)

			data, err := os.ReadFile(path)
			assert.NilError(t, err)
			assert.Equal(t, string(data), "key")
			assert.NilError(t, MkdirAllOwnerOnly(filepath.Join(t.TempDir(), "etcd")))
			assert.NilError(t, RestrictTreeToOwner(filepath.Dir(path)))
		})
	}
}
