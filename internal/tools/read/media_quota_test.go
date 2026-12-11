package readtools

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// checkDownloadQuota asks whether a download fits and takes no room: the
// reservation is given back at once.
func checkDownloadQuota(dir, name string, size, limit int64) error {
	release, err := reserveDownload(dir, name, size, limit)
	if err == nil {
		release()
	}
	return err
}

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

// TestDownloadQuotaCountsDownloadsInProgress checks that the quota holds for
// calls that run at the same time: a download takes its room when it is let
// through, not when its bytes reach the disk.
func TestDownloadQuotaCountsDownloadsInProgress(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, size int) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), make([]byte, size), 0o600))
	}
	write("old.bin", 400)

	// Eight downloads of 200 bytes start together and none has written yet:
	// there is room for three.
	const calls, fit = 8, 3
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		admitted = map[string]func(){}
		refused  []error
	)
	for i := range calls {
		wg.Go(func() {
			name := fmt.Sprintf("new%d.bin", i)
			release, err := reserveDownload(dir, name, 200, 1000)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				refused = append(refused, err)
				return
			}
			admitted[name] = release
		})
	}
	wg.Wait()
	require.Len(t, admitted, fit, "downloads let through at the same time")
	require.Len(t, refused, calls-fit)
	for _, err := range refused {
		require.True(t, toolkit.IsUserError(err))
		require.Contains(t, err.Error(), "downloads in progress will add")
		require.Contains(t, err.Error(), "was not downloaded")
	}

	// What a download in progress has written is covered by its reservation
	// and not counted a second time; a download that ends gives its room back,
	// and what it saved is then counted from the disk.
	var names []string
	for name := range admitted {
		names = append(names, name)
	}
	finished, failed, running := names[0], names[1], names[2]
	write(finished, 200)
	admitted[finished]()
	admitted[failed]()
	write(running+".part", 150)
	require.NoError(t, checkDownloadQuota(dir, "next.bin", 200, 1000), "the room of the failed download is free again")
	require.Error(t, checkDownloadQuota(dir, "next.bin", 201, 1000))

	admitted[running]()
	require.NoError(t, os.Remove(filepath.Join(dir, running+".part")))
	require.NoError(t, checkDownloadQuota(dir, "next.bin", 400, 1000))
	require.Empty(t, pendingDownloads, "no reservation is left behind")
}
