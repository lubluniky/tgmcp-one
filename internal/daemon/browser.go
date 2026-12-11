package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// browserStartTimeout is how long the command that opens the browser may run
// before it is taken as a success: some of them stay in the foreground.
const browserStartTimeout = 3 * time.Second

// OpenFile opens a local file with the default application of the user: the
// browser, for the launcher page of a login link (WriteLauncher). It fails if
// the machine has no way to do that, e.g. on a server without a desktop; the
// caller then prints the link.
//
// It takes a path and never a URL. The arguments of a process are readable by
// every user of the machine (ps), and a login link signs in whoever opens it
// first: the link is written to a file only its owner can read, and the
// opener of the system gets the path of that file.
func OpenFile(path string) error {
	cmd, err := openerCommand(path)
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", cmd.Path, err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case err := <-exited:
		if err != nil {
			return fmt.Errorf("%s: %w", cmd.Path, err)
		}
	case <-time.After(browserStartTimeout):
	}
	return nil
}

// openerCommand returns the command that opens a local file. Its only
// argument beyond the fixed ones is the path, and it inherits the environment
// of this process unchanged: nothing of a login link is in either.
func openerCommand(path string) (*exec.Cmd, error) {
	// An absolute path of an existing file: not a URL, which would put a
	// secret into the arguments, and not something a launcher could take for
	// an option.
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("open %q: not an absolute file path", path)
	}
	if st, err := os.Stat(path); err != nil {
		return nil, err
	} else if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("open %s: not a regular file", path)
	}
	switch runtime.GOOS {
	case "darwin":
		// `open file.html` uses the application registered for HTML files,
		// which may be an editor rather than the browser: the page would then
		// be shown as text, with a live login link in it, instead of followed.
		// Name the default browser explicitly when it can be found.
		if app := defaultBrowserApp(); app != "" {
			return exec.Command("open", "-a", app, path), nil
		}
		return exec.Command("open", path), nil
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", path), nil
	default:
		// Without a display, xdg-open falls back to terminal browsers, which
		// would take over the terminal or do nothing useful in the background.
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return nil, errors.New("no graphical session")
		}
		return exec.Command("xdg-open", path), nil
	}
}

// defaultBrowserApp returns the path of the application bundle that opens
// http links on macOS, or "" if it cannot be determined. A variable, so that
// tests do not depend on the machine.
var defaultBrowserApp = macDefaultBrowser

// macBrowserScript asks LaunchServices which application opens http links.
// It is a constant: nothing of a login link is passed to osascript.
const macBrowserScript = `ObjC.import("AppKit");
var app = $.NSWorkspace.sharedWorkspace.URLForApplicationToOpenURL($.NSURL.URLWithString("http://127.0.0.1/"));
app.isNil() ? "" : app.path.js`

// macDefaultBrowser finds the default browser through LaunchServices. Any
// failure yields "": the caller then lets `open` choose by file type.
func macDefaultBrowser() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "osascript", "-l", "JavaScript", "-e", macBrowserScript).Output()
	if err != nil {
		return ""
	}
	app := strings.TrimSpace(string(out))
	// Only an application bundle at an absolute path is passed on to `open -a`.
	if !filepath.IsAbs(app) || !strings.HasSuffix(app, ".app") {
		return ""
	}
	if st, err := os.Stat(app); err != nil || !st.IsDir() {
		return ""
	}
	return app
}
