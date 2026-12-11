package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/daemon"
)

const (
	testAdminSecret = "admin-secret-of-the-test"
	testLocalToken  = "local-token-of-the-test"
	testBinary      = "/opt/tgmcp/bin/tgmcp"
)

// fakeDaemon stands in for a running daemon: the control API of
// internal/core/control.go and an MCP endpoint, on an httptest server, with a
// runtime file that points at it.
type fakeDaemon struct {
	t     *testing.T
	srv   *httptest.Server
	paths config.Paths

	mu       sync.Mutex
	tokens   []core.TokenInfo
	created  []core.TokenCreateRequest
	accounts []core.AccountInfo
	nextID   int
	stopped  bool
	// loginLinks counts the links that were handed out.
	loginLinks int
}

func newFakeDaemon(t *testing.T) *fakeDaemon {
	t.Helper()
	paths, err := config.Resolve(t.TempDir())
	require.NoError(t, err)
	f := &fakeDaemon{t: t, paths: paths}
	f.accounts = []core.AccountInfo{
		{ID: "acc001", Label: "personal", State: core.StateReady, IsDefault: true, Username: "alice", FirstName: "Alice"},
		{ID: "acc002", State: core.StateAuthRequired, ReadOnly: true, FirstName: "Bob", LastName: "Builder", Error: "session expired"},
	}

	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "fake-tgmcp", Version: "test"}, nil)
	mcp.AddTool(mcpServer, &mcp.Tool{Name: "ping_tool", Description: "answers pong"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil, nil
		})
	mcpHandler := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return mcpServer },
		&mcp.StreamableHTTPOptions{Stateless: true},
	)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		stopped := f.stopped
		f.mu.Unlock()
		if stopped {
			http.Error(w, "stopped", http.StatusServiceUnavailable)
			return
		}
		respondHealth(w, r, testAdminSecret)
	})
	mux.HandleFunc("GET /internal/v1/status", f.control(func(w http.ResponseWriter, _ *http.Request) {
		respond(w, http.StatusOK, core.StatusResponse{
			Version:        "9.9.9",
			PID:            4242,
			StartedAt:      time.Now().Add(-90 * time.Minute),
			URL:            f.srv.URL,
			MCPURL:         f.srv.URL + "/mcp",
			CredentialsSet: true,
			Accounts:       f.accounts,
		})
	}))
	mux.HandleFunc("POST /internal/v1/login-link", f.control(func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		f.loginLinks++
		n := f.loginLinks
		f.mu.Unlock()
		respond(w, http.StatusOK, core.LoginLinkResponse{
			URL:       fmt.Sprintf("%s/auth/exchange?token=link-%d", f.srv.URL, n),
			ExpiresAt: time.Now().Add(5 * time.Minute),
		})
	}))
	mux.HandleFunc("POST /internal/v1/shutdown", f.control(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
		f.mu.Lock()
		f.stopped = true
		f.mu.Unlock()
		// A daemon removes its runtime file when it has stopped.
		_ = os.Remove(f.paths.RuntimeFile())
	}))
	mux.HandleFunc("GET /internal/v1/tokens", f.control(func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		respond(w, http.StatusOK, core.TokenListResponse{Tokens: f.tokens})
	}))
	mux.HandleFunc("POST /internal/v1/tokens", f.control(func(w http.ResponseWriter, r *http.Request) {
		var req core.TokenCreateRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			respond(w, http.StatusBadRequest, core.ErrorResponse{Error: "Invalid JSON.", Code: "bad_request"})
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.created = append(f.created, req)
		for _, acc := range req.Accounts {
			if acc != "acc001" && acc != "acc002" {
				respond(w, http.StatusBadRequest, core.ErrorResponse{Error: fmt.Sprintf("Unknown account %q.", acc), Code: "bad_request"})
				return
			}
		}
		f.nextID++
		info := core.TokenInfo{
			ID:        fmt.Sprintf("tok%05d", f.nextID),
			Name:      req.Name,
			Prefix:    "tgmcp_AbCd",
			Access:    req.Access,
			Accounts:  req.Accounts,
			CreatedAt: time.Now().UTC(),
		}
		f.tokens = append(f.tokens, info)
		respond(w, http.StatusOK, core.TokenCreateResponse{Token: info, Secret: fmt.Sprintf("tgmcp_AbCdSecret%d", f.nextID)})
	}))
	mux.HandleFunc("DELETE /internal/v1/tokens/{id}", f.control(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for i, tok := range f.tokens {
			if tok.ID == r.PathValue("id") {
				f.tokens = append(f.tokens[:i], f.tokens[i+1:]...)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		respond(w, http.StatusNotFound, core.ErrorResponse{Error: "No such token.", Code: "not_found"})
	}))
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testLocalToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	})

	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	f.writeRuntime()
	return f
}

