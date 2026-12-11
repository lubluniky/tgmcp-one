package daemon

import (
	"fmt"
	"html"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lubluniky/tgmcp-one/internal/config"
)

// A login link signs in whoever opens it first, and the arguments of a
// process are readable by every user of the machine. So the link is never
// given to the command that opens the browser. It is written into a launcher:
// a small HTML page in the data directory, readable by its owner only, that
// sends the browser on to the link. The command gets the path of that page.

const (
	// launcherPattern names the launcher files, for os.CreateTemp: "*" is
	// replaced by a random string.
	launcherPattern = "open-*.html"
	// launcherTTL is how long a launcher can be of use: the lifetime of a
	// login link, which is also single-use.
	launcherTTL = 5 * time.Minute
)

// WriteLauncher writes the launcher page of a login link into the data
// directory and returns its path. The file has mode 0600 from the moment it
// exists, in a directory with mode 0700.
func WriteLauncher(paths config.Paths, link string) (string, error) {
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.TrimSpace(link) != link {
		return "", fmt.Errorf("write the browser launcher: not an http(s) link")
	}
	// os.CreateTemp creates the file with mode 0600.
	f, err := os.CreateTemp(paths.Home, launcherPattern)
	if err != nil {
		return "", fmt.Errorf("write the browser launcher: %w", err)
	}
	name := f.Name()
	_, err = f.WriteString(launcherPage(link))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(name)
		return "", fmt.Errorf("write the browser launcher: %w", err)
	}
	return name, nil
}

// launcherPage is the HTML of a launcher: it goes to the link at once, and
// offers it as a plain link in case the browser does not follow by itself.
func launcherPage(link string) string {
	escaped := html.EscapeString(link)
	return `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="referrer" content="no-referrer">
<meta name="robots" content="noindex">
<meta http-equiv="refresh" content="0; url=` + escaped + `">
<title>tgmcp</title>
</head>
<body>
<p>Opening the tgmcp admin UI…</p>
<p><a href="` + escaped + `" rel="noreferrer">Continue to tgmcp</a> if nothing happens. The link works once.</p>
</body>
</html>
`
}

// RemoveLaunchers deletes the launcher files of the data directory that are
// older than olderThan; zero deletes all of them. It returns how many it
// deleted. A launcher is of no use once its link has expired, and of none at
// all after the daemon that minted the link is gone.
func RemoveLaunchers(paths config.Paths, olderThan time.Duration) int {
	names, err := filepath.Glob(filepath.Join(paths.Home, launcherPattern))
	if err != nil {
		return 0
	}
	removed := 0
	for _, name := range names {
		st, err := os.Lstat(name)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		if olderThan > 0 && time.Since(st.ModTime()) < olderThan {
			continue
		}
		if os.Remove(name) == nil {
			removed++
		}
	}
	return removed
}

// OpenLoginLink opens a login link in the browser of the user without ever
// passing it to another process: it writes the launcher of the link and
// hands its path, and nothing else, to open (OpenFile in production).
// Launchers whose links have expired are removed first. If the browser cannot
// be opened the launcher is removed at once, and the caller shows the link.
func OpenLoginLink(paths config.Paths, link string, open func(path string) error) error {
	RemoveLaunchers(paths, launcherTTL)
	launcher, err := WriteLauncher(paths, link)
	if err != nil {
		return err
	}
	if err := open(launcher); err != nil {
		_ = os.Remove(launcher)
		return err
	}
	return nil
}
