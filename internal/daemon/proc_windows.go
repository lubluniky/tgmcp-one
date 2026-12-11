//go:build windows

package daemon

import "syscall"

// detachedProcessFlag is DETACHED_PROCESS: the child gets no console.
const detachedProcessFlag = 0x00000008

// detachedProcess makes a child process survive the console and the process
// that started it.
func detachedProcess() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: detachedProcessFlag | syscall.CREATE_NEW_PROCESS_GROUP,
	}
}

// processAlive reports whether a process with the PID may exist. Windows has
// no cheap check, so the health check that follows decides.
func processAlive(pid int) bool {
	return pid > 0
}
