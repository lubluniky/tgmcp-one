package daemon

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/config"
)

// testLoginLink is a login link with a token that tests look for in places
// where it must not be.
const (
	testLinkToken = "SECRETtokenOfTheTest0123456789ab"
	testLoginLink = "http://127.0.0.1:8484/auth/exchange?token=" + testLinkToken
)

// launcherFiles returns the launcher files of the data directory.
func launcherFiles(t *testing.T, paths config.Paths) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(paths.Home, launcherPattern))
	require.NoError(t, err)
	sort.Strings(names)
	return names
}

func TestWriteLauncher(t *testing.T) {
	paths := testPaths(t)
	path, err := WriteLauncher(paths, testLoginLink)
	require.NoError(t, err)

	// A private file directly in the private data directory.
	require.True(t, filepath.IsAbs(path))
	require.Equal(t, paths.Home, filepath.Dir(path))
	require.Equal(t, ".html", filepath.Ext(path), "the system opens it with the browser")
	requireMode(t, path, 0o600)
	requireMode(t, paths.Home, 0o700)
	require.Equal(t, []string{path}, launcherFiles(t, paths))
	// Its name tells nothing about the link.
	require.NotContains(t, path, testLinkToken)

	// The page goes to the link by itself and offers it as a plain link; it
	// runs no script and loads nothing.
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	page := string(data)
	require.Contains(t, page, `<meta http-equiv="refresh" content="0; url=`+testLoginLink+`">`)
	require.Contains(t, page, `<a href="`+testLoginLink+`" rel="noreferrer">`)
	require.Contains(t, page, `<meta name="referrer" content="no-referrer">`)
	require.NotContains(t, page, "<script")
	require.Equal(t, 2, strings.Count(page, testLinkToken))

	// Every launcher has its own name.
	other, err := WriteLauncher(paths, testLoginLink)
	require.NoError(t, err)
	require.NotEqual(t, path, other)
}

func TestWriteLauncherEscapesTheLink(t *testing.T) {
	paths := testPaths(t)
	path, err := WriteLauncher(paths, `http://127.0.0.1:8484/auth/exchange?token=a&x="><script>alert(1)</script>`)
	require.NoError(t, err)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(data), "<script")
	require.NotContains(t, string(data), `x=">`)
	require.Contains(t, string(data), "token=a&amp;x=&#34;&gt;&lt;script&gt;")

	// Only links a browser is meant to follow are written at all.
	for _, link := range []string{
		"", "file:///etc/passwd", "javascript:alert(1)", "/auth/exchange?token=x", "127.0.0.1:8484/auth/exchange",
		" http://127.0.0.1:8484/auth/exchange?token=x", "http:///auth/exchange?token=x", "data:text/html,x",
	} {
		_, err := WriteLauncher(paths, link)
		require.Error(t, err, "link %q", link)
	}
	require.Len(t, launcherFiles(t, paths), 1)
}

// age makes a file look like it was written a while ago.
func age(t *testing.T, path string, by time.Duration) {
	t.Helper()
	old := time.Now().Add(-by)
	require.NoError(t, os.Chtimes(path, old, old))
}

func TestRemoveLaunchers(t *testing.T) {
	paths := testPaths(t)
	fresh, err := WriteLauncher(paths, testLoginLink)
	require.NoError(t, err)
	stale, err := WriteLauncher(paths, testLoginLink)
	require.NoError(t, err)
	age(t, stale, launcherTTL+time.Second)
	almost, err := WriteLauncher(paths, testLoginLink)
	require.NoError(t, err)
	age(t, almost, launcherTTL-time.Minute)

	// Other files of the data directory are not launchers, whatever their age.
	others := []string{paths.StateFile(), paths.RuntimeFile(), filepath.Join(paths.Home, "open.html"), filepath.Join(paths.Home, "notes-open-1.html")}
	for _, name := range others {
		require.NoError(t, os.WriteFile(name, []byte("{}"), 0o600))
		age(t, name, 24*time.Hour)
	}
	// Neither is a directory that happens to match the name.
	dir := filepath.Join(paths.Home, "open-dir.html")
	require.NoError(t, os.Mkdir(dir, 0o700))
	age(t, dir, 24*time.Hour)

	require.Equal(t, 1, RemoveLaunchers(paths, launcherTTL))
	require.NoFileExists(t, stale)
	require.FileExists(t, fresh)
	require.FileExists(t, almost)

	require.Equal(t, 2, RemoveLaunchers(paths, 0))
	require.Equal(t, []string{dir}, launcherFiles(t, paths), "only the directory is left")
	for _, name := range append(others, dir) {
		_, err := os.Stat(name)
		require.NoError(t, err, name)
	}
	require.Zero(t, RemoveLaunchers(paths, 0))
}

