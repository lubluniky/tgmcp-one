// Package web serves the admin UI (accounts, Telegram login, settings, access
// tokens, activity), its REST API, and the control API used by the CLI. It
// also mounts the MCP endpoint.
//
// Routes, see docs/ARCHITECTURE.md:
//
//	GET  /healthz              no authentication
//	GET  /, /assets/…          the embedded UI; "/" needs the session cookie
//	     /auth/…               one-time login link, password login, logout
//	     /api/v1/…             REST API of the UI, session cookie and key
//	     /internal/v1/…        control API of the CLI, admin secret, loopback
//	     /mcp                  Deps.MCP, untouched
//	     /.well-known/…        404, reserved
package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"

	"github.com/lubluniky/tgmcp-one/internal/audit"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/store"
)

// Deps are the dependencies of the HTTP server.
type Deps struct {
	Manager core.Manager
	Store   *store.Store
	Audit   *audit.Log
	Logger  *slog.Logger
	// MCP is the handler of the MCP endpoint, mounted at /mcp. It does its own
	// authentication. Nil serves 404 there.
	MCP http.Handler
	// AdminSecret is the per-process secret that authenticates the CLI on
	// /internal/v1/ ("Authorization: Bearer <secret>"). See core/control.go.
	AdminSecret string
	// Version is the tgmcp version.
	Version string
	// StartedAt is when the daemon started.
	StartedAt time.Time
	// ListenURL is the base URL of the listener, e.g. "http://127.0.0.1:8484".
	// The external URL, if any, comes from Store.PublicURL.
	ListenURL string
	// Shutdown asks the daemon to stop gracefully. It must not block.
	Shutdown func()
}

const (
	// sseKeepAlive is how often an idle event stream gets a comment line, so
	// that proxies do not close it.
	sseKeepAlive = 20 * time.Second
	// Refused sign-in attempts are logged for the first few, then at most
	// once per interval.
	rejectionLogFirst    = 10
	rejectionLogInterval = time.Second
)

// server is the root handler.
type server struct {
	deps Deps
	log  *slog.Logger
	mux  *http.ServeMux
	ui   *uiFiles

	// now is the clock, replaced in tests.
	now func() time.Time

	// localURL is the base URL to reach the listener from this machine.
	localURL string
	// listenHost and listenPort are the host and port of Deps.ListenURL;
	// listenDefaultPort is the port a Host header without one stands for.
	listenHost, listenPort, listenDefaultPort string
	cookieName                                string

	sessions *sessionTable
	links    *linkTable
	logins   *loginSet
	// passwords limits the checks of the admin password.
	passwords *passwordLimiter
	// rejections limits the log lines about refused sign-in attempts. They
	// need no session, and the log of the daemon is not rotated while it
	// runs: one line each would let anybody who reaches the port fill the
	// disk.
	rejections  rate.Sometimes
	crossOrigin *http.CrossOriginProtection

	keepAlive time.Duration
	streams   atomic.Int32
	// binary is the absolute path of the running executable, for the
	// connection snippets of the UI.
	binary string
}

// New returns the root HTTP handler of the daemon.
//
// The handler serves long-lived streams (the MCP endpoint and the event stream
// of the UI), which lift the write deadline of the http.Server for themselves.
// A WriteTimeout of that server must be longer than operationTimeout: the
// other handlers answer only when their Telegram operation is done.
//
// FROZEN SIGNATURE: the daemon wires the application through this function.
func New(d Deps) (http.Handler, error) {
	return newServer(d)
}

