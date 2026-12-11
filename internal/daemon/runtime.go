package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/lubluniky/tgmcp-one/internal/config"
)

// healthTimeout bounds the check that a daemon found in a runtime file
// answers.
const healthTimeout = 2 * time.Second

// ReadRuntime returns the runtime of the daemon running on the data
// directory, after checking that it answers on /healthz and proves there that
// it is the daemon that wrote the runtime file (Client.Health). It returns
// ErrNotRunning if no daemon runs.
//
// A program that merely listens on the address of a stale runtime file is not
// a daemon: the caller gets ErrNotRunning, and nothing but the challenge of
// the health check is ever sent to it.
func ReadRuntime(ctx context.Context, paths config.Paths) (*Runtime, error) {
	rt, err := loadRuntime(paths.RuntimeFile())
	if err != nil {
		return nil, err
	}
	// A daemon that crashed leaves its file behind. Its port may belong to
	// another program by now, so the process is checked before the port.
	if !processAlive(rt.PID) {
		return nil, fmt.Errorf("%w (stale runtime file of process %d)", ErrNotRunning, rt.PID)
	}
	healthCtx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	if _, err := rt.Client().Health(healthCtx); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, errNotTheDaemon) {
			return nil, fmt.Errorf("%w (stale runtime file: the program that answers at %s is not the tgmcp daemon)", ErrNotRunning, rt.URL)
		}
		return nil, fmt.Errorf("%w (process %d does not answer at %s)", ErrNotRunning, rt.PID, rt.URL)
	}
	return rt, nil
}

// loadRuntime reads a runtime file. A missing or unusable file means that no
// daemon runs.
func loadRuntime(path string) (*Runtime, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotRunning
	}
	if err != nil {
		return nil, fmt.Errorf("read the runtime file: %w", err)
	}
	var rt Runtime
	if err := json.Unmarshal(data, &rt); err != nil || rt.URL == "" || rt.PID <= 0 {
		return nil, fmt.Errorf("%w (unusable runtime file %s)", ErrNotRunning, path)
	}
	return &rt, nil
}

// writeRuntime writes the runtime file atomically, so that a reader never
// sees a partial file, and with mode 0600 from the start: it holds secrets.
func writeRuntime(path string, rt *Runtime) error {
	data, err := json.MarshalIndent(rt, "", "  ")
	if err != nil {
		return err
	}
	// os.CreateTemp creates the file with mode 0600.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".runtime-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// stopPoll is how often Stop looks whether the daemon is gone.
const stopPoll = 50 * time.Millisecond

// Stop asks the running daemon to shut down and waits until it has released
// the data directory, so that another daemon can be started right away. The
// wait is bounded by ctx. It returns ErrNotRunning if no daemon runs.
func Stop(ctx context.Context, paths config.Paths) error {
	rt, err := ReadRuntime(ctx, paths)
	if err != nil {
		return err
	}
	if err := rt.Client().Shutdown(ctx); err != nil {
		return fmt.Errorf("ask the tgmcp daemon to stop: %w", err)
	}
	ticker := time.NewTicker(stopPoll)
	defer ticker.Stop()
	for {
		if hasStopped(paths, rt) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the tgmcp daemon (process %d) is still shutting down: %w", rt.PID, ctx.Err())
		case <-ticker.C:
		}
	}
}

// hasStopped reports whether the daemon described by rt is gone: its process
// ended, or it removed its runtime file, which is the last thing it does
// before it gives up the lock.
func hasStopped(paths config.Paths, rt *Runtime) bool {
	if !processAlive(rt.PID) {
		return true
	}
	current, err := loadRuntime(paths.RuntimeFile())
	return err != nil || current.PID != rt.PID || !current.StartedAt.Equal(rt.StartedAt)
}
