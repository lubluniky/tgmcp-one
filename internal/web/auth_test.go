package web

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

func TestSessionRequired(t *testing.T) {
	e := newEnv(t)

	// The API answers 401 JSON on every path, known or not.
	for _, path := range []string{"/api/v1/state", "/api/v1/accounts", "/api/v1/events", "/api/v1/nope"} {
		resp := e.request(http.MethodGet, path, nil)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode, path)
		require.Equal(t, "unauthorized", resp.errorCode(t), path)
	}
	resp := e.request(http.MethodPost, "/api/v1/tokens", map[string]any{"name": "x", "access": "full"})
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	require.Empty(t, e.store.Tokens())

	// "/" shows the sign-in page, not the application.
	page := e.request(http.MethodGet, "/", nil)
	require.Equal(t, http.StatusUnauthorized, page.StatusCode)
	require.Contains(t, page.Header.Get("Content-Type"), "text/html")
	require.Contains(t, string(page.body), "tgmcp open")
	require.NotContains(t, string(page.body), "/assets/js/main.js")

	// A made-up cookie is not a session.
	forged := e.request(http.MethodGet, "/api/v1/state", nil, func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: e.s.cookieName, Value: "forged"})
	})
	require.Equal(t, http.StatusUnauthorized, forged.StatusCode)

	e.signIn()
	require.Equal(t, http.StatusOK, e.request(http.MethodGet, "/api/v1/state", nil).StatusCode)
	app := e.request(http.MethodGet, "/", nil)
	require.Equal(t, http.StatusOK, app.StatusCode)
	require.Contains(t, string(app.body), "/assets/js/main.js")

	// Unknown paths and wrong methods of the API are JSON errors too.
	for _, probe := range [][2]string{{http.MethodGet, "/api/v1/nope"}, {http.MethodDelete, "/api/v1/state"}, {http.MethodGet, "/auth/login"}} {
		resp := e.request(probe[0], probe[1], nil)
		require.Equal(t, http.StatusNotFound, resp.StatusCode, probe)
		require.Equal(t, "not_found", resp.errorCode(t), probe)
	}
}

func TestLoginLinkIsSingleUse(t *testing.T) {
	e := newEnv(t)
	link := e.loginLink()

	// Only a hash of the token is kept.
	token := strings.TrimPrefix(link, "/auth/exchange?token=")
	require.Len(t, token, secretLength)
	e.s.links.mu.Lock()
	for key := range e.s.links.links {
		require.NotContains(t, string(key[:]), token)
	}
	e.s.links.mu.Unlock()

	first := e.request(http.MethodGet, link, nil)
	require.Equal(t, http.StatusSeeOther, first.StatusCode)
	// The session key travels in the fragment of the redirect, and nowhere
	// else: see TestSessionKeyDelivery.
	require.Regexp(t, `^/#session=[0-9A-Za-z]{32}$`, first.Header.Get("Location"))

	var cookie *http.Cookie
	for _, c := range first.Cookies() {
		if c.Name == e.s.cookieName {
			cookie = c
		}
	}
	require.NotNil(t, cookie, "the exchange must set the session cookie")
	require.True(t, cookie.HttpOnly)
	require.Equal(t, http.SameSiteStrictMode, cookie.SameSite)
	require.False(t, cookie.Secure, "plain HTTP on loopback")
	require.Equal(t, "/", cookie.Path)
	require.Positive(t, cookie.MaxAge)
	require.Len(t, cookie.Value, secretLength)

	// Another browser cannot reuse the link.
	other := newEnvClient(t)
	second := doRequest(t, other, http.MethodGet, e.srv.URL+link)
	require.Equal(t, http.StatusUnauthorized, second.StatusCode)
	require.Empty(t, second.Cookies())
	require.Contains(t, string(second.body), "tgmcp open")
	require.Contains(t, string(second.body), `data-notice="bad-link"`)

	// The browser that is signed in is simply sent to the application: it
	// keeps its session and gets no new key.
	key := e.key
	again := e.request(http.MethodGet, link, nil)
	require.Equal(t, http.StatusSeeOther, again.StatusCode)
	require.Equal(t, "/", again.Header.Get("Location"))
	require.Empty(t, again.Cookies())
	require.Equal(t, key, e.key)
	require.Equal(t, http.StatusOK, e.request(http.MethodGet, "/api/v1/state", nil).StatusCode)

	// Garbage and missing tokens.
	for _, path := range []string{"/auth/exchange", "/auth/exchange?token=", "/auth/exchange?token=nope"} {
		resp := doRequest(t, other, http.MethodGet, e.srv.URL+path)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode, path)
	}
}

