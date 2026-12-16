package osutil

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"k8s.io/klog/v2"
)

const (
	// OwnerOnlyFileMode is the mode for files that hold credentials, such as
	// kubeconfigs, tokens and private keys. clientcmd and kubeadm use the same.
	OwnerOnlyFileMode os.FileMode = 0o600
	// OwnerOnlyDirMode is the mode for directories that hold credential files.
	OwnerOnlyDirMode os.FileMode = 0o700
)

// WriteOwnerOnlyFile writes data to path so that only the owner can read and
// write it.
func WriteOwnerOnlyFile(path string, data []byte) error {
	if err := os.WriteFile(path, data, OwnerOnlyFileMode); err != nil {
		return err
	}

	return chmodOwnerOnly(path, OwnerOnlyFileMode)
}

// RestrictFileToOwner makes an existing file readable and writable only by
// its owner.
func RestrictFileToOwner(path string) error {
	return chmodOwnerOnly(path, OwnerOnlyFileMode)
}

// MkdirAllOwnerOnly creates dir and any missing parents, and makes dir
// accessible only to its owner, also when it already exists. Parents that
// already exist keep their mode.
func MkdirAllOwnerOnly(dir string) error {
	if err := os.MkdirAll(dir, OwnerOnlyDirMode); err != nil {
		return err
	}

	return chmodOwnerOnly(dir, OwnerOnlyDirMode)
}

// RestrictTreeToOwner makes dir, every directory below it and every regular
// file below it accessible only to their owner. Symlinks are not followed.
func RestrictTreeToOwner(dir string) error {
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if !errors.Is(err, fs.ErrPermission) {
				return err
			}

			klog.Warningf("Could not read %s to restrict its permissions: %v", path, err)
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		switch {
		case d.IsDir():
			return chmodOwnerOnly(path, OwnerOnlyDirMode)
		case d.Type().IsRegular():
			return chmodOwnerOnly(path, OwnerOnlyFileMode)
		default:
			return nil
		}
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	return err
}

// chmod changes the mode of a path; tests replace it to simulate filesystems
// that reject chmod.
var chmod = os.Chmod

// chmodOwnerOnly sets mode on path. Tightening permissions is best effort and
// must not break a setup that worked before: when the chmod fails, the path
// keeps its mode and a warning is logged. That covers a path that belongs to
// another user (EPERM) and a filesystem that rejects chmod (ENOTSUP, EROFS),
// where a write may already have succeeded. Only a missing path is an error.
func chmodOwnerOnly(path string, mode os.FileMode) error {
	err := chmod(path, mode)
	if err == nil {
		return nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("set permissions of %s: %w", path, err)
	}

	klog.Warningf("Could not restrict permissions of %s to %#o: %v", path, mode, err)
	return nil
}
