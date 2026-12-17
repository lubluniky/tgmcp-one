package commands

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Exercise the packaged receiver without contacting T3, Telegram or any model.
func TestSignedLocalWake(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell stub")
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("Python not installed")
	}
	dir := t.TempDir()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	port := listener.Addr().(*net.TCPAddr).Port
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	cli := filepath.Join(dir, "fake-t3")
	require.NoError(t, os.WriteFile(cli, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > args\ncat > prompt\n"), 0700))
	key := strings.Repeat("a", 64)
	cfg, err := json.Marshal(map[string]any{"cli": cli, "port": port, "key": key, "threads": map[string]string{"uf": "example-thread"}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "test.json"), cfg, 0600))
	script, err := filepath.Abs("../../site/t3-hook.py")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cmd := exec.CommandContext(ctx, py, "-I", script, "test.json")
	cmd.Dir = dir
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
	require.Eventually(t, func() bool {
		conn, e := net.DialTimeout("tcp", address, 100*time.Millisecond)
		if e != nil {
			return false
		}
		conn.Close()
		return true
	}, 5*time.Second, 30*time.Millisecond)
	client := http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 3 * time.Second}
	at := time.Now()
	post := func(signer string, stamp time.Time) int {
		req, err := signedRequest(ctx, "http://"+address+"/wake/uf", "uf", signer, stamp)
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err)
		resp.Body.Close()
		return resp.StatusCode
	}
	require.Equal(t, 403, post("other", at))
	require.Equal(t, 403, post(key, at.Add(-time.Minute)))
	require.NoFileExists(t, filepath.Join(dir, "args"))
	require.Equal(t, 202, post(key, at))
	require.Equal(t, 409, post(key, at))
	args, err := os.ReadFile(filepath.Join(dir, "args"))
	require.NoError(t, err)
	require.Equal(t, "thread\nsend\nexample-thread\n-\n", string(args))
	msg, err := os.ReadFile(filepath.Join(dir, "prompt"))
	require.NoError(t, err)
	require.Contains(t, string(msg), `route "uf"`)
	require.NotContains(t, string(msg), key)
}
