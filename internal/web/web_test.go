package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/audit"
	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/core/coretest"
	"github.com/lubluniky/tgmcp-one/internal/store"
)

const testAdminSecret = "test-admin-secret-0123456789"

// requestTimeout bounds one request of a test.
const requestTimeout = 10 * time.Second

// fakeClock is a clock that tests move by hand.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// testManager is the fake manager, counting reloads.
type testManager struct {
	*coretest.Manager
	reloads atomic.Int32
}

func (m *testManager) Reload(ctx context.Context) error {
	m.reloads.Add(1)
	return m.Manager.Reload(ctx)
}

// syncBuffer is a bytes.Buffer safe for concurrent use, for captured logs.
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

// env is a running web server on a loopback port, with a fake manager and a
// store in a temporary directory.
type env struct {
	t        *testing.T
	srv      *httptest.Server
	s        *server
	mgr      *testManager
	store    *store.Store
	audit    *audit.Log
	clock    *fakeClock
	logs     *syncBuffer
	shutdown atomic.Int32
	// client keeps cookies and does not follow redirects.
	client *http.Client
	// key is the session key held by the test browser: what the page keeps
	// in localStorage. request sends it like the page does.
	key string
}

// newEnv starts a server. configure may adjust the dependencies.
func newEnv(t *testing.T, configure ...func(*Deps)) *env {
	t.Helper()
	// The store reads these: do not depend on the machine.
	for _, name := range []string{config.EnvAPIID, config.EnvAPIHash, config.EnvListen, config.EnvPublicURL} {
		t.Setenv(name, "")
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "state.json"))
	require.NoError(t, err)
	auditLog, err := audit.New("")
	require.NoError(t, err)

	e := &env{
		t:     t,
		mgr:   &testManager{Manager: coretest.NewManager()},
		store: st,
		audit: auditLog,
		clock: &fakeClock{now: time.Now()},
		logs:  &syncBuffer{},
	}
	srv := httptest.NewUnstartedServer(nil)
	deps := Deps{
		Manager:     e.mgr,
		Store:       st,
		Audit:       auditLog,
		Logger:      slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		AdminSecret: testAdminSecret,
		Version:     "1.2.3-test",
		StartedAt:   time.Now().UTC().Truncate(time.Second),
		ListenURL:   "http://" + srv.Listener.Addr().String(),
		Shutdown:    func() { e.shutdown.Add(1) },
	}
	for _, fn := range configure {
		fn(&deps)
	}
	e.s, err = newServer(deps)
	require.NoError(t, err)
	e.s.now = e.clock.Now
	srv.Config.Handler = e.s
	srv.Start()
	t.Cleanup(srv.Close)
	e.srv = srv

	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	e.client = &http.Client{
		Jar:           serverJar{jar: jar, host: srv.Listener.Addr().String()},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return e
}

// serverJar keeps the cookies of the test browser by the address it connects
// to, whatever Host a request carries. A test that sets Host plays a reverse
// proxy in front of the server: the browser behind it still holds the cookie
// it was given. Newer releases of Go (1.27, not 1.25) make http.Client look
// cookies up by the Host of a request instead of the host of its URL, which
// would send such a request without the session cookie.
type serverJar struct {
	jar  http.CookieJar
	host string
}

func (j serverJar) at(u *url.URL) *url.URL {
	c := *u
	c.Host = j.host
	return &c
}

func (j serverJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	j.jar.SetCookies(j.at(u), cookies)
}

func (j serverJar) Cookies(u *url.URL) []*http.Cookie { return j.jar.Cookies(j.at(u)) }

// response is a received response with its body read.
type response struct {
	*http.Response
	body []byte
}

// decode parses the JSON body strictly: unknown fields fail the test, which
// pins the response shapes.
func (r response) decode(t *testing.T, dst any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(r.body))
	dec.DisallowUnknownFields()
	require.NoError(t, dec.Decode(dst), "body: %s", r.body)
}

// errorCode returns the code of a core.ErrorResponse body.
func (r response) errorCode(t *testing.T) string {
	t.Helper()
	require.Contains(t, r.Header.Get("Content-Type"), "application/json", "body: %s", r.body)
	var e core.ErrorResponse
	r.decode(t, &e)
	require.NotEmpty(t, e.Error)
	return e.Code
}

