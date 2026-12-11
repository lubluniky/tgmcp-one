//go:build unix

package writetools

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// TestOpenRegularDoesNotBlockOnFIFO checks that a named pipe is refused
// without being opened: opening it for reading would block until somebody
// writes to it.
func TestOpenRegularDoesNotBlockOnFIFO(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "pipe")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))

	done := make(chan error, 1)
	go func() {
		_, _, err := openAnyFile(fifo)
		done <- err
	}()
	select {
	case err := <-done:
		require.Error(t, err)
		assert.True(t, toolkit.IsUserError(err))
		assert.Contains(t, err.Error(), "not a regular file")
	case <-time.After(5 * time.Second):
		t.Fatal("openRegular blocks on a named pipe")
	}
}
