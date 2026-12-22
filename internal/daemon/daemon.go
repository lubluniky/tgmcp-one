// Package daemon is the long-running tgmcp process: it owns the Telegram
// sessions and serves the admin UI, the control API and the MCP endpoint on
// one listener. Exactly one daemon runs per data directory.
//
// The package also holds what other processes need to reach the daemon: the
// runtime file (ReadRuntime), starting it in the background (EnsureRunning)
// and a client of its control API (Client).
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/lubluniky/tgmcp-one/internal/audit"
	"github.com/lubluniky/tgmcp-one/internal/chathooks"
	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/mcpserver"
	"github.com/lubluniky/tgmcp-one/internal/store"
	"github.com/lubluniky/tgmcp-one/internal/tgcore"
	"github.com/lubluniky/tgmcp-one/internal/web"
	"github.com/lubluniky/tgmcp-one/plugins/commands"
)

// Options configure the daemon.
type Options struct {
	// Paths is the data directory.
	Paths config.Paths
	// Listen overrides the listen address from the environment and settings.
	Listen string
	// OpenBrowser opens the admin UI in the browser once the daemon is up.
	OpenBrowser bool
	// Version is the tgmcp version.
	Version string
	// Logger is the structured logger. Nil logs to stderr at the level of
	// TGMCP_LOG_LEVEL.
	Logger *slog.Logger
	// Stdout receives the few lines meant for the person who started the
	// daemon, such as its URL. Nil means os.Stdout.
	Stdout io.Writer
}