// request sends a request like the test browser: with its cookies and, as
// the page does, with the session key it holds. A non-nil body is sent as
// JSON. edit may change the request before it is sent.
//
// Like the page, it also takes the key of a new session: from the fragment
// of the redirect of a login link, and from the answer of a password login.
func (e *env) request(method, path string, body any, edit ...func(*http.Request)) response {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		require.NoError(e.t, err)
		reader = bytes.NewReader(data)
	}
	// Bounded: an endpoint that streams where it should have refused must
	// fail the test, not hang it.
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, e.srv.URL+path, reader)
	require.NoError(e.t, err)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if e.key != "" {
		req.Header.Set(sessionKeyHeader, e.key)
	}
	for _, fn := range edit {
		fn(req)
	}
	resp, err := e.client.Do(req)
	require.NoError(e.t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	require.NoError(e.t, err, "%s %s: status %d, the body does not end", method, path, resp.StatusCode)

	if key, ok := strings.CutPrefix(resp.Header.Get("Location"), "/#"+sessionKeyFragment+"="); ok {
		e.key = key
	}
	if req.URL.Path == "/auth/login" && resp.StatusCode == http.StatusOK {
		var login sessionKeyResponse
		require.NoError(e.t, json.Unmarshal(data, &login))
		require.NotEmpty(e.t, login.SessionKey)
		e.key = login.SessionKey
	}
	return response{Response: resp, body: data}
}

// withoutKey makes a request with the session cookie alone: what a server
// that captured the cookie can send, and what an <img> or an EventSource of
// the page itself would.
func withoutKey(r *http.Request) {
	r.Header.Del(sessionKeyHeader)
}

// withAdminSecret authenticates a request as the CLI.
func withAdminSecret(r *http.Request) {
	r.Header.Set("Authorization", "Bearer "+testAdminSecret)
}

// loginLink mints a one-time login link through the control API and returns
// its path and query.
func (e *env) loginLink() string {
	e.t.Helper()
	resp := e.request(http.MethodPost, "/internal/v1/login-link", nil, withAdminSecret)
	require.Equal(e.t, http.StatusOK, resp.StatusCode, "body: %s", resp.body)
	var link core.LoginLinkResponse
	resp.decode(e.t, &link)
	require.True(e.t, strings.HasPrefix(link.URL, e.srv.URL+"/auth/exchange?token="), link.URL)
	u, err := url.Parse(link.URL)
	require.NoError(e.t, err)
	return u.RequestURI()
}

// signIn signs the test browser in through a one-time link: the cookie goes
// to the jar, the session key from the fragment of the redirect to e.key.
func (e *env) signIn() {
	e.t.Helper()
	e.key = ""
	resp := e.request(http.MethodGet, e.loginLink(), nil)
	require.Equal(e.t, http.StatusSeeOther, resp.StatusCode, "body: %s", resp.body)
	require.Len(e.t, e.key, secretLength, "Location: %s", resp.Header.Get("Location"))
}

// sessionCookie returns the session cookie held by the test browser.
func (e *env) sessionCookie() *http.Cookie {
	e.t.Helper()
	u, err := url.Parse(e.srv.URL)
	require.NoError(e.t, err)
	for _, c := range e.client.Jar.Cookies(u) {
		if c.Name == e.s.cookieName {
			return c
		}
	}
	return nil
}

func TestNewValidatesDeps(t *testing.T) {
	e := newEnv(t)
	_, err := New(Deps{Store: e.store, ListenURL: "http://127.0.0.1:1"})
	require.Error(t, err)
	_, err = New(Deps{Manager: e.mgr, ListenURL: "http://127.0.0.1:1"})
	require.Error(t, err)
	_, err = New(Deps{Manager: e.mgr, Store: e.store, ListenURL: "127.0.0.1:1"})
	require.Error(t, err)
	// A nil logger and a nil audit log are fine.
	h, err := New(Deps{Manager: e.mgr, Store: e.store, ListenURL: "http://127.0.0.1:1"})
	require.NoError(t, err)
	require.NotNil(t, h)
}

