//go:build unix

package upstream

import (
	"os"
	"syscall"
)

// openNoFollow refuses to open a symlink at the final path component.
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
}

// ownedByUs reports whether the file belongs to the current user or root.
func ownedByUs(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return int(st.Uid) == os.Getuid() || st.Uid == 0
}