// The opener is handed the path of the launcher and nothing else; launchers
// of earlier links that have expired are cleaned up on the way.
func TestOpenLoginLink(t *testing.T) {
	paths := testPaths(t)
	expired, err := WriteLauncher(paths, testLoginLink)
	require.NoError(t, err)
	age(t, expired, launcherTTL+time.Minute)
	recent, err := WriteLauncher(paths, testLoginLink)
	require.NoError(t, err)

	var opened []string
	var content string
	require.NoError(t, OpenLoginLink(paths, testLoginLink, func(path string) error {
		opened = append(opened, path)
		data, err := os.ReadFile(path)
		content = string(data)
		return err
	}))
	require.Len(t, opened, 1)
	require.NotContains(t, opened[0], testLinkToken)
	require.NotContains(t, opened[0], "://")
	require.Equal(t, paths.Home, filepath.Dir(opened[0]))
	require.Contains(t, content, testLoginLink)
	requireMode(t, opened[0], 0o600)

	// The expired launcher is gone; the recent one may still be loading in
	// a browser, and the new one is.
	require.NoFileExists(t, expired)
	require.FileExists(t, recent)
	require.FileExists(t, opened[0])
	require.Len(t, launcherFiles(t, paths), 2)

	// No browser: the launcher is not left behind, and nothing else is
	// touched.
	failure := errors.New("no graphical session")
	var failed string
	err = OpenLoginLink(paths, testLoginLink, func(path string) error {
		failed = path
		return failure
	})
	require.ErrorIs(t, err, failure)
	require.NoFileExists(t, failed)
	require.Len(t, launcherFiles(t, paths), 2)

	// A link that is not one is not written and not opened.
	err = OpenLoginLink(paths, "file:///etc/passwd", func(string) error {
		t.Fatal("the opener was called")
		return nil
	})
	require.Error(t, err)
}

// The command that opens the browser has the path as its only variable
// argument and no environment of its own.
func TestOpenerCommand(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Setenv("DISPLAY", ":0")
	}
	paths := testPaths(t)
	launcher, err := WriteLauncher(paths, testLoginLink)
	require.NoError(t, err)
	stubDefaultBrowser(t, "")

	cmd, err := openerCommand(launcher)
	require.NoError(t, err)
	require.Equal(t, launcher, cmd.Args[len(cmd.Args)-1])
	for _, arg := range cmd.Args {
		require.NotContains(t, arg, testLinkToken)
		require.NotContains(t, arg, "auth/exchange")
	}
	switch runtime.GOOS {
	case "darwin":
		require.Equal(t, []string{"open", launcher}, cmd.Args)
	case "windows":
		require.Equal(t, []string{"rundll32", "url.dll,FileProtocolHandler", launcher}, cmd.Args)
	default:
		require.Equal(t, []string{"xdg-open", launcher}, cmd.Args)
	}
	require.Nil(t, cmd.Env, "the opener inherits the environment, to which nothing is added")
	require.Nil(t, cmd.Stdin)

	// On macOS the default browser is named explicitly, so that a machine
	// where HTML files open in an editor still follows the link in a browser.
	if runtime.GOOS == "darwin" {
		stubDefaultBrowser(t, "/Applications/Some Browser.app")
		cmd, err := openerCommand(launcher)
		require.NoError(t, err)
		require.Equal(t, []string{"open", "-a", "/Applications/Some Browser.app", launcher}, cmd.Args)
		stubDefaultBrowser(t, "")
	}

	// A URL, which would carry the token in the arguments, is refused, as is
	// anything else that is not the absolute path of an existing file.
	for _, arg := range []string{
		testLoginLink, "file://" + launcher, filepath.Base(launcher), "-a Calculator", "", paths.Home,
		filepath.Join(paths.Home, "missing.html"),
	} {
		_, err := openerCommand(arg)
		require.Error(t, err, "argument %q", arg)
		require.Error(t, OpenFile(arg), "argument %q", arg)
	}
}

