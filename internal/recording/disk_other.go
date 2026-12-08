//go:build !unix

package recording

import "errors"

// DirDisk reports the usage of the file system holding Path (Unix only).
type DirDisk struct{ Path string }

// Usage is not implemented on this platform.
func (d DirDisk) Usage() (total, free uint64, err error) {
	return 0, 0, errors.New("disk usage is only implemented on Unix")
}
