package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/mcpserver"
	"github.com/lubluniky/tgmcp-one/internal/store"
	"github.com/lubluniky/tgmcp-one/internal/web"
)

// Environment of the helper process: EnsureRunning starts os.Executable(),
// which under `go test` is this test binary. With envHelper set, TestMain
// plays `tgmcp serve` instead of running the tests.
const (
	envHelper     = "TGMCP_TEST_DAEMON"
	envHelperMode = "TGMCP_TEST_DAEMON_MODE"
)

const waitTimeout = 15 * time.Second

func TestMain(m *testing.M) {
	// Like the main function of tgmcp: a relay of a background start first,
	// then the daemon, which reports an early end to whoever started it.
	if code, relayed := Relay(); relayed {
		os.Exit(code)
	}
	if os.Getenv(envHelper) == "1" {
		code := helperDaemon(os.Args[1:])
		ReportExit(code)
		os.Exit(code)
	}
	os.Exit(m.Run())
}

// helperDaemon is the `tgmcp serve --no-browser --data-dir DIR` of the tests:
// the real daemon around stand-ins for the parts owned by other packages.
func helperDaemon(args []string) int {
	if len(args) != 4 || args[0] != "serve" || args[1] != "--no-browser" || args[2] != "--data-dir" {
		fmt.Fprintf(os.Stderr, "helper daemon: unexpected arguments %q\n", args)
		return 2
	}
	switch os.Getenv(envHelperMode) {
	case "fail":
		fmt.Fprintln(os.Stderr, "boom: the helper daemon cannot start")
		return 1
	case "vanish":
		// Killed before it got ready: no exit status reaches anyone.
		fmt.Fprintln(os.Stderr, "the helper daemon is about to be killed")
		killSelf()
	}
	paths, err := config.Resolve(args[3])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = run(ctx, Options{Paths: paths, Listen: "127.0.0.1:0", Version: "helper", Stdout: io.Discard}, standInWiring(nil))
	switch {
	case errors.Is(err, ErrAlreadyRunning):
		fmt.Fprintln(os.Stderr, err)
		return ExitCodeAlreadyRunning
	case err != nil:
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// probe records what the daemon handed to its parts.
type probe struct {
	mu  sync.Mutex
	web web.Deps
	mcp mcpserver.Deps
	// opened are the arguments of the browser opener; launchers what the
	// files they name held and how they were protected at that moment.
	opened    []string
	launchers []openedLauncher
	openErr   error
}

// openedLauncher is a file handed to the browser opener.
type openedLauncher struct {
	path    string
	content string
	mode    os.FileMode
	err     error
}

func (p *probe) openedLaunchers() []openedLauncher {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]openedLauncher(nil), p.launchers...)
}

// healthHandler answers GET /healthz like a daemon that knows the admin
// secret: with the proof of core.HealthResponse for the nonce of the request.
func healthHandler(adminSecret, version string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		health := core.HealthResponse{OK: true, Version: version}
		if nonce := r.URL.Query().Get("nonce"); nonce != "" {
			health.Proof = core.HealthProof(adminSecret, nonce)
		}
		writeJSON(w, http.StatusOK, health)
	}
}

func (p *probe) webDeps() web.Deps {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.web
}

func (p *probe) openedURLs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.opened...)
}