// control requires the admin secret, like the real control API.
func (f *fakeDaemon) control(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testAdminSecret {
			respond(w, http.StatusUnauthorized, core.ErrorResponse{Error: "Wrong admin secret.", Code: "unauthorized"})
			return
		}
		h(w, r)
	}
}

// writeRuntime makes the fake daemon the one that "runs" on the data
// directory. The PID is the one of the test, which is alive.
func (f *fakeDaemon) writeRuntime() {
	f.t.Helper()
	data, err := json.Marshal(daemon.Runtime{
		PID:         os.Getpid(),
		StartedAt:   time.Now().UTC(),
		Version:     "9.9.9",
		URL:         f.srv.URL,
		AdminSecret: testAdminSecret,
		LocalToken:  testLocalToken,
	})
	require.NoError(f.t, err)
	require.NoError(f.t, os.WriteFile(f.paths.RuntimeFile(), data, 0o600))
}

// respondHealth answers GET /healthz like a daemon that knows the admin
// secret: with the proof for the nonce of the request, which is how the CLI
// tells the daemon from another program on its address.
func respondHealth(w http.ResponseWriter, r *http.Request, adminSecret string) {
	health := core.HealthResponse{OK: true, Version: "9.9.9"}
	if nonce := r.URL.Query().Get("nonce"); nonce != "" {
		health.Proof = core.HealthProof(adminSecret, nonce)
	}
	respond(w, http.StatusOK, health)
}

func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// result is the outcome of one command line.
type result struct {
	code   int
	stdout string
	stderr string
	// opened are the arguments the browser opener was called with: paths of
	// launcher files. launchers is what those files held at that moment.
	opened    []string
	launchers []launcher
}

// launcher is a file handed to the browser opener.
type launcher struct {
	content string
	mode    os.FileMode
}

// invocation configures one run of the command line.
type invocation struct {
	dataDir string
	stdin   string
	// openErr is what opening a browser fails with.
	openErr error
	ctx     context.Context
}

// runCLI runs the command line against the data directory. It never starts a
// real daemon: under `go test` the "tgmcp binary" would be the test binary.
func runCLI(t *testing.T, inv invocation, argv ...string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	var res result
	a := newApp(strings.NewReader(inv.stdin), &stdout, &stderr)
	a.ensureRunning = func(ctx context.Context, paths config.Paths) (*daemon.Runtime, error) {
		rt, err := daemon.ReadRuntime(ctx, paths)
		if err != nil {
			return nil, fmt.Errorf("start the tgmcp daemon: disabled in tests (%w)", err)
		}
		return rt, nil
	}
	a.openFile = func(path string) error {
		res.opened = append(res.opened, path)
		var file launcher
		if data, err := os.ReadFile(path); err == nil {
			file.content = string(data)
		}
		if st, err := os.Stat(path); err == nil {
			file.mode = st.Mode()
		}
		res.launchers = append(res.launchers, file)
		return inv.openErr
	}
	a.executable = func() (string, error) { return testBinary, nil }
	a.interactive = func() bool { return false }

	ctx := inv.ctx
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
	}
	if inv.dataDir != "" {
		argv = append([]string{"--data-dir", inv.dataDir}, argv...)
	}
	res.code = a.execute(ctx, argv)
	res.stdout, res.stderr = stdout.String(), stderr.String()
	return res
}

func (f *fakeDaemon) run(argv ...string) result {
	f.t.Helper()
	return runCLI(f.t, invocation{dataDir: f.paths.Home}, argv...)
}

