package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/lubluniky/tgmcp-one/internal/config"
)

const (
	// startTimeout bounds the wait for a daemon started in the background.
	startTimeout = 20 * time.Second
	// startPoll is how often the new daemon is looked for.
	startPoll = 100 * time.Millisecond
	// restartDelay is how long a daemon that lost the race for the data
	// directory waits for the winner before another start is attempted.
	restartDelay = time.Second
	// readyGrace is how long a daemon that went quiet without an exit status
	// is still looked for before it counts as gone.
	readyGrace = time.Second
	// maxLogFile is the size above which the background log is rotated to
	// <path>.1 when a daemon is started.
	maxLogFile = 10 << 20
	// logTail is how much of the log an error about a failed start quotes.
	logTail = 4 << 10
)

// EnsureRunning returns the runtime of the running daemon, starting one in the
// background (detached, logging to config.Paths.LogFile) if none runs.
//
// It is safe to call from several processes at once: the lock of the data
// directory lets one daemon win, and every caller finds that one.
func EnsureRunning(ctx context.Context, paths config.Paths) (*Runtime, error) {
	rt, err := ReadRuntime(ctx, paths)
	if err == nil || !errors.Is(err, ErrNotRunning) {
		return rt, err
	}
	// Do not leave a daemon behind for a caller that already gave up.
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Errors quote the log from here on: what this start wrote.
	var logOffset int64
	if st, err := os.Stat(paths.LogFile()); err == nil && st.Size() <= maxLogFile {
		logOffset = st.Size()
	}

	deadline := time.Now().Add(startTimeout)
	var (
		// started receives what became of the daemon this call started, while
		// one is on its way; startedPID is its process where that is known.
		started    <-chan startResult
		startedPID int
		// nextStart is when another daemon may be started.
		nextStart time.Time
		// silentAt is when the daemon of this call went quiet without an
		// exit status: it is ready, and found below, or it was killed.
		silentAt time.Time
	)
	for {
		if started == nil && silentAt.IsZero() && !time.Now().Before(nextStart) {
			started, startedPID, err = startDetached(paths)
			if err != nil {
				return nil, fmt.Errorf("start the tgmcp daemon: %w", err)
			}
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case res := <-started:
			started = nil
			switch {
			case res.code == ExitCodeAlreadyRunning:
				// Another daemon holds the data directory: one that another
				// caller started a moment ago, or an old one that is still
				// shutting down. Look for it for a while before trying again.
				nextStart = time.Now().Add(restartDelay)
			case res.code >= 0:
				return nil, startFailure(paths, logOffset, fmt.Sprintf("the tgmcp daemon exited at once (exit status %d)", res.code))
			default:
				silentAt = time.Now()
			}
		case <-time.After(startPoll):
		}

		rt, err := ReadRuntime(ctx, paths)
		switch {
		case err == nil:
			// A start of this call that is still on its way is not left
			// behind: it would take the data directory if the daemon found
			// here stopped in the meantime, and come up as a second daemon
			// after the caller has moved on. It ends at once, or it is the
			// daemon found.
			if started == nil || rt.PID == startedPID || time.Now().After(deadline) {
				return rt, nil
			}
			continue
		case !errors.Is(err, ErrNotRunning):
			return nil, err
		}
		if !silentAt.IsZero() && time.Since(silentAt) > readyGrace {
			return nil, startFailure(paths, logOffset, "the tgmcp daemon ended before it was ready")
		}
		if time.Now().After(deadline) {
			return nil, startFailure(paths, logOffset, fmt.Sprintf("the tgmcp daemon did not come up within %s", startTimeout))
		}
	}
}

// startResult is what became of a daemon that this process started in the
// background.
type startResult struct {
	// code is the exit status of a daemon that ended before it was ready. It
	// is -1 when none was reported: the daemon is ready, or it was killed.
	code int
}

// openLogFile opens the log of background daemons for appending, private to
// the user, starting a new file when it grew too large.
func openLogFile(path string) (*os.File, error) {
	if st, err := os.Stat(path); err == nil && st.Size() > maxLogFile {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	// The mode of OpenFile applies to a new file only.
	if err := f.Chmod(0o600); err != nil && !errors.Is(err, errors.ErrUnsupported) {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// startFailure builds the error for a daemon that did not start, with the end
// of what it logged.
func startFailure(paths config.Paths, logOffset int64, reason string) error {
	tail := readLogTail(paths.LogFile(), logOffset)
	if tail == "" {
		return fmt.Errorf("%s; see %s", reason, paths.LogFile())
	}
	return fmt.Errorf("%s. Last lines of %s:\n%s", reason, paths.LogFile(), tail)
}

// readLogTail returns the end of the log file, from offset on.
func readLogTail(path string, offset int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	if offset > st.Size() {
		offset = 0
	}
	if st.Size()-offset > logTail {
		offset = st.Size() - logTail
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return ""
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}
