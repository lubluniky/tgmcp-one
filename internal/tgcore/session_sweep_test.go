package tgcore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/session"
)

// dirNames returns the names of the entries of a directory, sorted.
func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

// A daemon that dies between creating the temporary file of a session and
// renaming it leaves a copy of the auth key that nothing deletes. The next
// daemon removes such files when it first uses the session storage of the
// account, and nothing else.
func TestStaleSessionTempFilesAreRemoved(t *testing.T) {
	ctx := context.Background()
	// first uses a fresh storage for the first time, in each way a daemon can.
	uses := map[string]func(t *testing.T, f *sessionFile){
		"load": func(t *testing.T, f *sessionFile) {
			data, err := f.LoadSession(ctx)
			require.NoError(t, err)
			require.Equal(t, "current", string(data))
		},
		"store": func(t *testing.T, f *sessionFile) {
			require.NoError(t, f.StoreSession(ctx, []byte("current")))
		},
		"usable": func(t *testing.T, f *sessionFile) {
			// The check an account makes before it starts a client.
			require.Error(t, f.usable(ctx), "the content of the test is not a session")
		},
	}
	for name, first := range uses {
		t.Run(name, func(t *testing.T) {
			accounts := t.TempDir()
			dir := filepath.Join(accounts, "one")
			other := filepath.Join(accounts, "two")
			for _, d := range []string{dir, other, filepath.Join(dir, ".session-dir.tmp")} {
				require.NoError(t, os.Mkdir(d, 0o700))
			}
			write := func(path string) {
				require.NoError(t, os.WriteFile(path, []byte("current"), 0o600))
			}
			for _, file := range []string{
				".session-1234567890.tmp", ".session-42.tmp", // left by a crash
				"session.json", "peers.db", ".pending", // the data of the account
				".state-1.tmp", "session-1.tmp", ".session-1.tmp.bak", ".session.tmp", // not the pattern
			} {
				write(filepath.Join(dir, file))
			}
			// Another account is not this storage's business.
			write(filepath.Join(other, ".session-7.tmp"))

			f := &sessionFile{path: filepath.Join(dir, "session.json")}
			first(t, f)

			require.Equal(t, []string{
				".pending", ".session-1.tmp.bak", ".session-dir.tmp", ".session.tmp", ".state-1.tmp",
				"peers.db", "session-1.tmp", "session.json",
			}, dirNames(t, dir))
			require.Equal(t, []string{".session-7.tmp"}, dirNames(t, other))

			// Only what an earlier process left is removed: later calls do not
			// look again.
			late := filepath.Join(dir, ".session-99.tmp")
			write(late)
			_, err := f.LoadSession(ctx)
			require.NoError(t, err)
			require.NoError(t, f.StoreSession(ctx, []byte("next")))
			require.FileExists(t, late)
		})
	}

	// An account that was never started has no directory yet.
	f := &sessionFile{path: filepath.Join(t.TempDir(), "missing", "session.json")}
	_, err := f.LoadSession(ctx)
	require.ErrorIs(t, err, session.ErrNotFound)
	require.NoError(t, f.remove())
}

// A rename survives a power loss only once the directory is written, so the
// directory of the session is synced after the new file is in place. A
// platform or a file system that cannot do it does not fail the store.
func TestStoreSessionSyncsTheDirectory(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	f := &sessionFile{path: filepath.Join(dir, "session.json")}
	var synced []string
	f.syncHook = func(d string) error {
		// By now the session is complete under its final name.
		data, err := os.ReadFile(f.path)
		require.NoError(t, err)
		synced = append(synced, d+": "+string(data))
		require.Equal(t, []string{"session.json"}, dirNames(t, dir), "the temporary file is still there")
		return errors.New("this file system cannot sync a directory")
	}
	for _, content := range []string{"first", "second"} {
		require.NoError(t, f.StoreSession(ctx, []byte(content)))
		data, err := f.LoadSession(ctx)
		require.NoError(t, err)
		require.Equal(t, content, string(data))
	}
	require.Equal(t, []string{dir + ": first", dir + ": second"}, synced)

	// Empty data is a log out: the file goes.
	require.NoError(t, f.StoreSession(ctx, nil))
	require.Empty(t, dirNames(t, dir))
	require.Len(t, synced, 2)

	// Without the hook the directory of this platform is synced.
	plain := &sessionFile{path: filepath.Join(dir, "session.json")}
	require.NoError(t, plain.StoreSession(ctx, []byte("third")))
	require.NoError(t, syncDir(dir))
	require.Equal(t, []string{"session.json"}, dirNames(t, dir))
}