func TestLoginLinkExpires(t *testing.T) {
	e := newEnv(t)

	link := e.loginLink()
	e.clock.Advance(linkTTL - time.Second)
	require.Equal(t, http.StatusSeeOther, e.request(http.MethodGet, link, nil).StatusCode)

	other := newEnv(t)
	link = other.loginLink()
	other.clock.Advance(linkTTL)
	resp := other.request(http.MethodGet, link, nil)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	require.Nil(t, other.sessionCookie())
}

func TestLoginLinksAreBounded(t *testing.T) {
	e := newEnv(t)
	first := e.loginLink()
	for range maxLinks {
		e.clock.Advance(time.Second)
		e.loginLink()
	}
	e.s.links.mu.Lock()
	count := len(e.s.links.links)
	e.s.links.mu.Unlock()
	require.Equal(t, maxLinks, count)
	// The oldest link was dropped to make room.
	require.Equal(t, http.StatusUnauthorized, e.request(http.MethodGet, first, nil).StatusCode)
}

func TestSessionSlidingExpiry(t *testing.T) {
	e := newEnv(t)
	e.signIn()

	// Activity keeps the session alive beyond its initial lifetime and
	// refreshes the cookie.
	for range 3 {
		e.clock.Advance(sessionTTL - time.Hour)
		resp := e.request(http.MethodGet, "/api/v1/state", nil)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.NotEmpty(t, resp.Cookies(), "an active session gets a fresh cookie")
	}
	// Right after a refresh the cookie is not sent again.
	require.Empty(t, e.request(http.MethodGet, "/api/v1/state", nil).Cookies())

	e.clock.Advance(sessionTTL)
	require.Equal(t, http.StatusUnauthorized, e.request(http.MethodGet, "/api/v1/state", nil).StatusCode)
}

func TestSessionCookieIsSecureOverHTTPS(t *testing.T) {
	e := newEnv(t)

	behindProxy := e.request(http.MethodGet, e.loginLink(), nil, func(r *http.Request) {
		r.Header.Set("X-Forwarded-Proto", "https")
	})
	require.Equal(t, http.StatusSeeOther, behindProxy.StatusCode)
	require.True(t, behindProxy.Cookies()[0].Secure)

	// A proxy that sends no X-Forwarded-Proto: the public URL tells.
	_, err := e.store.UpdateSettings(func(s *storeSettings) error { s.PublicURL = "https://tg.example.com"; return nil })
	require.NoError(t, err)
	viaPublic := e.request(http.MethodGet, e.loginLink(), nil, func(r *http.Request) { r.Host = "tg.example.com" })
	require.Equal(t, http.StatusSeeOther, viaPublic.StatusCode)
	require.True(t, viaPublic.Cookies()[0].Secure)
}

func TestLogout(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	old := e.sessionCookie().Value

	resp := e.request(http.MethodPost, "/auth/logout", nil)
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	require.Nil(t, e.sessionCookie(), "the cookie must be cleared")

	// The session is gone on the server, not only in the browser.
	replay := e.request(http.MethodGet, "/api/v1/state", nil, func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: e.s.cookieName, Value: old})
	})
	require.Equal(t, http.StatusUnauthorized, replay.StatusCode)
	require.Equal(t, "unauthorized", replay.errorCode(t))
}

// A cookie alone, which another server on this host may have captured, must
// not be able to end the session of the owner either: logging out with it
// clears the cookie of that client and nothing else.
func TestLogoutWithTheCookieAloneKeepsTheSession(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	cookie := e.sessionCookie()

	thief := newEnvClient(t)
	req, err := http.NewRequest(http.MethodPost, e.srv.URL+"/auth/logout", nil)
	require.NoError(t, err)
	req.AddCookie(cookie)
	resp, err := thief.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)

	require.Equal(t, http.StatusOK, e.request(http.MethodGet, "/api/v1/state", nil).StatusCode, "the owner is still signed in")
}

func TestSessionsAreBounded(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	for range maxSessions {
		e.clock.Advance(time.Second)
		_, _, err := e.s.sessions.create(e.clock.Now())
		require.NoError(t, err)
	}
	e.s.sessions.mu.Lock()
	count := len(e.s.sessions.sessions)
	e.s.sessions.mu.Unlock()
	require.Equal(t, maxSessions, count)
	require.Equal(t, http.StatusUnauthorized, e.request(http.MethodGet, "/api/v1/state", nil).StatusCode,
		"the oldest session makes room")
}