// standInWiring is the production wiring with the HTTP handlers replaced by
// minimal ones that follow the same contracts: the control API of
// core/control.go, and an MCP endpoint that requires the local token.
func standInWiring(p *probe) wiring {
	if p == nil {
		p = &probe{}
	}
	w := productionWiring()
	w.newManager = func(Options, *store.Store, *slog.Logger) (core.Manager, error) {
		return newFakeManager(), nil
	}
	w.openFile = func(path string) error {
		opened := openedLauncher{path: path}
		data, err := os.ReadFile(path)
		opened.content, opened.err = string(data), err
		if st, err := os.Stat(path); err == nil {
			opened.mode = st.Mode()
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		p.opened = append(p.opened, path)
		p.launchers = append(p.launchers, opened)
		return p.openErr
	}
	w.newMCP = func(d mcpserver.Deps) (http.Handler, error) {
		p.mu.Lock()
		p.mcp = d
		p.mu.Unlock()
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+d.LocalToken {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, "mcp endpoint")
		}), nil
	}
	w.newWeb = func(d web.Deps) (http.Handler, error) {
		p.mu.Lock()
		p.web = d
		p.mu.Unlock()
		control := func(h http.HandlerFunc) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+d.AdminSecret {
					writeJSON(w, http.StatusUnauthorized, core.ErrorResponse{Error: "wrong admin secret", Code: "unauthorized"})
					return
				}
				h(w, r)
			}
		}
		mux := http.NewServeMux()
		mux.HandleFunc("GET /healthz", healthHandler(d.AdminSecret, d.Version))
		mux.HandleFunc("GET /internal/v1/status", control(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, core.StatusResponse{
				Version: d.Version, PID: os.Getpid(), StartedAt: d.StartedAt,
				URL: d.ListenURL, MCPURL: d.ListenURL + "/mcp", Accounts: d.Manager.Accounts(),
			})
		}))
		mux.HandleFunc("POST /internal/v1/login-link", control(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, core.LoginLinkResponse{
				URL:       d.ListenURL + "/auth/exchange?token=one-time-token",
				ExpiresAt: time.Now().Add(time.Minute),
			})
		}))
		mux.HandleFunc("POST /internal/v1/shutdown", control(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
			d.Shutdown()
		}))
		mux.Handle("/mcp", d.MCP)
		// A response that never ends by itself, like the event stream of the
		// UI or a long MCP call.
		mux.HandleFunc("GET /stream", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, ": connected\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		})
		return mux, nil
	}
	return w
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func testPaths(t *testing.T) config.Paths {
	t.Helper()
	paths, err := config.Resolve(t.TempDir())
	require.NoError(t, err)
	return paths
}

// syncBuffer is a bytes.Buffer safe for concurrent use.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// running is a daemon started in this process.
type running struct {
	t      *testing.T
	paths  config.Paths
	probe  *probe
	out    *syncBuffer
	logs   *syncBuffer
	cancel context.CancelFunc
	done   chan error
	rt     *Runtime
}