func TestHealth(t *testing.T) {
	e := newEnv(t)
	resp := e.request(http.MethodGet, "/healthz", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var health core.HealthResponse
	resp.decode(t, &health)
	require.Equal(t, core.HealthResponse{OK: true, Version: "1.2.3-test"}, health)
}

// TestHealthProof covers the challenge that authenticates the daemon to the
// CLI and the stdio bridge, see core.HealthResponse.Proof.
func TestHealthProof(t *testing.T) {
	e := newEnv(t)
	health := func(e *env, query string) core.HealthResponse {
		resp := e.request(http.MethodGet, "/healthz"+query, nil)
		require.Equal(t, http.StatusOK, resp.StatusCode, query)
		var health core.HealthResponse
		resp.decode(t, &health)
		require.True(t, health.OK)
		return health
	}

	// No authentication is needed, and each nonce gets its own proof.
	const nonce = "0123456789abcdefABCDEF_-"
	got := health(e, "?nonce="+nonce)
	require.Equal(t, core.HealthProof(testAdminSecret, nonce), got.Proof)
	require.NotEqual(t, got.Proof, health(e, "?nonce="+nonce+"x").Proof)
	longest := strings.Repeat("a", 128)
	require.Equal(t, core.HealthProof(testAdminSecret, longest), health(e, "?nonce="+longest).Proof)

	// A nonce outside the specified form is ignored: the endpoint signs
	// nothing else, so the proof cannot be made to mean anything elsewhere.
	for _, bad := range []string{
		"", "?nonce=", "?nonce=short", "?nonce=" + strings.Repeat("a", 15), "?nonce=" + strings.Repeat("a", 129),
		"?nonce=0123456789abcde%20", "?nonce=0123456789abcdef%3A", "?nonce=0123456789abcdef.", "?nonce=0123456789abcdef%2F",
		"?nonce=tgmcp-healthz-v1%3A0123456789", "?nonce=0123456789abcdef%0A", "?nonce=0123456789abcdé",
	} {
		require.Empty(t, health(e, bad).Proof, "nonce %q", bad)
	}
	// The proof is not the secret and does not contain it.
	require.NotContains(t, got.Proof, testAdminSecret)
	require.NotContains(t, e.logs.String(), got.Proof)

	// Without an admin secret there is nothing to prove with.
	open := newEnv(t, func(d *Deps) { d.AdminSecret = "" })
	require.Empty(t, health(open, "?nonce="+nonce).Proof)
}

func TestWellKnownIsReserved(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/.well-known/oauth-authorization-server", "/.well-known/oauth-protected-resource/mcp"} {
		require.Equal(t, http.StatusNotFound, e.request(http.MethodGet, path, nil).StatusCode, path)
	}
}

func TestLocalBaseURL(t *testing.T) {
	for in, want := range map[string]string{
		"http://127.0.0.1:8484": "http://127.0.0.1:8484",
		"http://0.0.0.0:8484":   "http://127.0.0.1:8484",
		"http://[::]:8484":      "http://[::1]:8484",
		"https://tg.local":      "https://tg.local",
	} {
		u, err := url.Parse(in)
		require.NoError(t, err)
		require.Equal(t, want, localBaseURL(u), in)
	}
}

// TestMCPPassthrough checks that /mcp reaches Deps.MCP untouched and that a
// streaming response is not buffered.
func TestMCPPassthrough(t *testing.T) {
	release := make(chan struct{})
	mcp := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("first:" + r.Header.Get("Authorization") + ":" + string(body) + "\n"))
		_ = http.NewResponseController(w).Flush()
		<-release
		_, _ = w.Write([]byte("second\n"))
	})
	e := newEnv(t, func(d *Deps) { d.MCP = mcp })

	// Not JSON, cross-origin, no admin session: none of the admin rules apply.
	req, err := http.NewRequest(http.MethodPost, e.srv.URL+"/mcp", strings.NewReader("payload"))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer tgmcp_x")
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Origin", "https://client.example")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Empty(t, resp.Header.Get("Content-Security-Policy"), "the MCP response must be untouched")

	buf := make([]byte, 64)
	n, err := resp.Body.Read(buf)
	require.NoError(t, err)
	require.Equal(t, "first:Bearer tgmcp_x:payload\n", string(buf[:n]), "the first chunk must arrive before the handler returns")
	close(release)
	rest, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, "second\n", string(rest))

	// The Host allow-list still applies.
	blocked := e.request(http.MethodPost, "/mcp", nil, func(r *http.Request) { r.Host = "evil.example" })
	require.Equal(t, http.StatusForbidden, blocked.StatusCode)
}