// emptyDir is a data directory on which no daemon runs.
func emptyDir(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

func TestStatus(t *testing.T) {
	f := newFakeDaemon(t)

	res := f.run("status")
	require.Equal(t, exitOK, res.code, res.stderr)
	require.Empty(t, res.stderr)
	require.Contains(t, res.stdout, "tgmcp 9.9.9 is running (pid 4242, up 1h 30m)")
	require.Contains(t, res.stdout, "Admin UI:        "+f.srv.URL)
	require.Contains(t, res.stdout, "MCP endpoint:    "+f.srv.URL+"/mcp")
	require.Contains(t, res.stdout, "Data directory:  "+f.paths.Home)
	require.Contains(t, res.stdout, "Telegram API credentials: configured")
	require.Contains(t, res.stdout, "Accounts (2 of 3):")
	require.Regexp(t, `acc001\s+personal\s+@alice\s+ready\s+default`, res.stdout)
	require.Regexp(t, `acc002\s+Bob Builder\s+-\s+auth_required\s+read-only, session expired`, res.stdout)
	require.NotContains(t, res.stdout, testAdminSecret)
	require.NotContains(t, res.stdout, testLocalToken)

	res = f.run("status", "--json")
	require.Equal(t, exitOK, res.code, res.stderr)
	var out struct {
		Running  bool               `json:"running"`
		DataDir  string             `json:"data_dir"`
		Version  string             `json:"version"`
		PID      int                `json:"pid"`
		MCPURL   string             `json:"mcp_url"`
		Accounts []core.AccountInfo `json:"accounts"`
	}
	require.NoError(t, json.Unmarshal([]byte(res.stdout), &out))
	require.True(t, out.Running)
	require.Equal(t, f.paths.Home, out.DataDir)
	require.Equal(t, "9.9.9", out.Version)
	require.Equal(t, 4242, out.PID)
	require.Equal(t, f.srv.URL+"/mcp", out.MCPURL)
	require.Len(t, out.Accounts, 2)
}

func TestStatusWithoutAccountsOrCredentials(t *testing.T) {
	f := newFakeDaemon(t)
	f.accounts = nil
	// The fake always reports credentials; a daemon without them is the
	// plain status response of a new installation.
	res := f.run("status")
	require.Equal(t, exitOK, res.code)
	require.Contains(t, res.stdout, "No Telegram accounts yet. Run `tgmcp open` to sign in.")
}

func TestStatusNotRunning(t *testing.T) {
	dir := emptyDir(t)
	res := runCLI(t, invocation{dataDir: dir}, "status")
	require.Equal(t, exitNotRunning, res.code)
	require.Contains(t, res.stdout, "tgmcp is not running")
	require.Empty(t, res.stderr, "the command already said it")

	res = runCLI(t, invocation{dataDir: dir}, "status", "--json")
	require.Equal(t, exitNotRunning, res.code)
	require.JSONEq(t, fmt.Sprintf(`{"running":false,"data_dir":%q}`, mustResolve(t, dir)), res.stdout)

	// Asking for the status never starts a daemon.
	require.NoFileExists(t, filepath.Join(dir, "daemon.log"))
}

func mustResolve(t *testing.T, dir string) string {
	t.Helper()
	paths, err := config.Resolve(dir)
	require.NoError(t, err)
	return paths.Home
}

// A runtime file whose secret is not the one of the program that answers on
// its address does not describe a running daemon: that program cannot prove
// to be it, and is sent nothing.
func TestStatusWithWrongSecret(t *testing.T) {
	f := newFakeDaemon(t)
	data, err := os.ReadFile(f.paths.RuntimeFile())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(f.paths.RuntimeFile(), bytes.ReplaceAll(data, []byte(testAdminSecret), []byte("stale")), 0o600))

	res := f.run("status")
	require.Equal(t, exitNotRunning, res.code)
	require.Contains(t, res.stdout, "tgmcp is not running")
	require.Empty(t, res.stderr)
}

func TestOpen(t *testing.T) {
	f := newFakeDaemon(t)

	for i, name := range [][]string{{"open"}, {}, {"ui"}, {"settings"}, {"login"}} {
		res := f.run(name...)
		require.Equal(t, exitOK, res.code, res.stderr)
		link := fmt.Sprintf("%s/auth/exchange?token=link-%d", f.srv.URL, i+1)

		// The browser opener got one argument: the path of a private file in
		// the data directory. The link, which signs in whoever opens it
		// first, is in that file and not in the arguments of a process,
		// which every user of the machine can read.
		require.Len(t, res.opened, 1, "command %v", name)
		path := res.opened[0]
		require.NotContains(t, path, "token")
		require.NotContains(t, path, "link-")
		require.NotContains(t, path, "://")
		require.Equal(t, f.paths.Home, filepath.Dir(path))
		require.Equal(t, ".html", filepath.Ext(path))
		if runtime.GOOS != "windows" {
			require.Equal(t, os.FileMode(0o600), res.launchers[0].mode.Perm())
		}
		require.Contains(t, res.launchers[0].content, `<meta http-equiv="refresh" content="0; url=`+link+`">`)
		require.Contains(t, res.launchers[0].content, `<a href="`+link+`"`)

		require.Equal(t, "Opened the tgmcp admin UI in your browser: "+f.srv.URL+"\n", res.stdout)
		// The link signs in: it is not shown when the browser has it.
		require.NotContains(t, res.stdout+res.stderr, "token=")
	}
}

// Launchers of earlier links are of no use once their link has expired: the
// next `tgmcp open` removes them.
func TestOpenRemovesStaleLaunchers(t *testing.T) {
	f := newFakeDaemon(t)
	first := f.run("open")
	require.Equal(t, exitOK, first.code, first.stderr)
	require.FileExists(t, first.opened[0], "the browser may still be reading it")

	second := f.run("open")
	require.Equal(t, exitOK, second.code, second.stderr)
	require.NotEqual(t, first.opened[0], second.opened[0])
	require.FileExists(t, first.opened[0], "a link that is still valid keeps its launcher")

	// Six minutes later the first two links have expired.
	old := time.Now().Add(-6 * time.Minute)
	for _, path := range []string{first.opened[0], second.opened[0]} {
		require.NoError(t, os.Chtimes(path, old, old))
	}
	third := f.run("open")
	require.Equal(t, exitOK, third.code, third.stderr)
	require.NoFileExists(t, first.opened[0])
	require.NoFileExists(t, second.opened[0])
	require.FileExists(t, third.opened[0])
	// --print writes no launcher at all.
	printed := f.run("open", "--print")
	require.Equal(t, exitOK, printed.code, printed.stderr)
	names, err := filepath.Glob(filepath.Join(f.paths.Home, "*.html"))
	require.NoError(t, err)
	require.Equal(t, []string{third.opened[0]}, names)
}

