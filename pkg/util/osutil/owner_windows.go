//go:build windows

package osutil

import "io/fs"

// fileOwner reports no owner: Windows has no uid and gid, and no sudo.
func fileOwner(fs.FileInfo) (uid, gid int, ok bool) {
	return 0, 0, false
}
