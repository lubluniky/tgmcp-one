// Package config resolves where tgmcp keeps its data and holds build-wide
// defaults.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

const (
	// EnvHome overrides the data directory.
	EnvHome = "TGMCP_HOME"
	// EnvAPIID and EnvAPIHash override the Telegram API credentials from the
	// settings file.
	EnvAPIID   = "TGMCP_API_ID"
	EnvAPIHash = "TGMCP_API_HASH"
	// EnvListen overrides the listen address.
	EnvListen = "TGMCP_LISTEN"
	// EnvPublicURL overrides the external base URL (behind a reverse proxy).
	EnvPublicURL = "TGMCP_PUBLIC_URL"

	// EnvUploadDirs lists extra directories (separated by os.PathListSeparator)
	// from which MCP callers may send files, in addition to the download
	// directory of the account.
	EnvUploadDirs = "TGMCP_UPLOAD_DIRS"
	// EnvStdioAnyFile, when "1", lets the local stdio bridge send any file the
	// owner of the daemon can read (except the tgmcp data directory). It is off
	// by default: the model that drives the tools also reads messages written
	// by strangers, and one of them could talk it into sending a private file.
	EnvStdioAnyFile = "TGMCP_STDIO_ANY_FILE"
	// EnvFake, when "1", makes the daemon use the in-memory fake Telegram
	// layer (internal/core/coretest) instead of Telegram. Development only.
	EnvFake = "TGMCP_FAKE"
	// EnvLogLevel sets the log level: debug, info (default), warn, error.
	EnvLogLevel = "TGMCP_LOG_LEVEL"

	// DefaultListen is the default listen address: loopback only.
	DefaultListen = "127.0.0.1:8484"
	// DirName is the name of the default data directory in the user's home.
	DirName = ".tgmcp"
)

// Paths locates every file of an installation. All files hold secrets or
// private data: directories are created with 0700 and files with 0600.
type Paths struct {
	// Home is the data directory, absolute.
	Home string
}

// Resolve returns the paths for the data directory chosen by, in order: the
// override (a --data-dir flag), $TGMCP_HOME, ~/.tgmcp. The directory is
// created if missing.
func Resolve(override string) (Paths, error) {
	home := override
	if home == "" {
		home = os.Getenv(EnvHome)
	}
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return Paths{}, fmt.Errorf("locate home directory: %w", err)
		}
		home = filepath.Join(userHome, DirName)
	}
	abs, err := filepath.Abs(home)
	if err != nil {
		return Paths{}, fmt.Errorf("resolve data directory: %w", err)
	}
	p := Paths{Home: abs}
	for _, dir := range []string{p.Home, p.AccountsDir(), p.DownloadsRoot()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return Paths{}, fmt.Errorf("create %s: %w", dir, err)
		}
	}
	// MkdirAll does not tighten an existing directory.
	if err := os.Chmod(p.Home, 0o700); err != nil {
		return Paths{}, fmt.Errorf("restrict %s: %w", p.Home, err)
	}
	return p, nil
}

// StateFile is the JSON file with settings, account records and tokens.
func (p Paths) StateFile() string { return filepath.Join(p.Home, "state.json") }

// RuntimeFile describes the running daemon (pid, address, secrets). It exists
// only while a daemon runs.
func (p Paths) RuntimeFile() string { return filepath.Join(p.Home, "runtime.json") }

// LockFile is held by the running daemon so that only one runs per data
// directory.
func (p Paths) LockFile() string { return filepath.Join(p.Home, "daemon.lock") }

// LogFile receives the log of a daemon started in the background.
func (p Paths) LogFile() string { return filepath.Join(p.Home, "daemon.log") }

// AuditFile is the JSON-lines log of MCP tool calls.
func (p Paths) AuditFile() string { return filepath.Join(p.Home, "audit.jsonl") }

// AccountsDir contains one directory per account.
func (p Paths) AccountsDir() string { return filepath.Join(p.Home, "accounts") }

// DownloadsRoot contains downloaded media, one directory per account.
func (p Paths) DownloadsRoot() string { return filepath.Join(p.Home, "downloads") }

var accountIDRe = regexp.MustCompile(`^[a-z0-9]{4,32}$`)

// ValidAccountID reports whether id is safe to use as a path element.
func ValidAccountID(id string) bool { return accountIDRe.MatchString(id) }

// AccountDir is the data directory of an account. The ID must be valid, see
// ValidAccountID: it panics otherwise, as an invalid ID could escape the data
// directory.
func (p Paths) AccountDir(id string) string {
	if !ValidAccountID(id) {
		panic(fmt.Sprintf("config: invalid account id %q", id))
	}
	return filepath.Join(p.AccountsDir(), id)
}

// SessionFile is the gotd session of an account: the MTProto auth key, i.e.
// full access to the account. Never log or copy its content.
func (p Paths) SessionFile(id string) string { return filepath.Join(p.AccountDir(id), "session.json") }

// PeersDB is the bbolt database with the peer cache and the updates state of
// an account.
func (p Paths) PeersDB(id string) string { return filepath.Join(p.AccountDir(id), "peers.db") }

// DownloadsDir is where media downloaded from an account is saved.
func (p Paths) DownloadsDir(id string) string {
	if !ValidAccountID(id) {
		panic(fmt.Sprintf("config: invalid account id %q", id))
	}
	return filepath.Join(p.DownloadsRoot(), id)
}