func TestOpenPrint(t *testing.T) {
	f := newFakeDaemon(t)
	res := f.run("open", "--print")
	require.Equal(t, exitOK, res.code, res.stderr)
	require.Empty(t, res.opened, "--print opens no browser")
	require.Equal(t, f.srv.URL+"/auth/exchange?token=link-1\n", res.stdout, "stdout is the link alone")
	require.Contains(t, res.stderr, "valid for 5 minutes")
}

func TestOpenWithoutBrowser(t *testing.T) {
	f := newFakeDaemon(t)
	res := runCLI(t, invocation{dataDir: f.paths.Home, openErr: fmt.Errorf("no graphical session")}, "open")
	require.Equal(t, exitOK, res.code, res.stderr)
	require.Contains(t, res.stdout, "No browser could be opened.")
	require.Contains(t, res.stdout, "  "+f.srv.URL+"/auth/exchange?token=link-1\n")
	// The launcher that could not be opened is not left behind.
	require.Len(t, res.opened, 1)
	require.NoFileExists(t, res.opened[0])
}

func TestOpenWhenTheDaemonCannotStart(t *testing.T) {
	res := runCLI(t, invocation{dataDir: emptyDir(t)}, "open", "--print")
	require.Equal(t, exitError, res.code)
	require.Empty(t, res.stdout)
	require.Contains(t, res.stderr, "tgmcp: start the tgmcp daemon")
}

func TestStop(t *testing.T) {
	f := newFakeDaemon(t)
	res := f.run("stop")
	require.Equal(t, exitOK, res.code, res.stderr)
	require.Equal(t, "tgmcp stopped.\n", res.stdout)
	require.NoFileExists(t, f.paths.RuntimeFile())

	// Stopping what does not run is not an error.
	res = f.run("stop")
	require.Equal(t, exitOK, res.code, res.stderr)
	require.Equal(t, "tgmcp is not running.\n", res.stdout)
}

func TestTokenCreate(t *testing.T) {
	f := newFakeDaemon(t)

	res := f.run("token", "create", "--name", "claude web", "--access", "write", "--account", "acc001", "--account", "acc002")
	require.Equal(t, exitOK, res.code, res.stderr)
	require.Equal(t, []core.TokenCreateRequest{{Name: "claude web", Access: core.AccessWrite, Accounts: []string{"acc001", "acc002"}}}, f.created)
	require.Contains(t, res.stdout, `Created token "claude web" (id tok00001, access write, accounts: acc001, acc002).`)
	require.Contains(t, res.stdout, "Secret, shown only this once:\n  tgmcp_AbCdSecret1\n")
	require.Contains(t, res.stdout, "URL:     "+f.srv.URL+"/mcp\n")
	require.Contains(t, res.stdout, "Header:  Authorization: Bearer tgmcp_AbCdSecret1\n")
	require.Contains(t, res.stdout, "works on this machine only")

	// The default access level is the least powerful one.
	res = f.run("token", "create", "--name", "reader")
	require.Equal(t, exitOK, res.code, res.stderr)
	require.Equal(t, core.TokenCreateRequest{Name: "reader", Access: core.AccessRead}, f.created[1])
	require.Contains(t, res.stdout, "access read, accounts: all")

	res = f.run("token", "create", "--name", "script", "--access", "FULL", "--json")
	require.Equal(t, exitOK, res.code, res.stderr)
	var out struct {
		Token  core.TokenInfo `json:"token"`
		Secret string         `json:"secret"`
		MCPURL string         `json:"mcp_url"`
	}
	require.NoError(t, json.Unmarshal([]byte(res.stdout), &out))
	require.Equal(t, core.AccessFull, out.Token.Access)
	require.Equal(t, "tgmcp_AbCdSecret3", out.Secret)
	require.Equal(t, f.srv.URL+"/mcp", out.MCPURL)
}

func TestTokenCreateErrors(t *testing.T) {
	f := newFakeDaemon(t)

	res := f.run("token", "create", "--access", "read")
	require.Equal(t, exitUsage, res.code)
	require.Contains(t, res.stderr, "--name is required")
	require.Contains(t, res.stderr, "Run 'tgmcp token create --help' for usage.")

	res = f.run("token", "create", "--name", "x", "--access", "admin")
	require.Equal(t, exitUsage, res.code)
	require.Contains(t, res.stderr, `--access must be read, write or full, not "admin"`)
	require.Empty(t, f.created, "invalid input never reaches the daemon")

	// An error of the daemon is shown as it is.
	res = f.run("token", "create", "--name", "x", "--account", "nope")
	require.Equal(t, exitError, res.code)
	require.Equal(t, "tgmcp: create the token: Unknown account \"nope\".\n", res.stderr)
	require.Empty(t, res.stdout)
}

