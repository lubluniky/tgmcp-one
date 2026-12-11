//go:build !windows

package daemon

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// killSelf ends the helper daemon the way a cleanup of process trees does.
func killSelf() {
	_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	time.Sleep(time.Minute)
}

// parentOf returns the PID of the parent of a process.
func parentOf(t *testing.T, pid int) int {
	t.Helper()
	out, err := exec.Command("ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
	require.NoError(t, err)
	ppid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	require.NoError(t, err)
	return ppid
}

// TestBackgroundDaemonLeavesTheProcessTree: a daemon started in the
// background is no child of the process that started it, so that whatever
// kills the descendants of that process spares the daemon.
func TestBackgroundDaemonLeavesTheProcessTree(t *testing.T) {
	t.Setenv(envHelper, "1")
	paths := testPaths(t)
	t.Cleanup(func() { stopBackground(t, paths) })

	rt, err := EnsureRunning(context.Background(), paths)
	require.NoError(t, err)
	require.NotEqual(t, os.Getpid(), parentOf(t, rt.PID), "the daemon is not a child of its starter")

	// The daemon leads a session of its own, and so a process group.
	pgid, err := syscall.Getpgid(rt.PID)
	require.NoError(t, err)
	require.Equal(t, rt.PID, pgid)
}

// TestEnsureRunningReportsAKilledStart: a daemon that is killed before it is
// ready says nothing; the caller notices that it is gone and does not wait
// for the full timeout.
func TestEnsureRunningReportsAKilledStart(t *testing.T) {
	t.Setenv(envHelper, "1")
	t.Setenv(envHelperMode, "vanish")
	paths := testPaths(t)

	started := time.Now()
	_, err := EnsureRunning(context.Background(), paths)
	require.Error(t, err)
	require.Less(t, time.Since(started), startTimeout/2, "a daemon that is gone is not waited for")
	require.ErrorContains(t, err, "ended before it was ready")
	require.ErrorContains(t, err, "the helper daemon is about to be killed")
}

func TestStartCode(t *testing.T) {
	require.Equal(t, 4, startCode([]byte("4\n"), nil), "the daemon reported its exit status")
	require.Equal(t, 0, startCode([]byte("0\n"), nil))
	require.Equal(t, -1, startCode(nil, nil), "ready, or killed: nothing was reported")
	require.Equal(t, -1, startCode([]byte("-7\n"), nil))
	require.Equal(t, 1, startCode(nil, os.ErrInvalid), "a relay failed")
	require.Equal(t, 1, startCode([]byte("garbage"), os.ErrInvalid))
}

func TestWithoutEnv(t *testing.T) {
	env := []string{"A=1", "TGMCP_START_RELAY=2", "B=", "TGMCP_START_FD=3", "TGMCP_START_RELAYX=keep"}
	require.Equal(t, []string{"A=1", "B=", "TGMCP_START_RELAYX=keep"}, withoutEnv(env, envRelay, envStartFD))
}