func TestPasswordLogin(t *testing.T) {
	e := newEnv(t)
	const password = "correct horse battery"

	// Without a password the endpoint is closed and the page has no form.
	resp := e.request(http.MethodPost, "/auth/login", map[string]any{"password": password})
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	require.Equal(t, "password_disabled", resp.errorCode(t))
	require.Contains(t, string(e.request(http.MethodGet, "/", nil).body), `data-password="false"`)

	require.NoError(t, e.store.SetAdminPassword(password))
	require.Contains(t, string(e.request(http.MethodGet, "/", nil).body), `data-password="true"`)

	wrong := e.request(http.MethodPost, "/auth/login", map[string]any{"password": "wrong wrong wrong"})
	require.Equal(t, http.StatusUnauthorized, wrong.StatusCode)
	require.Equal(t, "invalid_password", wrong.errorCode(t))
	require.Nil(t, e.sessionCookie())

	// A form post of another kind is not accepted.
	form := e.request(http.MethodPost, "/auth/login", nil, func(r *http.Request) {
		payload := "password=" + url.QueryEscape(password)
		r.Body = io.NopCloser(strings.NewReader(payload))
		r.ContentLength = int64(len(payload))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	})
	require.Equal(t, http.StatusUnsupportedMediaType, form.StatusCode)

	ok := e.request(http.MethodPost, "/auth/login", map[string]any{"password": password})
	require.Equal(t, http.StatusOK, ok.StatusCode)
	require.NotNil(t, e.sessionCookie())
	// The answer carries the session key, and nothing but it.
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(ok.body, &raw))
	require.Equal(t, []string{"session_key"}, keys(raw))
	require.Len(t, e.key, secretLength)
	require.Equal(t, "no-store", ok.Header.Get("Cache-Control"))
	require.Equal(t, http.StatusOK, e.request(http.MethodGet, "/api/v1/state", nil).StatusCode)
	// The cookie of a password login is not enough either.
	bare := e.request(http.MethodGet, "/api/v1/state", nil, withoutKey)
	require.Equal(t, http.StatusUnauthorized, bare.StatusCode)
	require.Equal(t, "session_key_required", bare.errorCode(t))
}

func TestPasswordLoginRateLimit(t *testing.T) {
	e := newEnv(t)
	const password = "correct horse battery"
	require.NoError(t, e.store.SetAdminPassword(password))

	for i := range passwordAttemptBurst {
		resp := e.request(http.MethodPost, "/auth/login", map[string]any{"password": "wrong wrong wrong"})
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "attempt %d", i)
	}
	// The burst is spent: even the right password has to wait.
	limited := e.request(http.MethodPost, "/auth/login", map[string]any{"password": password})
	require.Equal(t, http.StatusTooManyRequests, limited.StatusCode)
	require.Equal(t, "rate_limited", limited.errorCode(t))
	retry, err := strconv.Atoi(limited.Header.Get("Retry-After"))
	require.NoError(t, err)
	require.Positive(t, retry)
	require.Nil(t, e.sessionCookie())

	// One attempt comes back per interval.
	e.clock.Advance(time.Duration(retry) * time.Second)
	require.Equal(t, http.StatusOK, e.request(http.MethodPost, "/auth/login", map[string]any{"password": password}).StatusCode)
	require.Equal(t, http.StatusTooManyRequests,
		e.request(http.MethodPost, "/auth/login", map[string]any{"password": password}).StatusCode)
}

