package certs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/loft-sh/vcluster/pkg/util/osutil"
	"gotest.tools/assert"
)

func TestPKIBackupsAreRestrictedToOwner(t *testing.T) {
	skipWithoutPOSIXModes(t)
	pkiPath := filepath.Join(t.TempDir(), "pki")
	assert.NilError(t, os.MkdirAll(filepath.Join(pkiPath, "etcd"), 0o700))
	assert.NilError(t, os.WriteFile(filepath.Join(pkiPath, ServerCAKeyName), []byte("key"), 0o600))
	assert.NilError(t, os.WriteFile(filepath.Join(pkiPath, "etcd", "ca.key"), []byte("key"), 0o600))

	backupDir, err := backupPKI(pkiPath)
	assert.NilError(t, err)
	// the startup sweep walks pkiBackupsDir, so backups must land below it
	assert.Equal(t, filepath.Dir(backupDir), pkiBackupsDir(pkiPath))

	// a new backup is owner-only already
	assertPerm(t, backupDir, osutil.OwnerOnlyDirMode)
	assertPerm(t, filepath.Join(backupDir, "etcd"), osutil.OwnerOnlyDirMode)
	assertPerm(t, filepath.Join(backupDir, ServerCAKeyName), osutil.OwnerOnlyFileMode)

	// a backup made by an older version has 0755 directories and 0644 keys
	for _, dir := range []string{pkiBackupsDir(pkiPath), backupDir, filepath.Join(backupDir, "etcd")} {
		assert.NilError(t, os.Chmod(dir, 0o755))
	}
	for _, file := range []string{filepath.Join(backupDir, ServerCAKeyName), filepath.Join(backupDir, "etcd", "ca.key")} {
		assert.NilError(t, os.Chmod(file, 0o644))
	}

	assert.NilError(t, osutil.RestrictTreeToOwner(pkiBackupsDir(pkiPath)))

	assertPerm(t, pkiBackupsDir(pkiPath), osutil.OwnerOnlyDirMode)
	assertPerm(t, backupDir, osutil.OwnerOnlyDirMode)
	assertPerm(t, filepath.Join(backupDir, "etcd"), osutil.OwnerOnlyDirMode)
	assertPerm(t, filepath.Join(backupDir, ServerCAKeyName), osutil.OwnerOnlyFileMode)
	assertPerm(t, filepath.Join(backupDir, "etcd", "ca.key"), osutil.OwnerOnlyFileMode)
}