func TestTokenListAndRevoke(t *testing.T) {
	f := newFakeDaemon(t)

	res := f.run("token", "list")
	require.Equal(t, exitOK, res.code, res.stderr)
	require.Contains(t, res.stdout, "No access tokens.")
	res = f.run("token", "list", "--json")
	require.JSONEq(t, `{"tokens":[]}`, res.stdout)

	require.Equal(t, exitOK, f.run("token", "create", "--name", "first", "--access", "read").code)
	require.Equal(t, exitOK, f.run("token", "create", "--name", "second", "--access", "full", "--account", "acc002").code)

	res = f.run("token", "list")
	require.Equal(t, exitOK, res.code, res.stderr)
	lines := strings.Split(strings.TrimSpace(res.stdout), "\n")
	require.Len(t, lines, 3)
	require.Regexp(t, `^ID\s+NAME\s+ACCESS\s+ACCOUNTS\s+SECRET\s+CREATED\s+LAST USED$`, lines[0])
	require.Regexp(t, `^tok00001\s+first\s+read\s+all\s+tgmcp_AbCd…\s+\d{4}-\d\d-\d\d \d\d:\d\d\s+never$`, lines[1])
	require.Regexp(t, `^tok00002\s+second\s+full\s+acc002\s+`, lines[2])
	require.NotContains(t, res.stdout, "Secret1", "a secret is never listed")

	res = f.run("token", "revoke", "tok00001")
	require.Equal(t, exitOK, res.code, res.stderr)
	require.Equal(t, "Token tok00001 revoked.\n", res.stdout)
	res = f.run("token", "ls", "--json")
	var list core.TokenListResponse
	require.NoError(t, json.Unmarshal([]byte(res.stdout), &list))
	require.Len(t, list.Tokens, 1)
	require.Equal(t, "tok00002", list.Tokens[0].ID)

	res = f.run("token", "revoke", "tok00001")
	require.Equal(t, exitError, res.code)
	require.Equal(t, "tgmcp: revoke token tok00001: No such token. (see `tgmcp token list`)\n", res.stderr)

	res = f.run("token", "revoke")
	require.Equal(t, exitUsage, res.code)
	res = f.run("token", "frobnicate")
	require.Equal(t, exitUsage, res.code)
	require.Contains(t, res.stderr, `unknown command "frobnicate" for "tgmcp token"`)
	res = f.run("token")
	require.Equal(t, exitOK, res.code)
	require.Contains(t, res.stdout, "Available Commands:")
}

func TestConfig(t *testing.T) {
	f := newFakeDaemon(t)
	home := f.paths.Home

	t.Run("cursor", func(t *testing.T) {
		res := f.run("config", "cursor")
		require.Equal(t, exitOK, res.code, res.stderr)
		// stdout is the configuration alone, ready to be redirected.
		var cfg struct {
			MCPServers map[string]struct {
				Command string   `json:"command"`
				Args    []string `json:"args"`
			} `json:"mcpServers"`
		}
		require.NoError(t, json.Unmarshal([]byte(res.stdout), &cfg))
		require.Equal(t, testBinary, cfg.MCPServers["telegram"].Command)
		require.Equal(t, []string{"--data-dir", home, "stdio"}, cfg.MCPServers["telegram"].Args)
		require.Contains(t, res.stderr, "~/.cursor/mcp.json")
	})

	t.Run("claude-desktop", func(t *testing.T) {
		res := f.run("config", "claude-desktop")
		require.Equal(t, exitOK, res.code, res.stderr)
		require.True(t, json.Valid([]byte(res.stdout)))
		require.Contains(t, res.stdout, `"command": "`+testBinary+`"`)
		require.Contains(t, res.stderr, "claude_desktop_config.json")
	})

	t.Run("claude-code", func(t *testing.T) {
		res := f.run("config", "claude-code")
		require.Equal(t, exitOK, res.code, res.stderr)
		require.Equal(t, "claude mcp add --scope user telegram -- "+testBinary+" --data-dir "+home+" stdio\n", res.stdout)
	})

	t.Run("http", func(t *testing.T) {
		res := f.run("config", "http")
		require.Equal(t, exitOK, res.code, res.stderr)
		var cfg struct {
			MCPServers map[string]struct {
				Type    string            `json:"type"`
				URL     string            `json:"url"`
				Headers map[string]string `json:"headers"`
			} `json:"mcpServers"`
		}
		require.NoError(t, json.Unmarshal([]byte(res.stdout), &cfg))
		require.Equal(t, "http", cfg.MCPServers["telegram"].Type)
		require.Equal(t, f.srv.URL+"/mcp", cfg.MCPServers["telegram"].URL)
		require.Equal(t, "Bearer <TOKEN>", cfg.MCPServers["telegram"].Headers["Authorization"])
		require.Contains(t, res.stderr, "tgmcp token create")
		require.NotContains(t, res.stderr, "is not running")
	})

	t.Run("all", func(t *testing.T) {
		res := f.run("config")
		require.Equal(t, exitOK, res.code, res.stderr)
		for _, want := range []string{"# Claude Code", "# Claude Desktop", "# Cursor", "# HTTP clients", "claude mcp add --scope user telegram"} {
			require.Contains(t, res.stdout, want)
		}
	})

	t.Run("unknown client", func(t *testing.T) {
		res := f.run("config", "emacs")
		require.Equal(t, exitUsage, res.code)
		require.Contains(t, res.stderr, `unknown client "emacs": choose one of claude-code, claude-desktop, cursor, http`)
		require.Empty(t, res.stdout)
	})
}

