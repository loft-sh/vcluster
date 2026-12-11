package osutil

import (
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

// lookupUser resolves SUDO_USER; tests replace it to use a temporary home.
var lookupUser = user.Lookup

// FileBefore is the state of a file before this run wrote or tightened it.
// FixFileOwnershipUnderSudo uses it to decide whether the invoking user may
// have a file outside their home directory.
type FileBefore struct {
	exists bool
	// info is nil when the file exists but could not be inspected
	info fs.FileInfo
}

// StatBefore records the state of path. Call it before writing or tightening
// the file. Symlinks are followed, like the write and the chown that follow.
func StatBefore(path string) FileBefore {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return FileBefore{}
	}
	if err != nil {
		return FileBefore{exists: true}
	}

	return FileBefore{exists: true, info: info}
}

// WriteFileForInvokingUser writes data to path as an owner-only file, the way
// WriteOwnerOnlyFile does, and under sudo gives the file back to the invoking
// user where FixFileOwnershipUnderSudo allows it. Use it for files the user
// reads later without sudo, such as kubeconfigs, the CLI config and join
// tokens: owner-only and root-owned, they would be unreadable to that user.
func WriteFileForInvokingUser(path string, data []byte) error {
	before := StatBefore(path)

	err := WriteOwnerOnlyFile(path, data)
	if err != nil {
		return err
	}

	FixFileOwnershipUnderSudo(path, before)
	return nil
}

// FixFileOwnershipUnderSudo corrects ownership of a file when running under sudo,
// so the invoking user can still read it without sudo. Credential files are
// owner-only, so a root-owned one is unusable by that user. before is the state
// of the file from StatBefore, taken before this run wrote or tightened it.
//
// Under the invoking user's home directory (resolved via os/user from SUDO_USER),
// the file and its parent directory are always given to that user. This handles
// "sudo vcluster create" on a machine without ~/.kube/config, where both are
// created root-owned.
//
// Anywhere else (for example /tmp, /opt or the working directory), only the file
// is given to the invoking user, and only when that user could read it before:
// this run created it, or an earlier sudo run did and older versions left it
// readable to others or to the invoking user's group. A file that was private,
// such as /etc/kubernetes/admin.conf, a file of another user, and every
// directory outside the home keep their owner.
func FixFileOwnershipUnderSudo(filePath string, before FileBefore) {
	filePath, _ = filepath.Abs(filePath)

	sudoUID := os.Getenv("SUDO_UID")
	sudoGID := os.Getenv("SUDO_GID")
	sudoUser := os.Getenv("SUDO_USER")
	if sudoUID == "" || sudoGID == "" || sudoUser == "" {
		return
	}

	uid, err := strconv.Atoi(sudoUID)
	if err != nil {
		return
	}
	gid, err := strconv.Atoi(sudoGID)
	if err != nil {
		return
	}

	// Resolve the real user's home from the system user database (passwd/LDAP/
	// directory services). This avoids hardcoding /home or /Users and handles
	// non-standard home layouts.
	u, err := lookupUser(sudoUser)
	if err != nil || u.HomeDir == "" {
		return
	}

	if !strings.HasPrefix(filePath, u.HomeDir+string(os.PathSeparator)) {
		if readableBefore(before, gid) {
			_ = os.Chown(filePath, uid, gid)
		}
		return
	}

	_ = os.Chown(filePath, uid, gid)
	_ = os.Chown(filepath.Dir(filePath), uid, gid)
}

// readableBefore reports whether the invoking user, with primary group gid,
// could read the file before this run: it did not exist, or this process (root
// under sudo) owned it and it was readable to others or to that group.
func readableBefore(before FileBefore, gid int) bool {
	if !before.exists {
		return true
	}
	if before.info == nil {
		return false
	}

	ownerUID, ownerGID, ok := fileOwner(before.info)
	if !ok || ownerUID != os.Geteuid() {
		return false
	}

	perm := before.info.Mode().Perm()
	return perm&0o004 != 0 || (perm&0o040 != 0 && ownerGID == gid)
}
