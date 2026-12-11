//go:build !windows

package daemon

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lubluniky/tgmcp-one/internal/config"
)

// # Why the daemon is started through two relays
//
// The daemon must outlive the process that starts it. A session of its own
// (detachedProcess) saves it from the signals of a terminal, but not from a
// program that cleans up after the process it runs: some MCP hosts look at
// the process table every second, remember every process that has an
// ancestor in the tree of the agent they started, and kill all of them when
// the agent ends — also the ones that have left the tree since. A daemon
// started by the stdio bridge of such an agent died with it, without a line
// in the log.
//
// So the daemon must never be seen below the process that starts it, not
// even for a moment. The start goes through two short-lived processes of the
// same binary:
//
//	caller → relay 1 → relay 2 → daemon
//
// Relay 1 starts relay 2 and ends at once. Relay 2 waits until relay 1 is
// gone, which makes it an orphan outside the tree of the caller, then starts
// the daemon and ends at once as well. At no single moment is there a chain
// of living processes from the daemon up to the caller, and the two moments
// in which one relay could be seen below another are apart by less than the
// interval of such a watcher.
//
// Nobody can wait for a daemon started this way, so it tells how its start
// went through a pipe that the relays pass on: an exit status if it ends
// before it is ready (ReportExit), the end of the pipe when it is ready
// (startReady) or was killed.

const (
	// envRelay holds how many relays are still to run before the daemon
	// proper, see Relay; envRelayParent the PID of the relay before this one.
	envRelay       = "TGMCP_START_RELAY"
	envRelayParent = "TGMCP_START_RELAY_PARENT"
	// envStartFD holds the number of the file descriptor through which the
	// daemon reports its start.
	envStartFD = "TGMCP_START_FD"
	// startFD is that number in every process of the chain: the first of
	// exec.Cmd.ExtraFiles.
	startFD = 3

	// relays is how many processes stand between the caller and the daemon.
	relays = 2
	// relayWait bounds the wait of a relay for the end of the one before it,
	// which ends at once.
	relayWait = 5 * time.Second
	// startReportMax bounds what is read from the pipe: an exit status.
	startReportMax = 32
)

// startDetached starts `tgmcp serve` for the data directory as a background
// process that survives this one, its terminal and whatever cleans up after
// it; see the comment at the top of this file. The returned channel receives
// what became of the daemon: its exit status if it ended before it was
// ready, -1 once it is ready or was killed. The process of the daemon is not
// known here, so 0 is returned for it.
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
	report, reportTo, err := os.Pipe()
	if err != nil {
		return nil, 0, err
	}
	// This process must not keep the writing end: the pipe ends when the
	// last process of the chain lets go of it.
	defer reportTo.Close()

	cmd := exec.Command(exe, "serve", "--no-browser", "--data-dir", paths.Home)
	cmd.Stdin = nil // the null device
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	// Not the directory the CLI happened to be called from, which the daemon
	// would keep busy.
	cmd.Dir = paths.Home
	cmd.ExtraFiles = []*os.File{reportTo}
	cmd.Env = append(withoutEnv(os.Environ(), envRelay, envRelayParent, envStartFD),
		envRelay+"="+strconv.Itoa(relays),
		envStartFD+"="+strconv.Itoa(startFD),
	)
	cmd.SysProcAttr = detachedProcess()
	if err := cmd.Start(); err != nil {
		_ = report.Close()
		return nil, 0, err
	}
	result := make(chan startResult, 1)
	go func() {
		defer report.Close()
		// The first relay ends at once; the pipe ends when the daemon is
		// ready or gone.
		relayErr := cmd.Wait()
		raw, _ := io.ReadAll(io.LimitReader(report, startReportMax))
		result <- startResult{code: startCode(raw, relayErr)}
	}()
	return result, 0, nil
}

// startCode reads the result of a start from what the pipe held and from how
// the first relay ended.
func startCode(report []byte, relayErr error) int {
	if code, err := strconv.Atoi(strings.TrimSpace(string(report))); err == nil && code >= 0 {
		return code
	}
	if relayErr == nil {
		return -1
	}
	// A relay that could not do its part.
	var exitErr *exec.ExitError
	if errors.As(relayErr, &exitErr) && exitErr.ExitCode() > 0 {
		return exitErr.ExitCode()
	}
	return 1
}