func TestConfigWithDefaultDataDirectory(t *testing.T) {
	// The default data directory is found by tgmcp itself: it is not spelled
	// out. HOME points into a temporary directory, never at the real one.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(config.EnvHome, "")

	res := runCLI(t, invocation{}, "config", "cursor")
	require.Equal(t, exitOK, res.code, res.stderr)
	require.Contains(t, res.stdout, `"args": [`+"\n        \"stdio\"\n      ]")
	require.NotContains(t, res.stdout, "--data-dir")

	// No daemon runs there: the HTTP configuration says so and uses the
	// default address, without starting one.
	res = runCLI(t, invocation{}, "config", "http")
	require.Equal(t, exitOK, res.code, res.stderr)
	require.Contains(t, res.stdout, `"url": "http://127.0.0.1:8484/mcp"`)
	require.Contains(t, res.stderr, "tgmcp is not running")
	require.NoFileExists(t, filepath.Join(home, config.DirName, "daemon.log"))

	// A data directory from the environment is spelled out: the MCP client
	// will not have that environment.
	other := t.TempDir()
	t.Setenv(config.EnvHome, other)
	res = runCLI(t, invocation{}, "config", "claude-code")
	require.Equal(t, exitOK, res.code, res.stderr)
	require.Contains(t, res.stdout, "--data-dir "+mustResolve(t, other)+" stdio")
}

func TestShellQuote(t *testing.T) {
	require.Equal(t, "/usr/local/bin/tgmcp stdio", shellJoin([]string{"/usr/local/bin/tgmcp", "stdio"}))
	require.Equal(t, `'/Users/a b/tgmcp' --data-dir '/tmp/it'\''s' ''`, shellJoin([]string{"/Users/a b/tgmcp", "--data-dir", "/tmp/it's", ""}))
}

func TestVersionAndUsageErrors(t *testing.T) {
	dir := emptyDir(t)

	res := runCLI(t, invocation{dataDir: dir}, "version")
	require.Equal(t, exitOK, res.code)
	require.Equal(t, "tgmcp "+Version+"\n", res.stdout)
	res = runCLI(t, invocation{dataDir: dir}, "--version")
	require.Equal(t, "tgmcp "+Version+"\n", res.stdout)

	res = runCLI(t, invocation{dataDir: dir}, "stauts")
	require.Equal(t, exitUsage, res.code)
	require.Empty(t, res.stdout)
	require.Contains(t, res.stderr, `tgmcp: unknown command "stauts" for "tgmcp" (did you mean "status"?)`)
	require.Contains(t, res.stderr, "Run 'tgmcp --help' for usage.")

	res = runCLI(t, invocation{dataDir: dir}, "status", "--bogus")
	require.Equal(t, exitUsage, res.code)
	require.Empty(t, res.stdout)
	require.Contains(t, res.stderr, "unknown flag: --bogus")
	require.Contains(t, res.stderr, "Run 'tgmcp status --help' for usage.")

	res = runCLI(t, invocation{dataDir: dir}, "status", "extra")
	require.Equal(t, exitUsage, res.code)

	res = runCLI(t, invocation{dataDir: dir}, "--help")
	require.Equal(t, exitOK, res.code)
	for _, name := range []string{"open", "serve", "stdio", "status", "stop", "logs", "token", "config", "version"} {
		require.Regexp(t, `(?m)^  `+name+`\s`, res.stdout)
	}
}

// requireJSONLines checks that the text is JSON-RPC messages, one per line,
// and nothing else.
func requireJSONLines(t *testing.T, text string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		var msg map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &msg), "stdout line is not JSON: %q", line)
		require.Equal(t, "2.0", msg["jsonrpc"])
		out = append(out, msg)
	}
	return out
}

