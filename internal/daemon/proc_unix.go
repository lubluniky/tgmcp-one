//go:build !windows

package daemon

import (
	"errors"
	"syscall"
)

// detachedProcess makes a child process survive the terminal and the process
// that started it: it gets its own session, so it receives neither the
// signals of the terminal (Ctrl-C) nor its hang-up.
func detachedProcess() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// processAlive reports whether a process with the PID exists.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	// EPERM: the process exists but belongs to another user.
	return err == nil || errors.Is(err, syscall.EPERM)
}
