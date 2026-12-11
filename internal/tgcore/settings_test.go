package tgcore

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/session"
)

func TestParseProxy(t *testing.T) {
	spec, err := parseProxy("")
	require.NoError(t, err)
	require.Nil(t, spec, "no proxy")

	spec, err = parseProxy("socks5://127.0.0.1:1080")
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1:1080", spec.addr)
	require.Nil(t, spec.auth)

	spec, err = parseProxy("socks5://user:p%40ss@proxy.example.com:9050")
	require.NoError(t, err)
	require.Equal(t, "proxy.example.com:9050", spec.addr)
	require.Equal(t, "user", spec.auth.User)
	require.Equal(t, "p@ss", spec.auth.Password)

	spec, err = parseProxy("socks5h://[::1]:1080/")
	require.NoError(t, err)
	require.Equal(t, "[::1]:1080", spec.addr)

	dial, err := spec.dialFunc()
	require.NoError(t, err)
	require.NotNil(t, dial)

	for _, bad := range []string{
		"127.0.0.1:1080",              // no scheme
		"http://127.0.0.1:8080",       // unsupported scheme
		"socks5://127.0.0.1",          // no port
		"socks5://:1080",              // no host
		"socks5://127.0.0.1:99999",    // bad port
		"socks5://127.0.0.1:1080/x",   // path
		"socks5://127.0.0.1:1080?a=b", // query
		"socks5://user:pa ss@%zz:1",   // unparsable
	} {
		_, err := parseProxy(bad)
		require.Error(t, err, bad)
		require.Contains(t, err.Error(), "socks5://", "the error says what is expected: %s", bad)
	}

	// The error must not repeat the password.
	_, err = parseProxy("socks5://user:hunter2@%zz:1")
	require.Error(t, err)
	require.NotContains(t, err.Error(), "hunter2")
}

func TestBuildTransport(t *testing.T) {
	tr, err := buildTransport(netConfig{})
	require.NoError(t, err)
	require.False(t, tr.list.Test)
	require.Zero(t, tr.dc)
	require.Nil(t, tr.resolver, "the default resolver is used without a proxy")

	tr, err = buildTransport(netConfig{testDC: true, proxy: "socks5://127.0.0.1:1080"})
	require.NoError(t, err)
	require.True(t, tr.list.Test)
	require.Equal(t, testDCID, tr.dc)
	require.NotNil(t, tr.resolver)

	_, err = buildTransport(netConfig{proxy: "ftp://x"})
	require.Error(t, err)
}

func TestDeviceConfigLeaksNothing(t *testing.T) {
	d := deviceConfig("1.2.3")
	require.Equal(t, "tgmcp", d.DeviceModel)
	require.Equal(t, "1.2.3", d.AppVersion)
	require.Contains(t, []string{"macOS", "Linux", "Windows", "FreeBSD", "Unknown"}, d.SystemVersion)
	require.Equal(t, "dev", deviceConfig("").AppVersion)

	if host, err := os.Hostname(); err == nil && len(host) > 3 {
		for _, v := range []string{d.DeviceModel, d.SystemVersion, d.AppVersion} {
			require.False(t, strings.Contains(strings.ToLower(v), strings.ToLower(host)))
		}
	}
}

func TestSessionFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	f := &sessionFile{path: filepath.Join(dir, "session.json")}

	_, err := f.LoadSession(ctx)
	require.ErrorIs(t, err, session.ErrNotFound)
	require.NoError(t, f.usable(ctx), "no session yet is fine")

	require.NoError(t, f.StoreSession(ctx, []byte(`{"Version":1}`)))
	info, err := os.Stat(f.path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	// An existing file with loose permissions is replaced by a private one.
	require.NoError(t, os.Chmod(f.path, 0o644))
	require.NoError(t, f.StoreSession(ctx, []byte(`{"Version":1,"Data":{}}`)))
	info, err = os.Stat(f.path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	data, err := f.LoadSession(ctx)
	require.NoError(t, err)
	require.Equal(t, `{"Version":1,"Data":{}}`, string(data))
	require.NoError(t, f.usable(ctx))

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1, "no temporary file is left behind")

	// gotd stores empty data on log out.
	require.NoError(t, f.StoreSession(ctx, nil))
	_, err = os.Stat(f.path)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, f.remove(), "removing a missing file is fine")

	require.NoError(t, os.WriteFile(f.path, []byte("{broken"), 0o600))
	require.Error(t, f.usable(ctx))
	require.NoError(t, os.WriteFile(f.path, nil, 0o600))
	_, err = f.LoadSession(ctx)
	require.ErrorIs(t, err, session.ErrNotFound, "an empty file is no session")
}