func TestStdio(t *testing.T) {
	f := newFakeDaemon(t)
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"cli-test","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"ping_tool","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"missing_tool","arguments":{}}}`,
	}, "\n") + "\n"

	res := runCLI(t, invocation{dataDir: f.paths.Home, stdin: input}, "stdio")
	require.Equal(t, exitOK, res.code, res.stderr)
	messages := requireJSONLines(t, res.stdout)
	require.Len(t, messages, 4, "one response per request, none for the notification")
	byID := map[float64]map[string]any{}
	for _, msg := range messages {
		byID[msg["id"].(float64)] = msg
	}
	require.Equal(t, "fake-tgmcp", byID[1]["result"].(map[string]any)["serverInfo"].(map[string]any)["name"])
	tools := byID[2]["result"].(map[string]any)["tools"].([]any)
	require.Len(t, tools, 1)
	require.Equal(t, "ping_tool", tools[0].(map[string]any)["name"])
	require.Contains(t, fmt.Sprint(byID[3]["result"]), "pong")
	require.NotNil(t, byID[4]["error"], "an unknown tool is answered with an error")
	require.NotContains(t, res.stdout+res.stderr, testLocalToken)
}

func TestStdioKeepsStdoutClean(t *testing.T) {
	// Whatever goes wrong, stdout stays empty: it belongs to JSON-RPC.
	t.Run("daemon cannot start", func(t *testing.T) {
		res := runCLI(t, invocation{dataDir: emptyDir(t), stdin: `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"}, "stdio")
		require.Equal(t, exitError, res.code)
		require.Empty(t, res.stdout)
		require.Contains(t, res.stderr, "tgmcp: start the tgmcp daemon")
	})
	t.Run("bad flag", func(t *testing.T) {
		res := runCLI(t, invocation{dataDir: emptyDir(t)}, "stdio", "--verbose")
		require.Equal(t, exitUsage, res.code)
		require.Empty(t, res.stdout)
	})
	t.Run("unexpected argument", func(t *testing.T) {
		res := runCLI(t, invocation{dataDir: emptyDir(t)}, "stdio", "extra")
		require.Equal(t, exitUsage, res.code)
		require.Empty(t, res.stdout)
	})
	t.Run("help", func(t *testing.T) {
		res := runCLI(t, invocation{dataDir: emptyDir(t)}, "stdio", "--help")
		require.Equal(t, exitOK, res.code)
		require.Empty(t, res.stdout)
		require.Contains(t, res.stderr, "Serve MCP on stdin/stdout")
	})
	t.Run("daemon restarted", func(t *testing.T) {
		// The runtime file changes under a running bridge: the request that
		// finds the old token rejected is sent again with the new one.
		f := newFakeDaemon(t)
		data, err := os.ReadFile(f.paths.RuntimeFile())
		require.NoError(t, err)
		stale := bytes.ReplaceAll(data, []byte(testLocalToken), []byte("token-of-the-previous-daemon"))
		require.NoError(t, os.WriteFile(f.paths.RuntimeFile(), stale, 0o600))

		inR, inW := io.Pipe()
		var stdout, stderr bytes.Buffer
		a := newApp(inR, &lockedWriter{w: &stdout}, &lockedWriter{w: &stderr})
		calls := 0
		a.ensureRunning = func(ctx context.Context, paths config.Paths) (*daemon.Runtime, error) {
			if calls++; calls == 2 {
				f.writeRuntime() // the "new daemon" is up
			}
			return daemon.ReadRuntime(ctx, paths)
		}
		done := make(chan int, 1)
		go func() { done <- a.execute(context.Background(), []string{"--data-dir", f.paths.Home, "stdio"}) }()
		_, err = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n")
		require.NoError(t, err)
		require.NoError(t, inW.Close())
		select {
		case code := <-done:
			require.Equal(t, exitOK, code, stderr.String())
		case <-time.After(30 * time.Second):
			t.Fatal("tgmcp stdio did not stop")
		}
		messages := requireJSONLines(t, stdout.String())
		require.Len(t, messages, 1)
		require.NotNil(t, messages[0]["result"], "the request succeeded after the reconnect: %v", messages[0])
		require.Equal(t, 2, calls)
	})
}

// lockedWriter serializes writes of concurrent goroutines to a buffer.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func TestLogs(t *testing.T) {
	dir := emptyDir(t)
	paths, err := config.Resolve(dir)
	require.NoError(t, err)

	res := runCLI(t, invocation{dataDir: dir}, "logs")
	require.Equal(t, exitOK, res.code)
	require.Empty(t, res.stdout)
	require.Contains(t, res.stderr, "No log yet at "+paths.LogFile())

	require.NoError(t, os.WriteFile(paths.LogFile(), []byte("one\ntwo\nthree\nfour\nfive\n"), 0o600))
	res = runCLI(t, invocation{dataDir: dir}, "logs", "-n", "2")
	require.Equal(t, exitOK, res.code, res.stderr)
	require.Equal(t, "four\nfive\n", res.stdout)
	res = runCLI(t, invocation{dataDir: dir}, "logs", "--lines", "0")
	require.Equal(t, "one\ntwo\nthree\nfour\nfive\n", res.stdout)
	res = runCLI(t, invocation{dataDir: dir}, "logs")
	require.Equal(t, "one\ntwo\nthree\nfour\nfive\n", res.stdout, "fewer lines than asked for")
	res = runCLI(t, invocation{dataDir: dir}, "logs", "-n", "-1")
	require.Equal(t, exitUsage, res.code)

	// A last line without a line end is still a line.
	require.NoError(t, os.WriteFile(paths.LogFile(), []byte("one\ntwo\nthree"), 0o600))
	res = runCLI(t, invocation{dataDir: dir}, "logs", "-n", "1")
	require.Equal(t, "three", res.stdout)
}

