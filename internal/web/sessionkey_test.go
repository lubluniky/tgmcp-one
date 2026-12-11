package web

import (
	"context"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

// routeRequest turns a pattern of the route table into a request: its method
// and its path, with {id} replaced.
func routeRequest(t *testing.T, pattern string, ids map[string]string) (method, target string) {
	t.Helper()
	method, target, ok := strings.Cut(pattern, " ")
	require.True(t, ok, "pattern %q has no method", pattern)
	if strings.Contains(target, "{id}") {
		var id string
		for prefix, value := range ids {
			if strings.HasPrefix(target, prefix) {
				id = value
			}
		}
		require.NotEmpty(t, id, "no ID for %q", pattern)
		target = strings.ReplaceAll(target, "{id}", id)
	}
	require.NotContains(t, target, "{", "pattern %q has a wildcard this test does not fill", pattern)
	return method, target
}

// The session cookie is sent by the browser to every server on the same host
// name, whatever the port: a program of another local user on 127.0.0.1 that
// the owner's browser is lured to captures it. The cookie alone must open
// nothing. This walks the real route table of the REST API, the event stream
// and the QR image included.
func TestEveryAPIRouteNeedsTheSessionKey(t *testing.T) {
	e := newEnv(t)
	e.signIn()

	// Something for every route to act on: an account, a login showing a QR
	// code, a token, an admin password.
	acc := e.mgr.AddAccount(core.AccountInfo{FirstName: "Ada", Username: "ada"}, nil)
	require.NoError(t, e.store.PutAccount(storeAccount(acc.ID())))
	login := decodeAs[core.LoginStatus](t, e.request(http.MethodPost, "/api/v1/logins", map[string]any{}))
	require.Equal(t, http.StatusOK, e.request(http.MethodPost, "/api/v1/logins/"+login.AccountID+"/qr", nil).StatusCode)
	var token core.TokenCreateResponse
	e.request(http.MethodPost, "/api/v1/tokens", map[string]any{"name": "t", "access": "read"}).decode(t, &token)
	ids := map[string]string{
		"/api/v1/accounts/": acc.ID(),
		"/api/v1/logins/":   login.AccountID,
		"/api/v1/tokens/":   token.Token.ID,
	}

	routes := e.s.apiRoutes()
	var patterns []string
	for _, route := range routes {
		patterns = append(patterns, route.pattern)
	}
	// The two endpoints a page would like to load without a header.
	require.Contains(t, patterns, "GET /api/v1/events")
	require.Contains(t, patterns, "GET /api/v1/logins/{id}/qr.svg")
	// The table is the whole API: every pattern is under /api/v1/ and
	// registered once.
	seen := map[string]bool{}
	for _, pattern := range patterns {
		require.Regexp(t, `^(GET|POST|PUT|PATCH|DELETE) /api/v1/[a-z]`, pattern)
		require.False(t, seen[pattern], "pattern %q twice", pattern)
		seen[pattern] = true
	}

	// The key of another live session: a key is not a pass for any cookie.
	_, foreignKey, err := e.s.sessions.create(e.clock.Now())
	require.NoError(t, err)

	attempts := map[string]func(*http.Request){
		"the cookie alone":           withoutKey,
		"an empty key":               func(r *http.Request) { r.Header.Set(sessionKeyHeader, "") },
		"a wrong key":                func(r *http.Request) { r.Header.Set(sessionKeyHeader, strings.Repeat("x", secretLength)) },
		"the key of another session": func(r *http.Request) { r.Header.Set(sessionKeyHeader, foreignKey) },
		"the key in the query":       func(r *http.Request) { withoutKey(r); r.URL.RawQuery = "session=" + e.key + "&key=" + e.key },
		"the key as a cookie":        func(r *http.Request) { withoutKey(r); r.AddCookie(&http.Cookie{Name: "session_key", Value: e.key}) },
		"the key as a bearer token":  func(r *http.Request) { withoutKey(r); r.Header.Set("Authorization", "Bearer "+e.key) },
	}
	body := map[string]any{"name": "x", "access": "full", "password": "a new admin password", "label": "x", "phone": "+15550001111", "code": "1"}
	for _, route := range routes {
		method, target := routeRequest(t, route.pattern, ids)
		for name, edit := range attempts {
			var payload any
			if method != http.MethodGet && method != http.MethodDelete {
				payload = body
			}
			resp := e.request(method, target, payload, edit)
			require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s with %s: %s", route.pattern, name, resp.body)
			require.Equal(t, "session_key_required", resp.errorCode(t), "%s with %s", route.pattern, name)
			require.NotContains(t, string(resp.body), "ada", "%s with %s", route.pattern, name)
		}
	}
	// Unknown paths of the API tell nothing either.
	resp := e.request(http.MethodGet, "/api/v1/nope", nil, withoutKey)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	// Nothing happened: no token, no password, the account, the login and
	// the sessions are still there.
	require.Len(t, e.store.Tokens(), 1)
	require.False(t, e.store.HasAdminPassword())
	require.Len(t, e.mgr.Accounts(), 1)
	require.Empty(t, e.mgr.Accounts()[0].Label)
	st, err := e.mgr.LoginStatus(login.AccountID)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepQR, st.Step)

	// With the cookie and the key every route is served: whatever a handler
	// answers, it is not the refusal of the session. The route that signs
	// everything out goes last.
	for _, route := range routes {
		if route.pattern == "DELETE /api/v1/sessions" {
			continue
		}
		method, target := routeRequest(t, route.pattern, ids)
		if route.pattern == "GET /api/v1/events" {
			stream := e.openEvents()
			stream.cancel()
			continue
		}
		var payload any
		if method != http.MethodGet && method != http.MethodDelete {
			payload = map[string]any{}
		}
		resp := e.request(method, target, payload)
		require.NotEqual(t, http.StatusUnauthorized, resp.StatusCode, "%s: %s", route.pattern, resp.body)
		require.Less(t, resp.StatusCode, http.StatusInternalServerError, "%s: %s", route.pattern, resp.body)
	}
	require.Equal(t, http.StatusNoContent, e.request(http.MethodDelete, "/api/v1/sessions", nil).StatusCode)
}