func TestControlAPIAuthentication(t *testing.T) {
	e := newEnv(t)

	for name, edit := range map[string]func(*http.Request){
		"no header":    func(*http.Request) {},
		"wrong secret": func(r *http.Request) { r.Header.Set("Authorization", "Bearer wrong") },
		"empty secret": func(r *http.Request) { r.Header.Set("Authorization", "Bearer ") },
		"basic scheme": func(r *http.Request) { r.Header.Set("Authorization", "Basic "+testAdminSecret) },
		"prefix":       func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+testAdminSecret[:10]) },
	} {
		resp := e.request(http.MethodGet, "/internal/v1/status", nil, edit)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode, name)
		require.Equal(t, "unauthorized", resp.errorCode(t), name)
	}

	// An admin session is not the admin secret.
	e.signIn()
	require.Equal(t, http.StatusUnauthorized, e.request(http.MethodGet, "/internal/v1/status", nil).StatusCode)

	// Behind a reverse proxy the control API is closed, even with the secret.
	for _, header := range []string{"X-Forwarded-For", "Forwarded", "X-Real-IP"} {
		resp := e.request(http.MethodGet, "/internal/v1/status", nil, withAdminSecret, func(r *http.Request) {
			r.Header.Set(header, "for=203.0.113.7")
		})
		require.Equal(t, http.StatusForbidden, resp.StatusCode, header)
		require.Equal(t, "forbidden", resp.errorCode(t), header)
	}
	blocked := e.request(http.MethodPost, "/internal/v1/shutdown", nil, withAdminSecret, func(r *http.Request) {
		r.Header.Set("X-Forwarded-For", "203.0.113.7")
	})
	require.Equal(t, http.StatusForbidden, blocked.StatusCode)
	require.Zero(t, e.shutdown.Load())

	require.Equal(t, http.StatusOK, e.request(http.MethodGet, "/internal/v1/status", nil, withAdminSecret).StatusCode)
}

func TestControlAPIRejectsRemotePeers(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:5000":        true,
		"127.8.9.10:5000":       true,
		"[::1]:5000":            true,
		"[::ffff:127.0.0.1]:80": true,
		"192.168.1.7:5000":      false,
		"203.0.113.7:5000":      false,
		"[2001:db8::1]:5000":    false,
		"":                      false,
		"@":                     false,
	} {
		r := httptest.NewRequest(http.MethodGet, "/internal/v1/status", nil)
		r.RemoteAddr = addr
		require.Equal(t, want, isLocalRequest(r), addr)
	}
}

func TestControlAPIWithoutSecretIsClosed(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.AdminSecret = "" })
	for _, auth := range []string{"", "Bearer ", "Bearer"} {
		resp := e.request(http.MethodGet, "/internal/v1/status", nil, func(r *http.Request) {
			if auth != "" {
				r.Header.Set("Authorization", auth)
			}
		})
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "Authorization: %q", auth)
	}
}

// TestControlAPIShapes pins the JSON of the control API to core/control.go.
func TestControlAPIShapes(t *testing.T) {
	e := newEnv(t)
	acc := e.mgr.AddAccount(core.AccountInfo{FirstName: "Ada", Username: "ada", Phone: "15550001111"}, nil)
	require.NoError(t, e.store.PutAccount(storeAccount(acc.ID())))

	// status
	resp := e.request(http.MethodGet, "/internal/v1/status", nil, withAdminSecret)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(resp.body, &raw))
	require.ElementsMatch(t, []string{"version", "pid", "started_at", "url", "mcp_url", "credentials_set", "accounts"}, keys(raw))
	var status core.StatusResponse
	resp.decode(t, &status)
	require.Equal(t, "1.2.3-test", status.Version)
	require.Positive(t, status.PID)
	require.True(t, status.StartedAt.Equal(e.s.deps.StartedAt))
	require.Equal(t, e.srv.URL, status.URL)
	require.Equal(t, e.srv.URL+"/mcp", status.MCPURL)
	require.False(t, status.CredentialsSet)
	require.Len(t, status.Accounts, 1)
	require.Equal(t, "ada", status.Accounts[0].Username)

	// login-link
	resp = e.request(http.MethodPost, "/internal/v1/login-link", nil, withAdminSecret)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	raw = nil
	require.NoError(t, json.Unmarshal(resp.body, &raw))
	require.ElementsMatch(t, []string{"url", "expires_at"}, keys(raw))
	var link core.LoginLinkResponse
	resp.decode(t, &link)
	require.WithinDuration(t, e.clock.Now().Add(linkTTL), link.ExpiresAt, time.Second)

	// tokens
	resp = e.request(http.MethodGet, "/internal/v1/tokens", nil, withAdminSecret)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.JSONEq(t, `{"tokens":[]}`, string(resp.body))

	resp = e.request(http.MethodPost, "/internal/v1/tokens",
		core.TokenCreateRequest{Name: "cli", Access: core.AccessWrite, Accounts: []string{acc.ID()}}, withAdminSecret)
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", resp.body)
	var created core.TokenCreateResponse
	resp.decode(t, &created)
	require.Equal(t, "cli", created.Token.Name)
	require.Equal(t, core.AccessWrite, created.Token.Access)
	require.Equal(t, []string{acc.ID()}, created.Token.Accounts)
	require.True(t, strings.HasPrefix(created.Secret, created.Token.Prefix))
	verified, ok := e.store.VerifyToken(created.Secret)
	require.True(t, ok)
	require.Equal(t, created.Token.ID, verified.ID)

	resp = e.request(http.MethodGet, "/internal/v1/tokens", nil, withAdminSecret)
	var list core.TokenListResponse
	resp.decode(t, &list)
	require.Len(t, list.Tokens, 1)
	require.NotContains(t, string(resp.body), created.Secret)

	// errors are core.ErrorResponse
	resp = e.request(http.MethodPost, "/internal/v1/tokens", core.TokenCreateRequest{Name: "bad", Access: "root"}, withAdminSecret)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	require.Equal(t, "bad_request", resp.errorCode(t))
	resp = e.request(http.MethodGet, "/internal/v1/nope", nil, withAdminSecret)
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
	require.Equal(t, "not_found", resp.errorCode(t))
	resp = e.request(http.MethodPut, "/internal/v1/status", nil, withAdminSecret)
	require.Equal(t, "not_found", resp.errorCode(t))

	resp = e.request(http.MethodDelete, "/internal/v1/tokens/"+created.Token.ID, nil, withAdminSecret)
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	require.Empty(t, resp.body)
	resp = e.request(http.MethodDelete, "/internal/v1/tokens/"+created.Token.ID, nil, withAdminSecret)
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
	require.Equal(t, "not_found", resp.errorCode(t))

	// shutdown
	require.Zero(t, e.shutdown.Load())
	resp = e.request(http.MethodPost, "/internal/v1/shutdown", nil, withAdminSecret)
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	require.Eventually(t, func() bool { return e.shutdown.Load() == 1 }, time.Second, 5*time.Millisecond)
}