// Relay is called first thing by the tgmcp binary. In a process that
// startDetached started as a relay it starts the next process of the chain
// and reports true with the exit code: the caller must then end at once. In
// every other process it does nothing and reports false.
func Relay() (code int, relayed bool) {
	// Take the pipe over before anything else can be started: its variable
	// and its descriptor belong to this process alone.
	startFile()
	left, err := strconv.Atoi(os.Getenv(envRelay))
	if err != nil || left <= 0 {
		return 0, false
	}
	if err := relay(left); err != nil {
		fmt.Fprintf(os.Stderr, "tgmcp: start the daemon in the background: %v\n", err)
		ReportExit(1)
		return 1, true
	}
	return 0, true
}

func relay(left int) error {
	// Leave the process tree of the caller before starting anything: this
	// process is an orphan once the relay that started it has ended.
	if parent, err := strconv.Atoi(os.Getenv(envRelayParent)); err == nil && parent > 1 {
		deadline := time.Now().Add(relayWait)
		for os.Getppid() == parent && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate the tgmcp binary: %w", err)
	}
	// Before the environment is copied: startFile takes its variable out.
	report := startFile()

	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	env := withoutEnv(os.Environ(), envRelay, envRelayParent, envStartFD)
	if left > 1 {
		env = append(env, envRelay+"="+strconv.Itoa(left-1), envRelayParent+"="+strconv.Itoa(os.Getpid()))
	}
	if report != nil {
		cmd.ExtraFiles = []*os.File{report}
		env = append(env, envStartFD+"="+strconv.Itoa(startFD))
	}
	cmd.Env = env
	cmd.SysProcAttr = detachedProcess()
	if err := cmd.Start(); err != nil {
		return err
	}
	// Not waited for: this process ends now, and the next one must not be
	// its child for longer than that takes.
	return cmd.Process.Release()
}

// startPipe is the writing end of the pipe through which a daemon started in
// the background reports its start; nil in every other process.
var startPipe struct {
	mu   sync.Mutex
	once sync.Once
	f    *os.File
}

// startFile returns the pipe, taking it over from the environment the first
// time: no process started later inherits the variable or the descriptor.
func startFile() *os.File {
	startPipe.once.Do(func() {
		fd, err := strconv.Atoi(os.Getenv(envStartFD))
		_ = os.Unsetenv(envStartFD)
		if err != nil || fd < 3 {
			return
		}
		// Only a pipe is taken: a variable that strayed into the environment
		// of another process must not make it close a file of its own.
		var st syscall.Stat_t
		if err := syscall.Fstat(fd, &st); err != nil || st.Mode&syscall.S_IFMT != syscall.S_IFIFO {
			return
		}
		syscall.CloseOnExec(fd)
		startPipe.f = os.NewFile(uintptr(fd), "start report")
	})
	return startPipe.f
}

// ReportExit tells the process that started this daemon in the background
// with which status it ends. It is called right before the process exits; it
// does nothing in a daemon that got ready, and in any other process.
func ReportExit(code int) {
	f := startFile()
	if f == nil {
		return
	}
	startPipe.mu.Lock()
	defer startPipe.mu.Unlock()
	// Fails on a pipe that startReady closed: nobody listens then.
	if _, err := f.WriteString(strconv.Itoa(code) + "\n"); err == nil {
		_ = f.Close()
	}
}

// startReady tells the process that started this daemon in the background
// that it can be found through its runtime file: it closes the pipe.
func startReady() {
	f := startFile()
	if f == nil {
		return
	}
	startPipe.mu.Lock()
	defer startPipe.mu.Unlock()
	_ = f.Close()
}

// withoutEnv returns the environment without the variables of the given
// names.
func withoutEnv(env []string, names ...string) []string {
	kept := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		drop := false
		for _, n := range names {
			if name == n {
				drop = true
				break
			}
		}
		if !drop {
			kept = append(kept, kv)
		}
	}
	return kept
}