func TestMCPMissing(t *testing.T) {
	e := newEnv(t)
	require.Equal(t, http.StatusNotFound, e.request(http.MethodPost, "/mcp", nil).StatusCode)
}

// TestNoSecretsInLogs runs the flows that handle secrets and checks that none
// of them reaches the log.
func TestNoSecretsInLogs(t *testing.T) {
	e := newEnv(t)
	e.mgr.Password = "two-step-password"
	// Not digits only: those could show up in a timestamp by chance.
	e.mgr.Code = "code-4f9a"
	link := e.loginLink()
	require.Equal(t, http.StatusSeeOther, e.request(http.MethodGet, link, nil).StatusCode)
	linkKey := e.key
	// A second use is logged as a rejection.
	e.request(http.MethodGet, link, nil, func(r *http.Request) { r.Header.Del("Cookie") })
	// So are requests with the cookie alone and with a wrong key.
	e.request(http.MethodGet, "/api/v1/state", nil, withoutKey)
	e.request(http.MethodGet, "/api/v1/state", nil, func(r *http.Request) { r.Header.Set(sessionKeyHeader, "wrong-session-key-1") })

	const apiHash = "0123456789abcdef0123456789abcdef"
	const adminPassword = "admin-password-1"
	require.Equal(t, http.StatusOK, e.request(http.MethodPatch, "/api/v1/settings",
		map[string]any{"api_id": 777, "api_hash": apiHash, "proxy": "socks5://user:proxy-secret@127.0.0.1:1080"}).StatusCode)
	require.Equal(t, http.StatusNoContent, e.request(http.MethodPut, "/api/v1/settings/password",
		map[string]any{"password": adminPassword}).StatusCode)
	e.request(http.MethodPost, "/auth/login", map[string]any{"password": "wrong-password-1"})
	e.request(http.MethodPost, "/auth/login", map[string]any{"password": adminPassword})
	passwordKey := e.key
	require.NotEqual(t, linkKey, passwordKey)
	// Changing the password: a wrong current one, then the right one.
	const nextPassword = "admin-password-2"
	require.Equal(t, http.StatusForbidden, e.request(http.MethodPut, "/api/v1/settings/password",
		map[string]any{"password": nextPassword, "current_password": "wrong-current-1"}).StatusCode)
	require.Equal(t, http.StatusNoContent, e.request(http.MethodPut, "/api/v1/settings/password",
		map[string]any{"password": nextPassword, "current_password": adminPassword}).StatusCode)

	var created core.TokenCreateResponse
	e.request(http.MethodPost, "/api/v1/tokens", map[string]any{"name": "t", "access": "read"}).decode(t, &created)

	var st core.LoginStatus
	e.request(http.MethodPost, "/api/v1/logins", nil).decode(t, &st)
	base := "/api/v1/logins/" + st.AccountID
	e.request(http.MethodPost, base+"/phone", map[string]any{"phone": "+15550001111"})
	e.request(http.MethodPost, base+"/code", map[string]any{"code": "code-0000"})
	e.request(http.MethodPost, base+"/code", map[string]any{"code": "code-4f9a"})
	e.request(http.MethodPost, base+"/password", map[string]any{"password": "two-step-password"})
	e.request(http.MethodPost, "/internal/v1/tokens", map[string]any{"name": "cli", "access": "read"}, withAdminSecret)

	logs := e.logs.String()
	require.Contains(t, logs, "admin signed in")
	token := strings.TrimPrefix(link, "/auth/exchange?token=")
	for name, secret := range map[string]string{
		"login link token": token,
		"api_hash":         apiHash,
		"admin password":   adminPassword,
		"wrong password":   "wrong-password-1",
		"proxy password":   "proxy-secret",
		"token secret":     created.Secret,
		"login code":       "code-4f9a",
		"wrong login code": "code-0000",
		"2FA password":     "two-step-password",
		"admin secret":     testAdminSecret,
		"session id":       e.sessionCookie().Value,
		"session key":      linkKey,
		"second key":       passwordKey,
		"wrong key":        "wrong-session-key-1",
		"next password":    nextPassword,
		"wrong current":    "wrong-current-1",
	} {
		require.NotEmpty(t, secret, name)
		require.NotContains(t, logs, secret, name)
	}
}