// startDaemon runs the daemon in this process on an ephemeral loopback port
// and waits until it serves.
func startDaemon(t *testing.T, opts Options, p *probe) *running {
	t.Helper()
	if p == nil {
		p = &probe{}
	}
	if opts.Paths.Home == "" {
		opts.Paths = testPaths(t)
	}
	if opts.Listen == "" {
		opts.Listen = "127.0.0.1:0"
	}
	d := &running{t: t, paths: opts.Paths, probe: p, out: &syncBuffer{}, logs: &syncBuffer{}, done: make(chan error, 1)}
	opts.Logger = slog.New(slog.NewTextHandler(d.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	opts.Stdout = d.out
	ctx, cancel := context.WithCancel(context.Background())
	d.cancel = cancel
	go func() { d.done <- run(ctx, opts, standInWiring(p)) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-d.done:
		case <-time.After(waitTimeout):
			t.Error("the daemon did not stop")
		}
	})

	deadline := time.Now().Add(waitTimeout)
	for {
		rt, err := ReadRuntime(context.Background(), opts.Paths)
		if err == nil {
			d.rt = rt
			return d
		}
		select {
		case err := <-d.done:
			d.done <- err
			t.Fatalf("the daemon stopped while starting: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the daemon did not start: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// wait returns the result of Run.
func (d *running) wait() error {
	d.t.Helper()
	select {
	case err := <-d.done:
		d.done <- err
		return err
	case <-time.After(waitTimeout):
		d.t.Fatal("the daemon did not stop")
		return nil
	}
}

func requireMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	st, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, want, st.Mode().Perm(), "mode of %s", path)
}

func TestRunEndToEnd(t *testing.T) {
	t.Setenv(config.EnvFake, "1")
	p := &probe{}
	d := startDaemon(t, Options{Version: "1.2.3-test"}, p)
	rt := d.rt

	// The runtime file describes this process and the real port.
	require.Equal(t, os.Getpid(), rt.PID)
	require.Equal(t, "1.2.3-test", rt.Version)
	require.WithinDuration(t, time.Now(), rt.StartedAt, time.Minute)
	u, err := url.Parse(rt.URL)
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1", u.Hostname())
	require.NotEqual(t, "0", u.Port())
	require.Len(t, rt.AdminSecret, secretLength)
	require.Len(t, rt.LocalToken, secretLength)
	require.NotEqual(t, rt.AdminSecret, rt.LocalToken)
	requireMode(t, d.paths.RuntimeFile(), 0o600)
	requireMode(t, d.paths.Home, 0o700)

	// The parts got what the runtime file advertises.
	deps := p.webDeps()
	require.Equal(t, rt.AdminSecret, deps.AdminSecret)
	require.Equal(t, rt.URL, deps.ListenURL)
	require.Equal(t, "1.2.3-test", deps.Version)
	require.NotNil(t, deps.MCP)
	require.NotNil(t, deps.Store)
	require.NotNil(t, deps.Audit)
	require.NotNil(t, deps.Shutdown)
	p.mu.Lock()
	require.Equal(t, rt.LocalToken, p.mcp.LocalToken)
	require.Equal(t, d.paths.Home, p.mcp.DataDir)
	p.mu.Unlock()

	// The fake mode comes with demo accounts.
	status, err := rt.Client().Status(context.Background())
	require.NoError(t, err)
	require.Len(t, status.Accounts, 2)
	require.Equal(t, "personal", status.Accounts[0].Label)
	require.Equal(t, core.StateReady, status.Accounts[0].State)

	// The MCP endpoint is mounted and takes the local token.
	req, err := http.NewRequest(http.MethodPost, rt.URL+"/mcp", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+rt.LocalToken)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.Equal(t, "mcp endpoint", string(body))

	// The control API rejects a wrong secret.
	req, err = http.NewRequest(http.MethodGet, rt.URL+"/internal/v1/status", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer wrong")
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	// The client does not get that far: a daemon that cannot prove to know
	// the secret of the client is not its daemon, and is not sent the secret.
	wrong := *rt
	wrong.AdminSecret = "wrong"
	_, err = wrong.Client().Status(context.Background())
	require.ErrorIs(t, err, errNotTheDaemon)

	// A second daemon on the same data directory fails at once.
	started := time.Now()
	err = run(context.Background(), Options{Paths: d.paths, Listen: "127.0.0.1:0", Stdout: io.Discard}, standInWiring(nil))
	require.ErrorIs(t, err, ErrAlreadyRunning)
	require.ErrorContains(t, err, d.paths.Home)
	require.Less(t, time.Since(started), 2*time.Second)
	// ... and leaves the runtime file of the first one alone.
	again, err := ReadRuntime(context.Background(), d.paths)
	require.NoError(t, err)
	require.Equal(t, rt, again)

	require.Contains(t, d.out.String(), "tgmcp is running at "+rt.URL)
	require.Empty(t, p.openedURLs(), "the browser is opened only on request")

	// A shutdown through the control API stops the daemon and cleans up.
	require.NoError(t, rt.Client().Shutdown(context.Background()))
	require.NoError(t, d.wait())
	require.NoFileExists(t, d.paths.RuntimeFile())
	_, err = ReadRuntime(context.Background(), d.paths)
	require.ErrorIs(t, err, ErrNotRunning)
	lock, err := acquireLock(d.paths.LockFile())
	require.NoError(t, err, "the lock is released")
	lock.release()
	require.FileExists(t, d.paths.AuditFile())

	// Neither the output nor the log, even at debug level, holds a secret.
	for _, text := range []string{d.out.String(), d.logs.String()} {
		require.NotContains(t, text, rt.AdminSecret)
		require.NotContains(t, text, rt.LocalToken)
	}
	require.Contains(t, d.logs.String(), "tgmcp daemon started")
	require.Contains(t, d.logs.String(), "tgmcp daemon stopped")
}

func TestRunRestartsOnTheSameDirectory(t *testing.T) {
	paths := testPaths(t)
	first := startDaemon(t, Options{Paths: paths}, nil)
	require.NoError(t, first.rt.Client().Shutdown(context.Background()))
	require.NoError(t, first.wait())

	second := startDaemon(t, Options{Paths: paths}, nil)
	require.NotEqual(t, first.rt.AdminSecret, second.rt.AdminSecret, "secrets are per process")
	require.NotEqual(t, first.rt.LocalToken, second.rt.LocalToken)
}

func TestRunStopsWithOpenStreams(t *testing.T) {
	d := startDaemon(t, Options{}, nil)

	resp, err := http.Get(d.rt.URL + "/stream")
	require.NoError(t, err)
	defer resp.Body.Close()
	buf := make([]byte, 16)
	_, err = resp.Body.Read(buf)
	require.NoError(t, err)

	// The stream would stay open forever: the daemon must cut it instead of
	// waiting for it.
	started := time.Now()
	d.cancel()
	require.NoError(t, d.wait())
	require.Less(t, time.Since(started), drainTimeout/2)
	_, err = io.ReadAll(resp.Body)
	_ = err // the stream ends, cleanly or not
	require.NoFileExists(t, d.paths.RuntimeFile())
}

func TestRunOpensTheBrowser(t *testing.T) {
	t.Run("browser available", func(t *testing.T) {
		p := &probe{}
		d := startDaemon(t, Options{OpenBrowser: true}, p)
		link := d.rt.URL + "/auth/exchange?token=one-time-token"
		require.Eventually(t, func() bool { return len(p.openedLaunchers()) == 1 }, waitTimeout, 10*time.Millisecond)

		// The opener got the path of a private file in the data directory,
		// and nothing of the link: the arguments of a process are public.
		launcher := p.openedLaunchers()[0]
		require.Equal(t, []string{launcher.path}, p.openedURLs())
		require.NotContains(t, launcher.path, "one-time-token")
		require.NotContains(t, launcher.path, "://")
		require.Equal(t, d.paths.Home, filepath.Dir(launcher.path))
		require.NoError(t, launcher.err)
		if runtime.GOOS != "windows" {
			require.Equal(t, os.FileMode(0o600), launcher.mode.Perm())
		}
		// The file sends the browser on to the link.
		require.Contains(t, launcher.content, `<meta http-equiv="refresh" content="0; url=`+link+`">`)
		require.Contains(t, launcher.content, `<a href="`+link+`"`)

		require.Eventually(t, func() bool {
			return strings.Contains(d.out.String(), "opened in your browser")
		}, waitTimeout, 10*time.Millisecond)
		// The link signs in: it is shown only if the browser cannot be opened.
		require.NotContains(t, d.out.String(), "one-time-token")
		require.NotContains(t, d.logs.String(), "one-time-token")

		// The launcher goes away with the daemon, like its link.
		require.FileExists(t, launcher.path)
		require.NoError(t, d.rt.Client().Shutdown(context.Background()))
		require.NoError(t, d.wait())
		require.NoFileExists(t, launcher.path)
	})

	t.Run("no browser", func(t *testing.T) {
		p := &probe{openErr: errors.New("no graphical session")}
		d := startDaemon(t, Options{OpenBrowser: true}, p)
		want := d.rt.URL + "/auth/exchange?token=one-time-token"
		require.Eventually(t, func() bool {
			return strings.Contains(d.out.String(), want)
		}, waitTimeout, 10*time.Millisecond)
		require.NotContains(t, d.logs.String(), "one-time-token")
		// A launcher nobody opened is not left behind.
		require.Len(t, p.openedLaunchers(), 1)
		require.NoFileExists(t, p.openedLaunchers()[0].path)
		require.Empty(t, launcherFiles(t, d.paths))
	})
}

func TestRunFailsOnBusyPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()

	paths := testPaths(t)
	err = run(context.Background(), Options{Paths: paths, Listen: ln.Addr().String(), Stdout: io.Discard}, standInWiring(nil))
	require.ErrorContains(t, err, "listen on "+ln.Addr().String())
	require.NoFileExists(t, paths.RuntimeFile())
	// The failed start released the lock.
	lock, err := acquireLock(paths.LockFile())
	require.NoError(t, err)
	lock.release()
}

func TestRunUsesTheConfiguredListenAddress(t *testing.T) {
	// TGMCP_LISTEN applies when the option is empty, through store.ListenAddr.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())
	t.Setenv(config.EnvListen, addr)

	paths := testPaths(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, Options{Paths: paths, Stdout: io.Discard}, standInWiring(nil)) }()
	require.Eventually(t, func() bool {
		rt, err := ReadRuntime(context.Background(), paths)
		return err == nil && rt.URL == "http://"+addr
	}, waitTimeout, 10*time.Millisecond)
	cancel()
	require.NoError(t, <-done)
}

func TestLocalURL(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:8484":   "http://127.0.0.1:8484",
		"0.0.0.0:8484":     "http://127.0.0.1:8484",
		"[::]:8484":        "http://127.0.0.1:8484",
		"[::1]:9000":       "http://[::1]:9000",
		"192.168.1.5:8484": "http://192.168.1.5:8484",
	}
	for addr, want := range cases {
		tcpAddr, err := net.ResolveTCPAddr("tcp", addr)
		require.NoError(t, err)
		require.Equal(t, want, localURL(tcpAddr), addr)
	}
}

func TestRuntimeFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runtime.json")
	rt := &Runtime{
		PID: 42, StartedAt: time.Now().UTC().Truncate(time.Second), Version: "v1",
		URL: "http://127.0.0.1:1234", AdminSecret: "admin", LocalToken: "local",
	}
	require.NoError(t, writeRuntime(path, rt))
	requireMode(t, path, 0o600)
	got, err := loadRuntime(path)
	require.NoError(t, err)
	require.Equal(t, rt, got)

	// Replacing the file is atomic: a reader sees the old or the new content,
	// never a partial file.
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			next := *rt
			next.PID = 100 + i
			next.AdminSecret = strings.Repeat("s", 1+i%4000)
			if err := writeRuntime(path, &next); err != nil {
				t.Errorf("write: %v", err)
				return
			}
		}
	})
	for range 500 {
		got, err := loadRuntime(path)
		require.NoError(t, err, "a reader saw a partial runtime file")
		require.Equal(t, "local", got.LocalToken)
	}
	close(stop)
	wg.Wait()
	requireMode(t, path, 0o600)

	// No temporary file is left behind.
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

func TestLockIsExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.lock")
	first, err := acquireLock(path)
	require.NoError(t, err)

	_, err = acquireLock(path)
	require.ErrorIs(t, err, ErrAlreadyRunning)

	first.release()
	second, err := acquireLock(path)
	require.NoError(t, err)
	second.release()
	require.FileExists(t, path, "the lock file is never removed")
}

