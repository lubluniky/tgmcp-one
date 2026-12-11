package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCrossOriginRequestsAreRejected(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	token := map[string]any{"name": "x", "access": "read"}

	// The session cookie is attached by hand here: a real browser would not
	// even send it, because of SameSite=Strict.
	for name, edit := range map[string]func(*http.Request){
		"foreign Origin":     func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") },
		"cross-site fetch":   func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"same-site fetch":    func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") },
		"other port, origin": func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:1") },
		"null origin":        func(r *http.Request) { r.Header.Set("Origin", "null") },
	} {
		resp := e.request(http.MethodPost, "/api/v1/tokens", token, edit)
		require.Equal(t, http.StatusForbidden, resp.StatusCode, name)
		require.Equal(t, "cross_origin", resp.errorCode(t), name)
	}
	require.Empty(t, e.store.Tokens())

	// The same holds for /auth and for every state-changing method.
	resp := e.request(http.MethodPost, "/auth/logout", nil, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") })
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	require.Equal(t, http.StatusOK, e.request(http.MethodGet, "/api/v1/state", nil).StatusCode, "still signed in")
	resp = e.request(http.MethodPost, "/auth/login", map[string]any{"password": "x"}, func(r *http.Request) {
		r.Header.Set("Sec-Fetch-Site", "cross-site")
	})
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		resp := e.request(method, "/api/v1/settings/password", nil, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") })
		require.Equal(t, http.StatusForbidden, resp.StatusCode, method)
	}

	// Same-origin requests pass.
	for name, edit := range map[string]func(*http.Request){
		"same Origin":       func(r *http.Request) { r.Header.Set("Origin", e.srv.URL) },
		"same-origin fetch": func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-origin") },
		"not a browser":     func(*http.Request) {},
	} {
		resp := e.request(http.MethodPost, "/api/v1/tokens", token, edit)
		require.Equal(t, http.StatusCreated, resp.StatusCode, name)
	}
}

// TestCrossOriginBehindProxy covers a reverse proxy that rewrites Host: the
// browser's origin is then the public URL, not the Host the daemon sees.
func TestCrossOriginBehindProxy(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	token := map[string]any{"name": "x", "access": "read"}
	public := func(r *http.Request) { r.Header.Set("Origin", "https://tg.example.com") }

	require.Equal(t, http.StatusForbidden, e.request(http.MethodPost, "/api/v1/tokens", token, public).StatusCode)

	_, err := e.store.UpdateSettings(func(s *storeSettings) error { s.PublicURL = "https://tg.example.com"; return nil })
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, e.request(http.MethodPost, "/api/v1/tokens", token, public).StatusCode)

	// Only that exact origin, and never against the browser's own verdict.
	for name, edit := range map[string]func(*http.Request){
		"other scheme": func(r *http.Request) { r.Header.Set("Origin", "http://tg.example.com") },
		"other port":   func(r *http.Request) { r.Header.Set("Origin", "https://tg.example.com:8443") },
		"subdomain":    func(r *http.Request) { r.Header.Set("Origin", "https://x.tg.example.com") },
		"cross-site": func(r *http.Request) {
			r.Header.Set("Origin", "https://tg.example.com")
			r.Header.Set("Sec-Fetch-Site", "cross-site")
		},
	} {
		require.Equal(t, http.StatusForbidden, e.request(http.MethodPost, "/api/v1/tokens", token, edit).StatusCode, name)
	}
}

// Without Sec-Fetch-Site (an older browser) only Origin says where a request
// comes from, and its scheme counts: a page of http://tg.example.com, which
// anybody on the network path can serve, is not https://tg.example.com.
func TestCrossOriginComparesTheScheme(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	token := map[string]any{"name": "x", "access": "read"}
	post := func(host, origin string, edit ...func(*http.Request)) int {
		return e.request(http.MethodPost, "/api/v1/tokens", token, append([]func(*http.Request){func(r *http.Request) {
			if host != "" {
				r.Host = host
			}
			r.Header.Set("Origin", origin)
		}}, edit...)...).StatusCode
	}
	forwardedHTTPS := func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https") }
	forwardedHTTP := func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "http") }

	// Directly on the listener, which speaks plain HTTP.
	require.Equal(t, http.StatusCreated, post("", e.srv.URL))
	require.Equal(t, http.StatusForbidden, post("", strings.Replace(e.srv.URL, "http://", "https://", 1)))

	// Behind a reverse proxy that keeps the Host header.
	_, err := e.store.UpdateSettings(func(s *storeSettings) error { s.PublicURL = "https://tg.example.com"; return nil })
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, post("tg.example.com", "https://tg.example.com"))
	require.Equal(t, http.StatusCreated, post("tg.example.com", "https://tg.example.com", forwardedHTTPS))
	for name, status := range map[string]int{
		"other scheme":                  post("tg.example.com", "http://tg.example.com"),
		"other scheme, forwarded https": post("tg.example.com", "http://tg.example.com", forwardedHTTPS),
		"other scheme, forwarded http":  post("tg.example.com", "http://tg.example.com", forwardedHTTP),
		"other scheme, explicit port":   post("tg.example.com", "http://tg.example.com:443"),
		"other scheme, port 80":         post("tg.example.com:443", "http://tg.example.com:80"),
		"other port":                    post("tg.example.com", "https://tg.example.com:8443"),
		"other host":                    post("tg.example.com", "https://evil.example"),
	} {
		require.Equal(t, http.StatusForbidden, status, name)
	}
	// The local address still works next to the public one, with its scheme.
	require.Equal(t, http.StatusCreated, post("", e.srv.URL))
	require.Equal(t, http.StatusForbidden, post("", strings.Replace(e.srv.URL, "http://", "https://", 1)))

	// A public URL over plain HTTP is compared the same way.
	_, err = e.store.UpdateSettings(func(s *storeSettings) error { s.PublicURL = "http://tg.example.com"; return nil })
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, post("tg.example.com", "http://tg.example.com"))
	require.Equal(t, http.StatusForbidden, post("tg.example.com", "https://tg.example.com"))
}

