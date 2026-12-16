//go:build !windows

package osutil

import (
	"io/fs"
	"syscall"
)

// fileOwner returns the uid and gid that own the file described by info.
func fileOwner(info fs.FileInfo) (uid, gid int, ok bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}

	return int(stat.Uid), int(stat.Gid), true
}