// deadPID returns the PID of a process that has ended.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	require.NoError(t, cmd.Run())
	return cmd.Process.Pid
}

func TestReadRuntime(t *testing.T) {
	ctx := context.Background()
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		healthHandler("a", "v1")(w, r)
	}))
	defer healthy.Close()
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "some other program", http.StatusInternalServerError)
	}))
	defer broken.Close()
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	t.Run("no file", func(t *testing.T) {
		_, err := ReadRuntime(ctx, testPaths(t))
		require.ErrorIs(t, err, ErrNotRunning)
	})
	t.Run("unusable file", func(t *testing.T) {
		paths := testPaths(t)
		for _, content := range []string{"", "not json", "{}", `{"pid":1}`, `{"url":"http://127.0.0.1:1"}`} {
			require.NoError(t, os.WriteFile(paths.RuntimeFile(), []byte(content), 0o600))
			_, err := ReadRuntime(ctx, paths)
			require.ErrorIs(t, err, ErrNotRunning, "content %q", content)
		}
	})
	t.Run("running", func(t *testing.T) {
		paths := testPaths(t)
		want := &Runtime{PID: os.Getpid(), URL: healthy.URL, AdminSecret: "a", LocalToken: "l", StartedAt: time.Now().UTC().Truncate(time.Second)}
		require.NoError(t, writeRuntime(paths.RuntimeFile(), want))
		got, err := ReadRuntime(ctx, paths)
		require.NoError(t, err)
		require.Equal(t, want, got)
	})
	t.Run("stale file of a dead process", func(t *testing.T) {
		paths := testPaths(t)
		require.NoError(t, writeRuntime(paths.RuntimeFile(), &Runtime{PID: deadPID(t), URL: closed.URL}))
		_, err := ReadRuntime(ctx, paths)
		require.ErrorIs(t, err, ErrNotRunning)
	})
	t.Run("stale file whose port belongs to another program", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("no process check on Windows")
		}
		paths := testPaths(t)
		require.NoError(t, writeRuntime(paths.RuntimeFile(), &Runtime{PID: deadPID(t), URL: healthy.URL, AdminSecret: "a"}))
		_, err := ReadRuntime(ctx, paths)
		require.ErrorIs(t, err, ErrNotRunning)
	})
	t.Run("a daemon that knows another secret", func(t *testing.T) {
		paths := testPaths(t)
		require.NoError(t, writeRuntime(paths.RuntimeFile(), &Runtime{PID: os.Getpid(), URL: healthy.URL, AdminSecret: "b"}))
		_, err := ReadRuntime(ctx, paths)
		require.ErrorIs(t, err, ErrNotRunning)
	})
	t.Run("a runtime file without a secret", func(t *testing.T) {
		paths := testPaths(t)
		require.NoError(t, writeRuntime(paths.RuntimeFile(), &Runtime{PID: os.Getpid(), URL: healthy.URL}))
		_, err := ReadRuntime(ctx, paths)
		require.ErrorIs(t, err, ErrNotRunning)
	})
	t.Run("process alive but not answering", func(t *testing.T) {
		paths := testPaths(t)
		require.NoError(t, writeRuntime(paths.RuntimeFile(), &Runtime{PID: os.Getpid(), URL: closed.URL}))
		_, err := ReadRuntime(ctx, paths)
		require.ErrorIs(t, err, ErrNotRunning)
	})
	t.Run("unhealthy answer", func(t *testing.T) {
		paths := testPaths(t)
		require.NoError(t, writeRuntime(paths.RuntimeFile(), &Runtime{PID: os.Getpid(), URL: broken.URL}))
		_, err := ReadRuntime(ctx, paths)
		require.ErrorIs(t, err, ErrNotRunning)
	})
	t.Run("canceled", func(t *testing.T) {
		paths := testPaths(t)
		require.NoError(t, writeRuntime(paths.RuntimeFile(), &Runtime{PID: os.Getpid(), URL: healthy.URL, AdminSecret: "a"}))
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		_, err := ReadRuntime(canceled, paths)
		require.ErrorIs(t, err, context.Canceled)
	})
}