// The QR image and the event stream answer with both secrets: what the page
// does with fetch instead of <img> and EventSource.
func TestQRImageAndEventsWithTheSessionKey(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	login := decodeAs[core.LoginStatus](t, e.request(http.MethodPost, "/api/v1/logins", map[string]any{}))
	base := "/api/v1/logins/" + login.AccountID
	require.Equal(t, http.StatusOK, e.request(http.MethodPost, base+"/qr", nil).StatusCode)

	img := e.request(http.MethodGet, base+"/qr.svg", nil)
	require.Equal(t, http.StatusOK, img.StatusCode)
	require.True(t, strings.HasPrefix(string(img.body), "<svg "))
	bare := e.request(http.MethodGet, base+"/qr.svg", nil, withoutKey)
	require.Equal(t, http.StatusUnauthorized, bare.StatusCode)
	require.NotContains(t, string(bare.body), "<svg")

	stream := e.openEvents()
	id := e.mgr.AddAccount(core.AccountInfo{FirstName: "Ada"}, nil).ID()
	stream.expect(t, `data: {"kind":"account","account_id":"`+id+`"}`)
	stream.cancel()

	// Without the key the stream is not opened, and no subscription is held.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.srv.URL+"/api/v1/events", nil)
	require.NoError(t, err)
	resp, err := e.client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	require.Contains(t, resp.Header.Get("Content-Type"), "application/json")
	require.Eventually(t, func() bool { return e.s.streams.Load() == 0 }, 5*time.Second, 5*time.Millisecond)
}

// The session key reaches the page in the fragment of the redirect of a login
// link, which a browser never sends to a server, and in no other place.
func TestSessionKeyDelivery(t *testing.T) {
	e := newEnv(t)
	resp := e.request(http.MethodGet, e.loginLink(), nil)
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)

	location, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "/", location.Path)
	require.Empty(t, location.RawQuery, "the key must not be in a query string: servers and Referer headers see those")
	require.Empty(t, location.Host, "the redirect stays on this origin")
	key, ok := strings.CutPrefix(location.Fragment, sessionKeyFragment+"=")
	require.True(t, ok, "fragment %q", location.Fragment)
	require.Len(t, key, secretLength)
	require.Equal(t, key, e.key)

	// Nowhere else in the response: not in the body, not in another header,
	// and it is not the cookie.
	require.NotContains(t, string(resp.body), key)
	for name, values := range resp.Header {
		if name == "Location" {
			continue
		}
		require.NotContains(t, strings.Join(values, "\n"), key, "header %s", name)
	}
	require.NotEqual(t, key, e.sessionCookie().Value)
	require.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	require.Equal(t, "no-referrer", resp.Header.Get("Referrer-Policy"))

	// Each session has its own key.
	first := key
	e.signIn()
	require.NotEqual(t, first, e.key)

	// The server keeps a hash only.
	e.s.sessions.mu.Lock()
	for id, sess := range e.s.sessions.sessions {
		require.NotContains(t, string(id[:]), e.key)
		require.NotContains(t, string(sess.key[:]), e.key)
	}
	e.s.sessions.mu.Unlock()

	// Work with the session, then look at the log: the key is not in it.
	require.Equal(t, http.StatusOK, e.request(http.MethodGet, "/api/v1/state", nil).StatusCode)
	require.Equal(t, http.StatusOK, e.request(http.MethodGet, "/", nil).StatusCode)
	e.request(http.MethodGet, "/api/v1/nope", nil)
	e.request(http.MethodPost, "/api/v1/tokens", map[string]any{"name": "", "access": "root"})
	require.Equal(t, http.StatusNoContent, e.request(http.MethodPost, "/auth/logout", nil).StatusCode)
	logs := e.logs.String()
	require.Contains(t, logs, "admin signed in")
	require.NotContains(t, logs, first)
	require.NotContains(t, logs, e.key)
}

