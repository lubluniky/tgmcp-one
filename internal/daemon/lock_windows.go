//go:build windows

package daemon

import (
	"errors"
	"syscall"
)

// errSharingViolation is ERROR_SHARING_VIOLATION: the file is open in another
// process that does not share it.
const errSharingViolation = syscall.Errno(32)

// lockFile is the single-instance lock of a data directory: a file opened
// without sharing, which Windows closes when the process ends.
type lockFile struct {
	handle syscall.Handle
}

// acquireLock opens the lock file exclusively, or fails with
// ErrAlreadyRunning if another process has it open.
func acquireLock(path string) (*lockFile, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		if errors.Is(err, errSharingViolation) {
			return nil, ErrAlreadyRunning
		}
		return nil, err
	}
	return &lockFile{handle: handle}, nil
}

// release gives the lock up.
func (l *lockFile) release() {
	_ = syscall.CloseHandle(l.handle)
}