// stopBackground stops a daemon started by EnsureRunning and waits until its
// process is gone, killing it if it does not stop by itself.
func stopBackground(t *testing.T, paths config.Paths) {
	t.Helper()
	rt, err := loadRuntime(paths.RuntimeFile())
	if err != nil {
		return
	}
	if rt.PID == os.Getpid() {
		t.Fatalf("refusing to stop the test process")
	}
	_ = rt.Client().Shutdown(context.Background())
	deadline := time.Now().Add(waitTimeout)
	for processAlive(rt.PID) && runtime.GOOS != "windows" {
		if time.Now().After(deadline) {
			if proc, err := os.FindProcess(rt.PID); err == nil {
				_ = proc.Kill()
			}
			t.Errorf("background daemon %d had to be killed", rt.PID)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestEnsureRunning(t *testing.T) {
	t.Setenv(envHelper, "1")
	paths := testPaths(t)
	t.Cleanup(func() { stopBackground(t, paths) })
	ctx := context.Background()

	rt, err := EnsureRunning(ctx, paths)
	require.NoError(t, err)
	require.NotEqual(t, os.Getpid(), rt.PID, "the daemon is another process")
	require.Equal(t, "helper", rt.Version)
	requireMode(t, paths.LogFile(), 0o600)
	requireMode(t, paths.RuntimeFile(), 0o600)

	// A running daemon is found, not started again.
	again, err := EnsureRunning(ctx, paths)
	require.NoError(t, err)
	require.Equal(t, rt, again)

	// The daemon serves its control API with the secrets of the file.
	link, err := rt.Client().LoginLink(ctx)
	require.NoError(t, err)
	require.Equal(t, rt.URL+"/auth/exchange?token=one-time-token", link.URL)

	// Stop waits until the daemon has released the data directory; stopping
	// again finds nothing to stop.
	stopCtx, cancel := context.WithTimeout(ctx, waitTimeout)
	defer cancel()
	require.NoError(t, Stop(stopCtx, paths))
	require.NoFileExists(t, paths.RuntimeFile())
	require.ErrorIs(t, Stop(stopCtx, paths), ErrNotRunning)

	// The next call starts a new daemon.
	next, err := EnsureRunning(ctx, paths)
	require.NoError(t, err)
	require.NotEqual(t, rt.PID, next.PID)
	require.NotEqual(t, rt.AdminSecret, next.AdminSecret)
}

func TestEnsureRunningConcurrently(t *testing.T) {
	t.Setenv(envHelper, "1")
	paths := testPaths(t)
	t.Cleanup(func() { stopBackground(t, paths) })

	const callers = 6
	results := make([]*Runtime, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() { results[i], errs[i] = EnsureRunning(context.Background(), paths) })
	}
	wg.Wait()
	for i := range callers {
		require.NoError(t, errs[i])
		require.Equal(t, results[0], results[i], "every caller finds the same daemon")
	}

	// Exactly one daemon: once it is stopped, nothing answers anymore.
	stopBackground(t, paths)
	time.Sleep(300 * time.Millisecond)
	_, err := ReadRuntime(context.Background(), paths)
	require.ErrorIs(t, err, ErrNotRunning)
}

func TestEnsureRunningReportsAFailedStart(t *testing.T) {
	t.Setenv(envHelper, "1")
	t.Setenv(envHelperMode, "fail")
	paths := testPaths(t)
	require.NoError(t, os.WriteFile(paths.LogFile(), []byte("an old line of an earlier run\n"), 0o644))

	started := time.Now()
	_, err := EnsureRunning(context.Background(), paths)
	require.Error(t, err)
	require.Less(t, time.Since(started), startTimeout/2, "a daemon that exits is not waited for")
	require.ErrorContains(t, err, "exit status 1")
	require.ErrorContains(t, err, "boom: the helper daemon cannot start")
	require.ErrorContains(t, err, paths.LogFile())
	require.NotContains(t, err.Error(), "an old line", "only the log of this start is quoted")
	requireMode(t, paths.LogFile(), 0o600)
}

func TestEnsureRunningCanceled(t *testing.T) {
	t.Setenv(envHelper, "1")
	paths := testPaths(t)
	t.Cleanup(func() { stopBackground(t, paths) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := EnsureRunning(ctx, paths)
	require.ErrorIs(t, err, context.Canceled)
	// Nothing was started for a caller that had already given up.
	require.NoFileExists(t, paths.LogFile())
}

func TestFakeManagerCompletesQRLogins(t *testing.T) {
	m := newFakeManager()
	m.scanDelay = 20 * time.Millisecond
	require.NoError(t, m.Start(context.Background()))
	require.Len(t, m.Accounts(), 2)

	ctx := context.Background()
	status, err := m.LoginBegin(ctx, "")
	require.NoError(t, err)
	status, err = m.LoginStartQR(ctx, status.AccountID)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepQR, status.Step)
	require.Eventually(t, func() bool {
		st, err := m.LoginStatus(status.AccountID)
		return err == nil && st.Step == core.LoginStepDone
	}, waitTimeout, 5*time.Millisecond)
	require.Len(t, m.Accounts(), 3)

	// The limit of the real manager applies.
	_, err = m.LoginBegin(ctx, "")
	require.ErrorIs(t, err, core.ErrAccountLimit)
	require.NoError(t, m.Close())
}

func TestFakeManagerCloseWithPendingScan(t *testing.T) {
	m := newFakeManager()
	m.scanDelay = time.Hour
	require.NoError(t, m.Start(context.Background()))
	status, err := m.LoginBegin(context.Background(), "")
	require.NoError(t, err)
	_, err = m.LoginStartQR(context.Background(), status.AccountID)
	require.NoError(t, err)
	time.Sleep(20 * time.Millisecond)

	done := make(chan error, 1)
	go func() { done <- m.Close() }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(waitTimeout):
		t.Fatal("Close waits for a scan that is an hour away")
	}
}

func TestLogLevel(t *testing.T) {
	require.Equal(t, slog.LevelInfo, logLevel(""))
	require.Equal(t, slog.LevelInfo, logLevel("nonsense"))
	require.Equal(t, slog.LevelDebug, logLevel(" DEBUG "))
	require.Equal(t, slog.LevelWarn, logLevel("warn"))
	require.Equal(t, slog.LevelError, logLevel("error"))

	t.Setenv(config.EnvLogLevel, "warn")
	var buf bytes.Buffer
	logger := NewLogger(&buf)
	logger.Info("hidden")
	logger.Warn("shown")
	require.NotContains(t, buf.String(), "hidden")
	require.Contains(t, buf.String(), "shown")
}

func TestClientErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/v1/tokens/a b":
			require.Equal(t, http.MethodDelete, r.Method)
			writeJSON(w, http.StatusNotFound, core.ErrorResponse{Error: "Token not found.", Code: "not_found"})
		case "/internal/v1/status":
			http.Error(w, "plain text failure", http.StatusBadGateway)
		case "/healthz":
			writeJSON(w, http.StatusOK, core.HealthResponse{OK: false, Proof: core.HealthProof("s", r.URL.Query().Get("nonce"))})
		default:
			_, _ = io.WriteString(w, "not json")
		}
	}))
	defer srv.Close()
	client := (&Runtime{URL: srv.URL + "/", AdminSecret: "s"}).Client()
	ctx := context.Background()

	err := client.RevokeToken(ctx, "a b")
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, APIError{Status: http.StatusNotFound, Code: "not_found", Message: "Token not found."}, *apiErr)

	_, err = client.Status(ctx)
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusBadGateway, apiErr.Status)
	require.Equal(t, "the tgmcp daemon answered HTTP 502 Bad Gateway", apiErr.Error())

	_, err = client.Health(ctx)
	require.ErrorContains(t, err, "not healthy")
	_, err = client.Tokens(ctx)
	require.ErrorContains(t, err, "unexpected answer")

	srv.Close()
	_, err = client.Status(ctx)
	require.ErrorContains(t, err, "cannot reach the tgmcp daemon")
	require.NotContains(t, err.Error(), "Bearer")
}

var _ core.Manager = (*fakeManager)(nil)