// A key opens its own session only.
func TestSessionKeyBelongsToItsSession(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	cookieA, keyA := e.sessionCookie(), e.key

	// A second browser on the same daemon.
	client := newEnvClient(t)
	resp := doRequest(t, client, http.MethodGet, e.srv.URL+e.loginLink())
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	keyB, ok := strings.CutPrefix(resp.Header.Get("Location"), "/#"+sessionKeyFragment+"=")
	require.True(t, ok)
	require.NotEqual(t, keyA, keyB)

	state := func(cookie *http.Cookie, key string) response {
		req, err := http.NewRequest(http.MethodGet, e.srv.URL+"/api/v1/state", nil)
		require.NoError(t, err)
		req.AddCookie(cookie)
		req.Header.Set(sessionKeyHeader, key)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		return response{Response: resp}
	}
	require.Equal(t, http.StatusOK, state(cookieA, keyA).StatusCode)
	require.Equal(t, http.StatusUnauthorized, state(cookieA, keyB).StatusCode)
	require.Equal(t, http.StatusUnauthorized, state(&http.Cookie{Name: cookieA.Name, Value: "forged"}, keyA).StatusCode)
}

// "/" and the assets hold no data and stay as they were: the cookie decides
// between the application shell and the sign-in page. The cookie alone keeps
// no session alive, though.
func TestStaticShellNeedsNoKey(t *testing.T) {
	e := newEnv(t)
	e.mgr.AddAccount(core.AccountInfo{FirstName: "Ada", Username: "ada_lovelace", Phone: "15550001111"}, nil)
	e.signIn()

	shell := e.request(http.MethodGet, "/", nil, withoutKey)
	require.Equal(t, http.StatusOK, shell.StatusCode)
	require.Contains(t, string(shell.body), "/assets/js/main.js")
	for _, data := range []string{"ada_lovelace", "15550001111", "Ada", e.key, testAdminSecret} {
		require.NotContains(t, string(shell.body), data)
	}
	require.Equal(t, http.StatusOK, e.request(http.MethodGet, "/assets/js/main.js", nil, withoutKey).StatusCode)

	// Loading the shell again and again does not extend the session.
	for range 3 {
		e.clock.Advance(sessionTTL / 3)
		e.request(http.MethodGet, "/", nil, withoutKey)
	}
	require.Equal(t, http.StatusUnauthorized, e.request(http.MethodGet, "/", nil, withoutKey).StatusCode)
	expired := e.request(http.MethodGet, "/api/v1/state", nil)
	require.Equal(t, http.StatusUnauthorized, expired.StatusCode)
	require.Equal(t, "unauthorized", expired.errorCode(t))
}

