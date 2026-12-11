//go:build !windows

package daemon

import (
	"errors"
	"os"
	"syscall"
)

// lockFile is the single-instance lock of a data directory. The kernel drops
// it when the process ends, however it ends.
type lockFile struct {
	f *os.File
}

// acquireLock takes the exclusive lock, or fails with ErrAlreadyRunning if
// another process holds it. The file is never removed: unlinking a lock file
// would let two processes lock two different files of the same name.
func acquireLock(path string) (*lockFile, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrAlreadyRunning
		}
		return nil, err
	}
	return &lockFile{f: f}, nil
}

// release gives the lock up.
func (l *lockFile) release() {
	_ = l.f.Close()
}
