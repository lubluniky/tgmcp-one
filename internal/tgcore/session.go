package tgcore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/gotd/td/session"
)

// sessionFile is the gotd session storage of an account: the MTProto auth
// key, i.e. full access to the account. Unlike session.FileStorage it writes
// atomically and always with mode 0600, also over an existing file.
type sessionFile struct {
	path string
	mu   sync.Mutex
	// swept is set once the temporary files of an earlier process are gone.
	swept bool
	// syncHook replaces syncDir in tests.
	syncHook func(dir string) error
}

var _ session.Storage = (*sessionFile)(nil)

// sessionTempPattern names the temporary files of StoreSession, for
// os.CreateTemp and for filepath.Match.
const sessionTempPattern = ".session-*.tmp"

// sweepLocked removes the temporary files that a process which died in the
// middle of StoreSession left in the directory of the session: each holds an
// auth key and nothing would ever delete it. It runs before the first use of
// the storage and only once: StoreSession creates and removes its file under
// f.mu, and a data directory belongs to one daemon, so any such file found
// then is a leftover. f.mu must be held.
func (f *sessionFile) sweepLocked() {
	if f.swept {
		return
	}
	dir := filepath.Dir(f.path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		// Without a directory there is nothing to remove. After another
		// error the next call tries again.
		f.swept = errors.Is(err, os.ErrNotExist)
		return
	}
	f.swept = true
	for _, e := range entries {
		if match, _ := filepath.Match(sessionTempPattern, e.Name()); !match || !e.Type().IsRegular() {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			// Try again on the next call: the file is a credential.
			f.swept = false
		}
	}
}

// LoadSession implements session.Storage.
func (f *sessionFile) LoadSession(context.Context) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sweepLocked()
	data, err := os.ReadFile(f.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, session.ErrNotFound
	case err != nil:
		return nil, fmt.Errorf("read session: %w", err)
	case len(data) == 0:
		return nil, session.ErrNotFound
	}
	return data, nil
}

// StoreSession implements session.Storage. Empty data, which gotd stores on
// log out, removes the file.
func (f *sessionFile) StoreSession(_ context.Context, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sweepLocked()
	if len(data) == 0 {
		return f.removeLocked()
	}
	dir := filepath.Dir(f.path)
	tmp, err := os.CreateTemp(dir, sessionTempPattern)
	if err != nil {
		return fmt.Errorf("write session: %w", err)
	}
	tmpName := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("write session: %w", err)
	}
	// CreateTemp already uses 0600; be explicit, the file is a credential.
	if err := tmp.Chmod(0o600); err != nil {
		return fail(err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("write session: %w", err)
	}
	if err := os.Rename(tmpName, f.path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("write session: %w", err)
	}
	// The rename is durable only once the directory is written: until then a
	// power loss can bring back what was there before, no session or the
	// previous one, and the account would have to sign in again. The new
	// file is in place either way, so a failed sync is not a failure to
	// store the session.
	flush := syncDir
	if f.syncHook != nil {
		flush = f.syncHook
	}
	_ = flush(dir)
	return nil
}

// remove deletes the session file.
func (f *sessionFile) remove() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sweepLocked()
	return f.removeLocked()
}

func (f *sessionFile) removeLocked() error {
	if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove session: %w", err)
	}
	return nil
}

// errSessionUnreadable reports a session file that exists but could not be
// examined: it cannot be read (permissions, too many open files, an I/O
// error) or it was written by a newer version. The session in it may be
// perfectly valid, so it must never be treated as lost or replaced.
var errSessionUnreadable = errors.New("session file cannot be read")

// usable reports whether the file holds a session gotd can load. A missing
// file is usable: the client then creates a new key.
//
// The error wraps errSessionUnreadable if the file could not be examined;
// any other error means that its content is damaged.
func (f *sessionFile) usable(ctx context.Context) error {
	if _, err := f.LoadSession(ctx); err != nil && !errors.Is(err, session.ErrNotFound) {
		return fmt.Errorf("%w: %w", errSessionUnreadable, err)
	}
	loader := session.Loader{Storage: f}
	_, err := loader.Load(ctx)
	switch {
	case err == nil, errors.Is(err, session.ErrNotFound):
		return nil
	case errors.Is(err, session.ErrVersionUnsupported):
		return fmt.Errorf("%w: %w", errSessionUnreadable, err)
	}
	return err
}

// testServers reports whether the stored session was created on the Telegram
// test servers. ok is false if there is no session.
func (f *sessionFile) testServers(ctx context.Context) (test, ok bool) {
	loader := session.Loader{Storage: f}
	data, err := loader.Load(ctx)
	if err != nil || len(data.AuthKey) == 0 {
		return false, false
	}
	return data.Config.TestMode, true
}
