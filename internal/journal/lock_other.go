//go:build !unix

package journal

import "os"

// Non-unix targets get no O_NOFOLLOW and no flock. Lstat checks in LoadPlan and
// maintenance still refuse symlinks and non-regular files, and the O_EXCL claim
// marker is atomic, so admission stays safe within one process; cross-process
// admission relies on that marker alone.
func openNoFollow(path string, flag int, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(path, flag, perm)
}

func lockExclusive(f *os.File) error { return nil }

func unlock(f *os.File) error { return nil }