// "Sign out all sessions" ends every session: the one that asks and the
// others, such as one whose cookie and key leaked.
func TestSignOutAllSessions(t *testing.T) {
	e := newEnv(t)
	e.signIn()

	// A second browser, signed in too.
	client := newEnvClient(t)
	resp := doRequest(t, client, http.MethodGet, e.srv.URL+e.loginLink())
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	otherKey, ok := strings.CutPrefix(resp.Header.Get("Location"), "/#"+sessionKeyFragment+"=")
	require.True(t, ok)
	other := func(target string) *http.Response {
		req, err := http.NewRequest(http.MethodGet, e.srv.URL+target, nil)
		require.NoError(t, err)
		req.Header.Set(sessionKeyHeader, otherKey)
		resp, err := client.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		return resp
	}
	require.Equal(t, http.StatusOK, other("/api/v1/state").StatusCode)
	// An event stream that is open, as in a tab of the other browser.
	stream := e.openEvents()

	// It needs a whole session, and a same-origin request.
	require.Equal(t, http.StatusUnauthorized, e.request(http.MethodDelete, "/api/v1/sessions", nil, withoutKey).StatusCode)
	require.Equal(t, http.StatusForbidden, e.request(http.MethodDelete, "/api/v1/sessions", nil, func(r *http.Request) {
		r.Header.Set("Origin", "https://evil.example")
	}).StatusCode)
	require.Equal(t, http.StatusOK, other("/api/v1/state").StatusCode)

	done := e.request(http.MethodDelete, "/api/v1/sessions", nil)
	require.Equal(t, http.StatusNoContent, done.StatusCode, "body: %s", done.body)
	require.Nil(t, e.sessionCookie(), "the cookie of the asking browser is cleared")

	// Every session is gone, for the API and for the shell.
	require.Equal(t, http.StatusUnauthorized, other("/api/v1/state").StatusCode)
	require.Equal(t, http.StatusUnauthorized, other("/").StatusCode)
	require.Equal(t, http.StatusUnauthorized, e.request(http.MethodGet, "/api/v1/state", nil).StatusCode)
	e.s.sessions.mu.Lock()
	require.Empty(t, e.s.sessions.sessions)
	e.s.sessions.mu.Unlock()
	require.Contains(t, e.logs.String(), "all admin sessions signed out")
	// The streams that were open are cut: they were authorized by sessions
	// that do not exist any more.
	timeout := time.After(5 * time.Second)
	for open := true; open; {
		select {
		case _, open = <-stream.lines:
		case <-timeout:
			require.FailNow(t, "the event stream outlived its session")
		}
	}
	require.Eventually(t, func() bool { return e.s.streams.Load() == 0 }, 5*time.Second, 5*time.Millisecond)

	// The owner signs in again.
	e.signIn()
	require.Equal(t, http.StatusOK, e.request(http.MethodGet, "/api/v1/state", nil).StatusCode)
}

// The page must send the key with everything it loads from the API: an <img>
// or an EventSource cannot, so the code must not use them for the API, and
// the script that takes the key out of the address bar runs before anything
// else on both pages.
func TestUISendsTheSessionKey(t *testing.T) {
	files := uiSources(t)

	firstScript := regexp.MustCompile(`<script[^>]*\ssrc="([^"]+)"`)
	for _, page := range []string{"index.html", "signin.html"} {
		m := firstScript.FindStringSubmatch(files[page])
		require.NotNil(t, m, page)
		require.Equal(t, "/assets/js/session.js", m[1], "%s: session.js must be the first script", page)
	}
	capture := files["assets/js/session.js"]
	require.Contains(t, capture, "#"+sessionKeyFragment+"=", "session.js reads the fragment the server redirects to")
	require.Contains(t, capture, "history.replaceState")
	require.Less(t, strings.Index(capture, "history.replaceState"), strings.Index(capture, "sessionStorage.setItem"),
		"the fragment leaves the address bar before anything else is done with the key")
	// A fragment is not a sign-in: any page can link here with one. The key
	// it carries is only set aside; it replaces the stored key once the
	// server has accepted it (adoptPendingKey), so that a foreign page
	// cannot sign the owner out by overwriting the key.
	require.NotContains(t, capture, "localStorage", "session.js must not store an unverified key")
	keys := files["assets/js/sessionkey.js"]
	require.Contains(t, keys, "'"+sessionKeyHeader+"'")
	adopt := keys[strings.Index(keys, "export async function adoptPendingKey"):]
	adopt = adopt[:strings.Index(adopt, "\n}\n")]
	require.Regexp(t, `fetch\('/api/v1/state',[^;]*\[SESSION_KEY_HEADER\]: pending`, adopt, "the pending key is checked with the server")
	require.Less(t, strings.Index(adopt, "fetch("), strings.Index(adopt, "setSessionKey(pending)"))
	require.Contains(t, adopt, "accepted && setSessionKey(pending)")
	for _, entry := range []string{"assets/js/main.js", "assets/js/signin.js"} {
		require.Contains(t, files[entry], "await adoptPendingKey()", entry)
	}

	for name, src := range files {
		if path.Ext(name) != ".js" {
			continue
		}
		require.NotRegexp(t, `new\s+EventSource\b`, src, "%s: EventSource cannot send the session key", name)
		require.NotRegexp(t, `src:\s*['"]/api/`, src, "%s: an element cannot send the session key, fetch the resource", name)
		// The key goes into a header, never into a URL.
		require.NotRegexp(t, `[?&](session|key)=`, src, name)
		if name == "assets/js/api.js" || name == "assets/js/signin.js" || name == "assets/js/sessionkey.js" {
			continue
		}
		require.NotRegexp(t, `fetch\(\s*['"]/api/`, src, "%s: API requests go through api.js, which adds the session key", name)
	}
	// The only fetches of the API outside api.js are the check of a new key
	// (above) and the one of the sign-in page, which sends the key as well.
	require.Regexp(t, `fetch\('/api/v1/state',[^)]*sessionHeaders\(\)`, files["assets/js/signin.js"])
	require.Regexp(t, `fetch\('/api/v1' \+ path`, files["assets/js/api.js"])
}