func newServer(d Deps) (*server, error) {
	if d.Manager == nil {
		return nil, errors.New("web: Deps.Manager is required")
	}
	if d.Store == nil {
		return nil, errors.New("web: Deps.Store is required")
	}
	u, err := url.Parse(d.ListenURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, fmt.Errorf("web: Deps.ListenURL %q is not an http(s) base URL", d.ListenURL)
	}
	ui, err := loadUI()
	if err != nil {
		return nil, fmt.Errorf("web: load embedded UI: %w", err)
	}

	s := &server{
		deps:              d,
		log:               d.Logger,
		ui:                ui,
		now:               time.Now,
		listenHost:        strings.ToLower(u.Hostname()),
		listenDefaultPort: defaultPort(u.Scheme),
		sessions:          newSessionTable(),
		links:             newLinkTable(),
		logins:            newLoginSet(),
		passwords:         newPasswordLimiter(),
		crossOrigin:       http.NewCrossOriginProtection(),
		keepAlive:         sseKeepAlive,
	}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	s.rejections.First, s.rejections.Interval = rejectionLogFirst, rejectionLogInterval
	s.listenPort = u.Port()
	if s.listenPort == "" {
		s.listenPort = s.listenDefaultPort
	}
	// Cookies are not isolated by port: name the cookie after the port so
	// that two daemons on one host do not overwrite each other's session.
	s.cookieName = "tgmcp_session_" + s.listenPort
	s.localURL = localBaseURL(u)
	s.binary = "tgmcp"
	if exe, err := os.Executable(); err == nil {
		s.binary = exe
	}
	s.mux = s.routes()
	return s, nil
}

// localBaseURL returns the base URL of the listener as reachable from this
// machine: a wildcard listen host is replaced with the loopback address.
func localBaseURL(u *url.URL) string {
	host := u.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil && ip.IsUnspecified() {
		host = "127.0.0.1"
		if ip.Is6() && !ip.Is4In6() {
			host = "::1"
		}
	}
	if port := u.Port(); port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return u.Scheme + "://" + host
}

func defaultPort(scheme string) string {
	if scheme == "https" {
		return "443"
	}
	return "80"
}

// apiRoute is one endpoint of the REST API of the UI.
type apiRoute struct {
	// pattern is the http.ServeMux pattern: method and path.
	pattern string
	handler http.HandlerFunc
}

// apiRoutes is the route table of the REST API of the UI. All of it is
// served behind requireSession; the tests walk this table to check that no
// endpoint answers without the session key.
func (s *server) apiRoutes() []apiRoute {
	return []apiRoute{
		{"GET /api/v1/state", s.handleState},
		{"GET /api/v1/events", s.handleEvents},

		{"GET /api/v1/accounts", s.handleAccounts},
		{"PATCH /api/v1/accounts/{id}", s.handleAccountUpdate},
		{"POST /api/v1/accounts/{id}/default", s.handleAccountDefault},
		{"DELETE /api/v1/accounts/{id}", s.handleAccountRemove},

		{"POST /api/v1/logins", s.handleLoginBegin},
		{"GET /api/v1/logins/{id}", s.handleLoginStatus},
		{"DELETE /api/v1/logins/{id}", s.handleLoginCancel},
		{"POST /api/v1/logins/{id}/phone", s.handleLoginPhone},
		{"POST /api/v1/logins/{id}/resend", s.handleLoginResend},
		{"POST /api/v1/logins/{id}/code", s.handleLoginCode},
		{"POST /api/v1/logins/{id}/password", s.handleLoginPassword},
		{"POST /api/v1/logins/{id}/qr", s.handleLoginQR},
		{"GET /api/v1/logins/{id}/qr.svg", s.handleLoginQRImage},

		{"GET /api/v1/settings", s.handleSettings},
		{"PATCH /api/v1/settings", s.handleSettingsUpdate},
		{"PUT /api/v1/settings/password", s.handlePasswordSet},
		{"DELETE /api/v1/settings/password", s.handlePasswordRemove},

		{"DELETE /api/v1/sessions", s.handleSessionsRevoke},

		{"GET /api/v1/tokens", s.handleTokens},
		{"POST /api/v1/tokens", s.handleTokenCreate(http.StatusCreated)},
		{"DELETE /api/v1/tokens/{id}", s.handleTokenRevoke},

		{"GET /api/v1/activity", s.handleActivity},
	}
}

