//go:build windows

package daemon

import (
	"errors"
	"fmt"
	"os"
	"os/exec"

	"github.com/lubluniky/tgmcp-one/internal/config"
)

// startDetached starts `tgmcp serve` for the data directory as a background
// process that survives this one and its console. The returned channel
// receives the exit status of the process when it ends; the process is the
// daemon itself, and its PID is returned.
//
// Windows passes no extra file descriptors to a child, so the daemon is a
// direct child here and is waited for; the relays of the other systems (see
// spawn_unix.go) have no counterpart.
func startDetached(paths config.Paths) (<-chan startResult, int, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, 0, fmt.Errorf("locate the tgmcp binary: %w", err)
	}
	logFile, err := openLogFile(paths.LogFile())
	if err != nil {
		return nil, 0, fmt.Errorf("open the log file: %w", err)
	}
	defer logFile.Close()

	cmd := exec.Command(exe, "serve", "--no-browser", "--data-dir", paths.Home)
	cmd.Stdin = nil // the null device
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	// Not the directory the CLI happened to be called from, which the daemon
	// would keep busy.
	cmd.Dir = paths.Home
	cmd.SysProcAttr = detachedProcess()
	if err := cmd.Start(); err != nil {
		return nil, 0, err
	}
	pid := cmd.Process.Pid
	result := make(chan startResult, 1)
	// Wait also collects the process if it ends while this one still runs,
	// as the long-lived stdio bridge does.
	go func() {
		code := 0
		if err := cmd.Wait(); err != nil {
			code = 1
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) && exitErr.ExitCode() >= 0 {
				code = exitErr.ExitCode()
			}
		}
		result <- startResult{code: code}
	}()
	return result, pid, nil
}

// Relay does nothing on Windows: the daemon is started directly.
func Relay() (code int, relayed bool) { return 0, false }

// ReportExit does nothing on Windows: the process that started the daemon
// waits for it.
func ReportExit(int) {}

// startReady does nothing on Windows.
func startReady() {}