// What a real opener process sees: `ps` shows the arguments of every process
// to every user, and /proc or `ps e` the environment to the owner at least.
// A stand-in for the opener of the system records both.
func TestOpenerProcessSeesNoToken(t *testing.T) {
	// The opener is a stand-in found through PATH: keep its arguments the same
	// on every machine by not naming a default browser.
	stubDefaultBrowser(t, "")
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in opener is a shell script")
	}
	paths := testPaths(t)
	bin := t.TempDir()
	record := filepath.Join(t.TempDir(), "opener.txt")
	script := "#!/bin/sh\n{\n  echo \"argc=$#\"\n  for a in \"$@\"; do echo \"arg=$a\"; done\n  env | sed 's/^/env=/'\n} > \"$OPENER_RECORD\"\n"
	for _, name := range []string{"open", "xdg-open"} {
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700))
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("OPENER_RECORD", record)
	t.Setenv("DISPLAY", ":0")

	require.NoError(t, OpenLoginLink(paths, testLoginLink, OpenFile))
	launchers := launcherFiles(t, paths)
	require.Len(t, launchers, 1)

	var seen string
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(record)
		seen = string(data)
		return err == nil && strings.Contains(seen, "env=")
	}, waitTimeout, 10*time.Millisecond)
	lines := strings.Split(strings.TrimSpace(seen), "\n")
	require.Equal(t, "argc=1", lines[0], "the opener gets one argument")
	require.Equal(t, "arg="+launchers[0], lines[1], "and it is the path of the launcher")
	require.NotContains(t, seen, testLinkToken)
	require.NotContains(t, seen, "auth/exchange")
	require.NotContains(t, seen, "token=")
}

// The daemon removes the launchers of its predecessor when it starts, and its
// own when it stops: their links are dead by then. A daemon that does not get
// the data directory removes nothing.
func TestDaemonRemovesLaunchers(t *testing.T) {
	paths := testPaths(t)
	old, err := WriteLauncher(paths, testLoginLink)
	require.NoError(t, err)

	d := startDaemon(t, Options{Paths: paths}, nil)
	require.NoFileExists(t, old, "a launcher of an earlier daemon")

	// A launcher written while the daemon runs, e.g. by `tgmcp open`.
	current, err := WriteLauncher(paths, testLoginLink)
	require.NoError(t, err)
	// A second daemon that fails to start leaves it alone.
	err = run(context.Background(), Options{Paths: paths, Listen: "127.0.0.1:0", Stdout: io.Discard}, standInWiring(nil))
	require.ErrorIs(t, err, ErrAlreadyRunning)
	require.FileExists(t, current)

	require.NoError(t, d.rt.Client().Shutdown(context.Background()))
	require.NoError(t, d.wait())
	require.NoFileExists(t, current)
	require.Empty(t, launcherFiles(t, paths))
}

// stubDefaultBrowser replaces the lookup of the default browser for the test.
func stubDefaultBrowser(t *testing.T, app string) {
	t.Helper()
	prev := defaultBrowserApp
	defaultBrowserApp = func() string { return app }
	t.Cleanup(func() { defaultBrowserApp = prev })
}

// TestMacDefaultBrowser checks the real lookup where it can run: whatever it
// returns must be usable as the argument of `open -a`, or be empty.
func TestMacDefaultBrowser(t *testing.T) {
	app := macDefaultBrowser()
	if runtime.GOOS != "darwin" {
		require.Empty(t, app)
		return
	}
	if app == "" {
		t.Skip("no default browser found on this machine")
	}
	require.True(t, filepath.IsAbs(app), app)
	require.True(t, strings.HasSuffix(app, ".app"), app)
	require.DirExists(t, app)
}