func TestHostAllowList(t *testing.T) {
	e := newEnv(t)
	_, port, err := net.SplitHostPort(e.srv.Listener.Addr().String())
	require.NoError(t, err)

	status := func(host, path string) int {
		return e.request(http.MethodGet, path, nil, func(r *http.Request) { r.Host = host }).StatusCode
	}
	for _, host := range []string{"127.0.0.1:" + port, "localhost:" + port, "LOCALHOST:" + port, "[::1]:" + port, "localhost.:" + port} {
		require.Equal(t, http.StatusOK, status(host, "/healthz"), host)
	}
	for _, host := range []string{
		"evil.example", "evil.example:" + port, "localhost", "localhost:1", "127.0.0.1:1",
		"localhost.evil.example:" + port, "192.168.1.5:" + port, "tg.example.com",
	} {
		for _, path := range []string{"/healthz", "/", "/api/v1/state", "/internal/v1/status", "/assets/app.css", "/mcp", "/auth/exchange?token=x"} {
			require.Equal(t, http.StatusForbidden, status(host, path), "%s %s", host, path)
		}
	}

	// The public URL adds its host, with the default port of its scheme.
	_, err = e.store.UpdateSettings(func(s *storeSettings) error { s.PublicURL = "https://tg.example.com"; return nil })
	require.NoError(t, err)
	for host, want := range map[string]int{
		"tg.example.com":      http.StatusOK,
		"TG.example.com:443":  http.StatusOK,
		"tg.example.com:8443": http.StatusForbidden,
		"tg.example.com:80":   http.StatusForbidden,
		"x.tg.example.com":    http.StatusForbidden,
		"127.0.0.1:" + port:   http.StatusOK,
	} {
		require.Equal(t, want, status(host, "/healthz"), host)
	}
}

// TestHostAllowListLocalAddress covers a listener bound to all interfaces: the
// IP address the connection arrived on is an acceptable Host.
func TestHostAllowListLocalAddress(t *testing.T) {
	e := newEnv(t)
	port := e.s.listenPort
	portNumber, err := strconv.Atoi(port)
	require.NoError(t, err)

	allowed := func(host string, local net.Addr) bool {
		r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		r.Host = host
		if local != nil {
			r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, local))
		}
		return e.s.hostAllowed(r)
	}
	lan := &net.TCPAddr{IP: net.ParseIP("192.168.1.5"), Port: portNumber}
	require.True(t, allowed("192.168.1.5:"+port, lan))
	require.False(t, allowed("192.168.1.6:"+port, lan))
	require.False(t, allowed("192.168.1.5:1", lan))
	require.False(t, allowed("192.168.1.5:"+port, nil))
	require.False(t, allowed("lan.example:"+port, lan), "a name is never accepted on the grounds of where it points")
	require.False(t, allowed("", lan))
	require.False(t, allowed("a:b:c", lan))
}
