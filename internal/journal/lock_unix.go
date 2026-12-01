//go:build unix

package journal

import (
	"os"
	"syscall"
)

// openNoFollow refuses to traverse a symlink in the final path component, so a
// planted link cannot redirect a plan or journal write.
func openNoFollow(path string, flag int, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(path, flag|syscall.O_NOFOLLOW, perm)
}

// lockExclusive takes an advisory exclusive lock on f. Separate opens in one
// process (and in other processes) contend, which is what admission needs.
func lockExclusive(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
}

func unlock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}
