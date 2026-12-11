package readtools

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// TestDownloadQuota checks that the download directory cannot grow past its
// limit: download_media is a read tool, so a read-only token could otherwise
// fill the disk.
func TestDownloadQuota(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, size int) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), make([]byte, size), 0o600))
	}
	write("a.bin", 400)
	write("b.bin", 400)
	// Directories and their content are not counted and do not break the check.
	require.NoError(t, os.Mkdir(filepath.Join(dir, "sub"), 0o700))

	require.NoError(t, checkDownloadQuota(dir, "new.bin", 200, 1000), "exactly at the limit is allowed")

	err := checkDownloadQuota(dir, "new.bin", 201, 1000)
	require.Error(t, err)
	require.True(t, toolkit.IsUserError(err), "the model must be told what happened")
	require.Contains(t, err.Error(), "was not downloaded")
	require.Contains(t, err.Error(), dir)

	// Downloading a message again replaces its file: the old copy and an
	// unfinished one do not count against the quota.
	write("a.bin.part", 300)
	require.NoError(t, checkDownloadQuota(dir, "a.bin", 600, 1000))
	require.Error(t, checkDownloadQuota(dir, "a.bin", 601, 1000))

	require.Error(t, checkDownloadQuota(filepath.Join(dir, "missing"), "x", 1, 1000), "an unreadable directory is an error, not a pass")
}