func TestAPIAcceptsOnlyJSON(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	for _, contentType := range []string{"text/plain", "application/x-www-form-urlencoded", "multipart/form-data; boundary=x", ""} {
		resp := e.request(http.MethodPost, "/api/v1/tokens", map[string]any{"name": "x", "access": "read"}, func(r *http.Request) {
			r.Header.Set("Content-Type", contentType)
			if contentType == "" {
				r.Header.Del("Content-Type")
			}
		})
		require.Equal(t, http.StatusUnsupportedMediaType, resp.StatusCode, contentType)
		require.Equal(t, "unsupported_media_type", resp.errorCode(t), contentType)
	}
	require.Empty(t, e.store.Tokens())

	ok := e.request(http.MethodPost, "/api/v1/tokens", map[string]any{"name": "x", "access": "read"}, func(r *http.Request) {
		r.Header.Set("Content-Type", "application/json; charset=utf-8")
	})
	require.Equal(t, http.StatusCreated, ok.StatusCode)
}

func TestSecurityHeaders(t *testing.T) {
	e := newEnv(t)

	check := func(path string, resp response) {
		t.Helper()
		h := resp.Header
		csp := h.Get("Content-Security-Policy")
		for _, directive := range []string{"default-src 'none'", "script-src 'self'", "style-src 'self'", "frame-ancestors 'none'", "base-uri 'none'", "form-action 'self'"} {
			require.Contains(t, csp, directive, path)
		}
		for _, forbidden := range []string{"unsafe-inline", "unsafe-eval", "http:", "https:", "data:", "*"} {
			require.NotContains(t, csp, forbidden, path)
		}
		// Blob URLs, which only this origin's script creates, are for
		// images alone: the QR code that the page fetches with its key.
		require.Contains(t, csp, "img-src 'self' blob:;", path)
		require.Equal(t, 1, strings.Count(csp, "blob:"), path)
		require.Equal(t, "nosniff", h.Get("X-Content-Type-Options"), path)
		require.Equal(t, "no-referrer", h.Get("Referrer-Policy"), path)
		require.Equal(t, "DENY", h.Get("X-Frame-Options"), path)
	}

	// Without a session.
	for _, path := range []string{"/", "/healthz", "/api/v1/state", "/assets/app.css", "/auth/exchange?token=x", "/internal/v1/status", "/nope"} {
		check(path, e.request(http.MethodGet, path, nil))
	}
	e.signIn()
	for _, path := range []string{"/", "/api/v1/state", "/api/v1/settings", "/api/v1/tokens", "/api/v1/activity", "/api/v1/accounts"} {
		resp := e.request(http.MethodGet, path, nil)
		require.Equal(t, http.StatusOK, resp.StatusCode, path)
		check(path, resp)
		require.Equal(t, "no-store", resp.Header.Get("Cache-Control"), path)
	}
	// Errors are not cached either.
	require.Equal(t, "no-store", e.request(http.MethodGet, "/api/v1/nope", nil).Header.Get("Cache-Control"))
	// The refusal of a foreign Host is a page of this application as well.
	for _, path := range []string{"/healthz", "/", "/mcp"} {
		refused := e.request(http.MethodGet, path, nil, func(r *http.Request) { r.Host = "evil.example" })
		require.Equal(t, http.StatusForbidden, refused.StatusCode, path)
		check(path, refused)
		require.Equal(t, "no-store", refused.Header.Get("Cache-Control"), path)
	}
}

func TestSecretsEqual(t *testing.T) {
	require.True(t, secretsEqual("abc", "abc"))
	require.False(t, secretsEqual("abc", "abd"))
	require.False(t, secretsEqual("abc", "abcd"))
	require.False(t, secretsEqual("", "abc"))
}

func TestSplitHost(t *testing.T) {
	for in, want := range map[string][2]string{
		"example.com":      {"example.com", ""},
		"Example.COM:8080": {"example.com", "8080"},
		"example.com.":     {"example.com", ""},
		"127.0.0.1:80":     {"127.0.0.1", "80"},
		"[::1]:8484":       {"::1", "8484"},
		"[::1]":            {"::1", ""},
	} {
		host, port, ok := splitHost(in)
		require.True(t, ok, in)
		require.Equal(t, want, [2]string{host, port}, in)
	}
	for _, in := range []string{"", "::1", "a:b:c", "[::1", ":80"} {
		_, _, ok := splitHost(in)
		require.False(t, ok, in)
	}
}

func TestQRSVG(t *testing.T) {
	svg, err := qrSVG("tg://login?token=AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA")
	require.NoError(t, err)
	s := string(svg)
	require.True(t, strings.HasPrefix(s, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 `))
	require.True(t, strings.HasSuffix(s, `</svg>`))
	// Dark modules on a light background, whatever the theme of the page.
	require.Contains(t, s, `<rect `)
	require.Contains(t, s, `fill="#fff"`)
	require.Contains(t, s, `<path fill="#000"`)
	// The top-left finder pattern starts after the quiet zone: a run of 7.
	require.Contains(t, s, `d="M4 4h7v1h-7z`)
	require.NotContains(t, s, "token=", "the image must not carry the link as text")
}
