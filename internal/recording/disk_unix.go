//go:build unix

package recording

import "syscall"

// DirDisk reports the usage of the file system holding Path.
type DirDisk struct{ Path string }

// Usage returns the file system's size and the space available to unprivileged users.
func (d DirDisk) Usage() (total, free uint64, err error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(d.Path, &s); err != nil {
		return 0, 0, err
	}
	return s.Blocks * uint64(s.Bsize), s.Bavail * uint64(s.Bsize), nil
}