// Runtime describes a running daemon. It is written to
// config.Paths.RuntimeFile with mode 0600 when the daemon starts and removed
// when it stops. It holds per-process secrets.
type Runtime struct {
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"started_at"`
	Version   string    `json:"version"`
	// URL is the base URL to reach the daemon locally, e.g.
	// "http://127.0.0.1:8484".
	URL string `json:"url"`
	// AdminSecret authenticates the CLI on the control API (/internal/v1/).
	AdminSecret string `json:"admin_secret"`
	// LocalToken authenticates the stdio bridge on the MCP endpoint (/mcp).
	LocalToken string `json:"local_token"`
}

// ErrNotRunning is returned when no daemon runs on the data directory.
var ErrNotRunning = errors.New("tgmcp daemon is not running")

// ErrAlreadyRunning is returned by Run when another daemon holds the data
// directory.
var ErrAlreadyRunning = errors.New("tgmcp daemon is already running")

// ExitCodeAlreadyRunning is the exit status of `tgmcp serve` when Run fails
// with ErrAlreadyRunning. EnsureRunning relies on it to tell a daemon that
// lost the race for the data directory from one that failed to start.
const ExitCodeAlreadyRunning = 4

const (
	// secretLength is the length of the per-process secrets: 48 base62
	// characters, 285 bits.
	secretLength = 48

	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 2 * time.Minute
	maxHeaderBytes    = 64 << 10

	// drainTimeout bounds the wait for requests in flight at shutdown.
	drainTimeout = 10 * time.Second
	// streamGrace is how long ordinary requests get to finish at shutdown
	// before the long-lived streams (MCP calls, the event stream of the UI),
	// which would never end by themselves, are cut.
	streamGrace = time.Second
)

// readTimeout bounds how long a client may take to send one request, headers
// and body. Without it a client that announces a body and never sends it
// keeps its connection forever, whatever the route and without any token.
// It does not limit responses: net/http lifts the deadline once the body has
// been read, so the event stream of the UI and long MCP calls are unaffected.
// Requests are small (at most 1 MiB, a tool call). A variable for the tests.
var readTimeout = time.Minute

// writeTimeout bounds how long a client may take to read a response. Without
// it a client that asks for more than it reads keeps its connection forever,
// again without any token. The responses that are long-lived by design lift
// it for themselves: the event stream of the UI, and the MCP endpoint once
// the caller is authenticated. It must stay well above the two minutes the
// admin API gives a Telegram operation before it answers. A variable for the
// tests.
var writeTimeout = 5 * time.Minute

// Run runs the daemon in the foreground until ctx is done or a shutdown is
// requested through the control API.
func Run(ctx context.Context, opts Options) error {
	return run(ctx, opts, productionWiring())
}

// wiring is how the daemon builds its parts and talks to the outside. Tests
// replace it, as do the parts that are developed separately.
type wiring struct {
	// newManager builds the Telegram layer.
	newManager func(opts Options, st *store.Store, logger *slog.Logger) (core.Manager, error)
	// newMCP builds the handler of the MCP endpoint.
	newMCP func(mcpserver.Deps) (http.Handler, error)
	// newWeb builds the root handler.
	newWeb func(web.Deps) (http.Handler, error)
	// openFile opens a local file in the browser of the user: the launcher
	// page of a login link, never the link itself (OpenLoginLink).
	openFile func(path string) error
}

func productionWiring() wiring {
	return wiring{
		newManager: func(opts Options, st *store.Store, logger *slog.Logger) (core.Manager, error) {
			if os.Getenv(config.EnvFake) == "1" {
				logger.Warn("TGMCP_FAKE=1: using fake Telegram accounts, nothing is sent to Telegram")
				return newFakeManager(), nil
			}
			return tgcore.New(tgcore.Options{Store: st, Paths: opts.Paths, Logger: logger, Version: opts.Version})
		},
		newMCP:   mcpserver.NewHTTPHandler,
		newWeb:   web.New,
		openFile: OpenFile,
	}
}

func run(ctx context.Context, opts Options, w wiring) (err error) {
	logger := opts.Logger
	if logger == nil {
		logger = NewLogger(os.Stderr)
	}
	out := opts.Stdout
	if out == nil {
		out = os.Stdout
	}
	paths := opts.Paths
	if paths.Home == "" {
		return errors.New("daemon: no data directory")
	}

	lock, err := acquireLock(paths.LockFile())
	if err != nil {
		if errors.Is(err, ErrAlreadyRunning) {
			return fmt.Errorf("%w on %s", ErrAlreadyRunning, paths.Home)
		}
		return fmt.Errorf("lock the data directory: %w", err)
	}
	defer lock.release()
	// Launcher pages of login links (OpenLoginLink) left by an earlier daemon
	// hold links that died with it; those of this daemon die when it stops.
	// Only the holder of the lock cleans up, before it can hand out a link
	// and after it has stopped serving.
	RemoveLaunchers(paths, 0)
	defer RemoveLaunchers(paths, 0)
	// Deferred here to run last but one, after the accounts and the audit log
	// are closed. Only the holder of the lock writes the file, so it is ours
	// to remove.
	runtimeWritten := false
	defer func() {
		if !runtimeWritten {
			return
		}
		if rerr := os.Remove(paths.RuntimeFile()); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			logger.Warn("remove the runtime file", "error", rerr)
		}
	}()

	st, err := store.Open(paths.StateFile())
	if err != nil {
		return err
	}
	auditLog, err := audit.New(paths.AuditFile())
	if err != nil {
		return fmt.Errorf("open the audit log: %w", err)
	}
	defer func() {
		if cerr := auditLog.Close(); cerr != nil {
			logger.Warn("close the audit log", "error", cerr)
		}
	}()

	adminSecret, err := store.NewSecret(secretLength)
	if err != nil {
		return err
	}
	localToken, err := store.NewSecret(secretLength)
	if err != nil {
		return err
	}

	addr := opts.Listen
	if addr == "" {
		addr = st.ListenAddr()
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}
	defer ln.Close()
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		return fmt.Errorf("listen on %s: unexpected address type %T", addr, ln.Addr())
	}
	baseURL := localURL(tcpAddr)

	manager, err := w.newManager(opts, st, logger)
	if err != nil {
		return fmt.Errorf("set up Telegram accounts: %w", err)
	}
	// The accounts live until the HTTP server has drained, not until ctx is
	// done, so that requests in flight at shutdown can still finish.
	managerCtx, stopManager := context.WithCancel(context.WithoutCancel(ctx))
	defer stopManager()
	if err := manager.Start(managerCtx); err != nil {
		return fmt.Errorf("start Telegram accounts: %w", err)
	}
	defer func() {
		if cerr := manager.Close(); cerr != nil {
			logger.Warn("stop Telegram accounts", "error", cerr)
		}
	}()

	shutdown := make(chan struct{})
	var shutdownOnce sync.Once
	requestShutdown := func() { shutdownOnce.Do(func() { close(shutdown) }) }

	startedAt := time.Now().UTC()
	plugin, err := commands.Open(paths.Home, logger)
	if err != nil {
		return fmt.Errorf("commands plugin: %w", err)
	}
	hooks, err := chathooks.New(chathooks.Options{Manager: manager, Store: st, Logger: logger})
	if err != nil {
		return fmt.Errorf("chat hooks: %w", err)
	}
	mcpHandler, err := w.newMCP(mcpserver.Deps{
		Commands:   plugin,
		Hooks:      hooks,
		Manager:    manager,
		Store:      st,
		Audit:      auditLog,
		Logger:     logger,
		Version:    opts.Version,
		DataDir:    paths.Home,
		LocalToken: localToken,
	})
	if err != nil {
		return fmt.Errorf("set up the MCP endpoint: %w", err)
	}
	handler, err := w.newWeb(web.Deps{
		Manager:     manager,
		Store:       st,
		Audit:       auditLog,
		Logger:      logger,
		MCP:         mcpHandler,
		AdminSecret: adminSecret,
		Version:     opts.Version,
		StartedAt:   startedAt,
		ListenURL:   baseURL,
		Shutdown:    requestShutdown,
	})
	if err != nil {
		return fmt.Errorf("set up the admin UI: %w", err)
	}

	// Requests derive their context from streamCtx: canceling it ends the
	// long-lived streams at shutdown.
	streamCtx, cutStreams := context.WithCancel(context.Background())
	defer cutStreams()
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		// The MCP endpoint and the event stream of the UI are long-lived
		// responses: they lift the write deadline for themselves.
		WriteTimeout:   writeTimeout,
		IdleTimeout:    idleTimeout,
		MaxHeaderBytes: maxHeaderBytes,
		ErrorLog:       slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
		BaseContext:    func(net.Listener) context.Context { return streamCtx },
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	rt := &Runtime{
		PID:         os.Getpid(),
		StartedAt:   startedAt,
		Version:     opts.Version,
		URL:         baseURL,
		AdminSecret: adminSecret,
		LocalToken:  localToken,
	}
	if err := writeRuntime(paths.RuntimeFile(), rt); err != nil {
		_ = srv.Close()
		return fmt.Errorf("write the runtime file: %w", err)
	}
	runtimeWritten = true
	// A caller that started this daemon in the background finds it now.
	startReady()

	logger.Info("tgmcp daemon started", "url", baseURL, "data_dir", paths.Home, "version", opts.Version, "pid", rt.PID)
	fmt.Fprintf(out, "tgmcp is running at %s\n", baseURL)
	if !tcpAddr.IP.IsLoopback() {
		logger.Warn("LISTENING ON A NON-LOOPBACK ADDRESS: the admin UI and the MCP endpoint are reachable from the network. "+
			"Put tgmcp behind a reverse proxy with TLS, or listen on 127.0.0.1.", "listen", ln.Addr().String())
	}
	hooksCtx, stopHooks := context.WithCancel(ctx)
	hooksDone := make(chan struct{})
	go func() { defer close(hooksDone); hooks.Run(hooksCtx) }()
	defer func() { stopHooks(); <-hooksDone }()
	if plugin != nil {
		pluginCtx, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); plugin.Run(pluginCtx, manager) }()
		defer func() { stop(); <-done }()
		logger.Info("commands plugin enabled")
	}
	if opts.OpenBrowser {
		// In the background: a slow browser must not delay serving.
		go announce(ctx, rt.Client(), paths, w.openFile, out, logger)
	} else {
		fmt.Fprintln(out, "Run `tgmcp open` to sign in to the admin UI.")
	}

	select {
	case <-ctx.Done():
		logger.Info("stopping: signal received")
	case <-shutdown:
		logger.Info("stopping: requested through the control API")
	case err := <-serveErr:
		return fmt.Errorf("serve HTTP: %w", err)
	}

	// Stop accepting, let ordinary requests finish, then cut the streams.
	cut := time.AfterFunc(streamGrace, cutStreams)
	defer cut.Stop()
	drainCtx, cancelDrain := context.WithTimeout(context.Background(), drainTimeout)
	defer cancelDrain()
	if err := srv.Shutdown(drainCtx); err != nil {
		logger.Warn("requests did not finish in time, closing their connections", "error", err)
		_ = srv.Close()
	}
	logger.Info("tgmcp daemon stopped")
	return nil
}

// announce signs the browser of the user into the admin UI through a one-time
// login link, obtained from the control API like the CLI does. The browser is
// given the link in a launcher file, not on its command line. If no browser
// can be opened, the link is printed instead.
func announce(ctx context.Context, client *Client, paths config.Paths, openFile func(string) error, out io.Writer, logger *slog.Logger) {
	link, err := client.LoginLink(ctx)
	if err != nil {
		logger.Warn("cannot create a login link for the browser", "error", err)
		fmt.Fprintln(out, "Run `tgmcp open` to sign in to the admin UI.")
		return
	}
	if err := OpenLoginLink(paths, link.URL, openFile); err != nil {
		logger.Debug("cannot open a browser", "error", err)
		fmt.Fprintf(out, "Open this one-time link to sign in to the admin UI:\n  %s\n", link.URL)
		return
	}
	fmt.Fprintln(out, "The admin UI was opened in your browser.")
}

// localURL returns the base URL to reach a listener from this machine. A
// wildcard address is replaced by the IPv4 loopback address: the control API
// and the local token are accepted from loopback only. That also holds for
// "[::]", which is what Go reports for "0.0.0.0" too wherever the system can
// serve both address families on one socket.
func localURL(addr *net.TCPAddr) string {
	host := addr.IP.String()
	if addr.IP.IsUnspecified() {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(addr.Port))
}