func TestLogsFollow(t *testing.T) {
	dir := emptyDir(t)
	paths, err := config.Resolve(dir)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(paths.LogFile(), []byte("old 1\nold 2\n"), 0o600))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr bytes.Buffer
	out := &lockedWriter{w: &stdout}
	a := newApp(strings.NewReader(""), out, &stderr)
	done := make(chan int, 1)
	go func() { done <- a.execute(ctx, []string{"--data-dir", dir, "logs", "-f", "-n", "1"}) }()

	read := func() string {
		out.mu.Lock()
		defer out.mu.Unlock()
		return stdout.String()
	}
	require.Eventually(t, func() bool { return read() == "old 2\n" }, 10*time.Second, 10*time.Millisecond)

	f, err := os.OpenFile(paths.LogFile(), os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString("new line\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	require.Eventually(t, func() bool { return read() == "old 2\nnew line\n" }, 10*time.Second, 10*time.Millisecond)

	// The file is replaced when it is rotated.
	require.NoError(t, os.Rename(paths.LogFile(), paths.LogFile()+".1"))
	require.NoError(t, os.WriteFile(paths.LogFile(), []byte("after rotation\n"), 0o600))
	require.Eventually(t, func() bool { return read() == "old 2\nnew line\nafter rotation\n" }, 10*time.Second, 10*time.Millisecond)

	cancel()
	select {
	case code := <-done:
		require.Equal(t, exitOK, code, stderr.String())
	case <-time.After(10 * time.Second):
		t.Fatal("tgmcp logs -f did not stop when interrupted")
	}
}

func TestServe(t *testing.T) {
	// The real daemon, with the fake Telegram layer, on an ephemeral port.
	t.Setenv(config.EnvFake, "1")
	dir := emptyDir(t)
	paths, err := config.Resolve(dir)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr bytes.Buffer
	a := newApp(strings.NewReader(""), &lockedWriter{w: &stdout}, &lockedWriter{w: &stderr})
	opened := make(chan string, 1)
	a.openFile = func(path string) error { opened <- path; return nil }
	a.interactive = func() bool { return true }
	done := make(chan int, 1)
	go func() {
		done <- a.execute(ctx, []string{"--data-dir", dir, "serve", "--listen", "127.0.0.1:0", "--no-browser"})
	}()
	require.Eventually(t, func() bool {
		_, err := os.Stat(paths.RuntimeFile())
		return err == nil
	}, 30*time.Second, 10*time.Millisecond, "the daemon did not start")

	// A second daemon on the same directory is refused with its own exit code.
	res := runCLI(t, invocation{dataDir: dir}, "serve", "--listen", "127.0.0.1:0", "--no-browser")
	require.Equal(t, exitAlreadyRunning, res.code)
	require.Contains(t, res.stderr, "tgmcp daemon is already running on "+paths.Home)
	require.Contains(t, res.stderr, "tgmcp stop")

	cancel()
	select {
	case code := <-done:
		require.Equal(t, exitOK, code, "a daemon stopped by a signal exits cleanly")
	case <-time.After(30 * time.Second):
		t.Fatal("tgmcp serve did not stop")
	}
	require.NoFileExists(t, paths.RuntimeFile())
	require.Contains(t, stdout.String(), "tgmcp is running at http://127.0.0.1:")
	select {
	case url := <-opened:
		t.Fatalf("--no-browser opened %s", url)
	default:
	}
}

func TestUptime(t *testing.T) {
	now := time.Now()
	require.Equal(t, "unknown", uptime(time.Time{}))
	require.Equal(t, "42s", uptime(now.Add(-42*time.Second-100*time.Millisecond)))
	require.Equal(t, "5m", uptime(now.Add(-5*time.Minute-30*time.Second)))
	require.Equal(t, "3h 7m", uptime(now.Add(-3*time.Hour-7*time.Minute-time.Second)))
	require.Equal(t, "2d 5h", uptime(now.Add(-53*time.Hour-time.Minute)))
}

func TestValidFor(t *testing.T) {
	require.Equal(t, "a short time", validFor(time.Time{}))
	require.Equal(t, "a short time", validFor(time.Now().Add(-time.Second)))
	require.Equal(t, "5 minutes", validFor(time.Now().Add(5*time.Minute)))
	require.Equal(t, "45 seconds", validFor(time.Now().Add(45*time.Second+200*time.Millisecond)))
}