func (s *server) routes() *http.ServeMux {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("/.well-known/", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})

	// The UI.
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /assets/", s.handleAsset)

	// Browser sign-in.
	mux.HandleFunc("GET /auth/exchange", s.handleExchange)
	mux.Handle("POST /auth/login", s.browserWrite(http.HandlerFunc(s.handlePasswordLogin)))
	mux.Handle("POST /auth/logout", s.browserWrite(http.HandlerFunc(s.handleLogout)))
	mux.HandleFunc("/auth/", s.handleNoEndpoint)

	// REST API of the UI.
	api := http.NewServeMux()
	for _, route := range s.apiRoutes() {
		api.HandleFunc(route.pattern, route.handler)
	}
	api.HandleFunc("/api/v1/", s.handleNoEndpoint)
	mux.Handle("/api/v1/", s.browserWrite(s.requireSession(api)))

	// Control API of the CLI, see core/control.go.
	control := http.NewServeMux()
	control.HandleFunc("GET /internal/v1/status", s.handleControlStatus)
	control.HandleFunc("POST /internal/v1/login-link", s.handleControlLoginLink)
	control.HandleFunc("POST /internal/v1/shutdown", s.handleControlShutdown)
	control.HandleFunc("GET /internal/v1/tokens", s.handleTokens)
	control.HandleFunc("POST /internal/v1/tokens", s.handleTokenCreate(http.StatusOK))
	control.HandleFunc("DELETE /internal/v1/tokens/{id}", s.handleTokenRevoke)
	control.HandleFunc("/internal/v1/", s.handleNoEndpoint)
	mux.Handle("/internal/v1/", s.requireAdminSecret(control))

	return mux
}

// ServeHTTP checks the Host header, hands /mcp to the MCP handler untouched
// and serves everything else with the security headers of the admin
// application.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.hostAllowed(r) {
		setSecurityHeaders(w.Header())
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "Forbidden: this host name is not allowed. "+
			"If tgmcp is reached through another address, set it as the public URL "+
			"(TGMCP_PUBLIC_URL or Settings → Network).", http.StatusForbidden)
		return
	}
	if r.URL.Path == "/mcp" || strings.HasPrefix(r.URL.Path, "/mcp/") {
		if s.deps.MCP == nil {
			http.NotFound(w, r)
			return
		}
		// MCP responses may be long-lived. The MCP handler lifts the write
		// deadline of the server itself, once it knows the caller: lifting it
		// here would give a caller without a token a connection that is never
		// timed out.
		s.deps.MCP.ServeHTTP(w, r)
		return
	}
	setSecurityHeaders(w.Header())
	s.mux.ServeHTTP(w, r)
}

// handleHealth answers without authentication. With a "nonce" query
// parameter it also proves that this is the daemon of the runtime file, see
// core.HealthResponse.Proof: the CLI and the stdio bridge send nothing to an
// address that cannot.
//
// The proof is an HMAC over a fixed prefix and the nonce, and the nonce has a
// fixed alphabet: the endpoint signs nothing that means anything elsewhere.
func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	health := core.HealthResponse{OK: true, Version: s.deps.Version}
	if nonce := r.URL.Query().Get("nonce"); s.deps.AdminSecret != "" && validHealthNonce(nonce) {
		health.Proof = core.HealthProof(s.deps.AdminSecret, nonce)
	}
	writeJSON(w, http.StatusOK, health)
}

// validHealthNonce reports whether nonce is 16 to 128 characters of
// [A-Za-z0-9_-], as core.HealthResponse specifies. Anything else gets no
// proof.
func validHealthNonce(nonce string) bool {
	if len(nonce) < 16 || len(nonce) > 128 {
		return false
	}
	for i := 0; i < len(nonce); i++ {
		c := nonce[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// handleNoEndpoint answers unknown paths and methods of the JSON APIs.
func (s *server) handleNoEndpoint(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusNotFound, "not_found", "No such API endpoint.")
}
