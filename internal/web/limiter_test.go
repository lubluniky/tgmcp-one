package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// forwardedFor makes a request look like one the local reverse proxy passed
// on for the client address.
func forwardedFor(addr string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("X-Forwarded-For", addr) }
}

// The limiter of password attempts used to be one bucket for the whole
// installation: a few wrong guesses by anyone, and the owner's correct
// password was refused. Each source has its own attempts now.
func TestPasswordFloodDoesNotLockTheOwnerOut(t *testing.T) {
	e := newEnv(t)
	const password = "correct horse battery"
	require.NoError(t, e.store.SetAdminPassword(password))
	_, err := e.store.UpdateSettings(func(s *storeSettings) error { s.PublicURL = "https://tg.example.com"; return nil })
	require.NoError(t, err)

	wrong := map[string]any{"password": "a wrong guess"}
	right := map[string]any{"password": password}
	stranger := forwardedFor("203.0.113.7")

	// The stranger spends the attempts of its address, and keeps trying.
	for i := range 4 * passwordAttemptBurst {
		resp := e.request(http.MethodPost, "/auth/login", wrong, stranger)
		want := http.StatusUnauthorized
		if i >= passwordAttemptBurst {
			want = http.StatusTooManyRequests
		}
		require.Equal(t, want, resp.StatusCode, "attempt %d", i)
	}
	// Even the right password is refused from there: one source is limited.
	limited := e.request(http.MethodPost, "/auth/login", right, stranger)
	require.Equal(t, http.StatusTooManyRequests, limited.StatusCode)
	require.Equal(t, "rate_limited", limited.errorCode(t))
	require.NotEmpty(t, limited.Header.Get("Retry-After"))

	// The owner, from another address, signs in at the first attempt.
	require.Equal(t, http.StatusOK, e.request(http.MethodPost, "/auth/login", right, forwardedFor("198.51.100.4")).StatusCode)
	// And from this machine, without the proxy.
	require.Equal(t, http.StatusOK, e.request(http.MethodPost, "/auth/login", right).StatusCode)

	// The stranger's address gets one attempt back per interval.
	e.clock.Advance(passwordAttemptEvery)
	require.Equal(t, http.StatusUnauthorized, e.request(http.MethodPost, "/auth/login", wrong, stranger).StatusCode)
	require.Equal(t, http.StatusTooManyRequests, e.request(http.MethodPost, "/auth/login", wrong, stranger).StatusCode)
}

// serveFrom runs a request through the server as if it came from the TCP
// peer addr, which a real connection of a test cannot be.
func (e *env) serveFrom(addr string, body string, edit ...func(*http.Request)) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodPost, e.srv.URL+"/auth/login", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = addr
	for _, fn := range edit {
		fn(req)
	}
	rec := httptest.NewRecorder()
	e.s.ServeHTTP(rec, req)
	return rec
}

// X-Forwarded-For is whatever the sender writes. Only the local reverse proxy
// is believed: a peer from the network that names another address in every
// request must not get new attempts for each.
func TestForgedForwardedForIsIgnored(t *testing.T) {
	e := newEnv(t)
	require.NoError(t, e.store.SetAdminPassword("correct horse battery"))
	_, err := e.store.UpdateSettings(func(s *storeSettings) error { s.PublicURL = "https://tg.example.com"; return nil })
	require.NoError(t, err)

	const wrong = `{"password":"a wrong guess"}`
	for i := range 3 * passwordAttemptBurst {
		rec := e.serveFrom("203.0.113.9:40000", wrong, forwardedFor(fmt.Sprintf("198.51.100.%d", i+1)))
		want := http.StatusUnauthorized
		if i >= passwordAttemptBurst {
			want = http.StatusTooManyRequests
		}
		require.Equal(t, want, rec.Code, "attempt %d", i)
	}
	// Another peer has its own attempts.
	require.Equal(t, http.StatusUnauthorized, e.serveFrom("203.0.113.10:40000", wrong).Code)

	// Through the local proxy the same header is the source.
	for i := range 3 * passwordAttemptBurst {
		rec := e.serveFrom("127.0.0.1:40000", wrong, forwardedFor(fmt.Sprintf("192.0.2.%d", i+1)))
		require.Equal(t, http.StatusUnauthorized, rec.Code, "attempt %d", i)
	}
}

func TestPasswordSource(t *testing.T) {
	e := newEnv(t)
	source := func(remote string, forwarded ...string) string {
		r := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
		r.RemoteAddr = remote
		for _, value := range forwarded {
			r.Header.Add("X-Forwarded-For", value)
		}
		return e.s.passwordSourceOf(r)
	}

	// Without a public URL there is no reverse proxy to believe.
	require.Equal(t, "127.0.0.1", source("127.0.0.1:5000", "203.0.113.7"))
	require.Equal(t, "203.0.113.9", source("203.0.113.9:5000", "198.51.100.4"))

	_, err := e.store.UpdateSettings(func(s *storeSettings) error { s.PublicURL = "https://tg.example.com"; return nil })
	require.NoError(t, err)
	for _, tc := range []struct {
		remote    string
		forwarded []string
		want      string
	}{
		// The local proxy: the right-most address, the one it added itself.
		{"127.0.0.1:5000", []string{"203.0.113.7"}, "203.0.113.7"},
		{"127.0.0.1:5000", []string{"10.0.0.1, 203.0.113.7"}, "203.0.113.7"},
		{"127.0.0.1:5000", []string{"203.0.113.7,198.51.100.4 "}, "198.51.100.4"},
		{"127.0.0.1:5000", []string{"10.0.0.1", "10.0.0.2, 203.0.113.7"}, "203.0.113.7"},
		{"[::1]:5000", []string{"203.0.113.7"}, "203.0.113.7"},
		{"[::ffff:127.0.0.1]:5000", []string{"203.0.113.7"}, "203.0.113.7"},
		{"127.0.0.1:5000", []string{"203.0.113.7:4711"}, "203.0.113.7"},
		{"127.0.0.1:5000", []string{"::ffff:203.0.113.7"}, "203.0.113.7"},
		// IPv6 clients count by /64.
		{"127.0.0.1:5000", []string{"2001:db8:1:2:3:4:5:6"}, "2001:db8:1:2::/64"},
		{"127.0.0.1:5000", []string{"[2001:db8:1:2::9]:443"}, "2001:db8:1:2::/64"},
		// A direct local request, and a header that names no address.
		{"127.0.0.1:5000", nil, "127.0.0.1"},
		{"127.0.0.1:5000", []string{"unknown"}, "127.0.0.1"},
		{"127.0.0.1:5000", []string{"203.0.113.7, "}, "127.0.0.1"},
		{"127.0.0.1:5000", []string{""}, "127.0.0.1"},
		// Anybody else is its own TCP address, whatever it claims.
		{"203.0.113.9:5000", []string{"198.51.100.4"}, "203.0.113.9"},
		{"203.0.113.9:5000", []string{"127.0.0.1"}, "203.0.113.9"},
		{"192.168.1.20:5000", []string{"198.51.100.4"}, "192.168.1.20"},
		{"[2001:db8:1:2::9]:5000", []string{"198.51.100.4"}, "2001:db8:1:2::/64"},
		{"[2001:db8:1:2:ffff::1]:5000", nil, "2001:db8:1:2::/64"},
		{"[fe80::1%en0]:5000", nil, "fe80::/64"},
		{"", nil, "unknown"},
		{"@", []string{"198.51.100.4"}, "unknown"},
	} {
		require.Equal(t, tc.want, source(tc.remote, tc.forwarded...), "%s forwarded %q", tc.remote, tc.forwarded)
	}
}

// The table of sources is bounded, whatever number of addresses an attacker
// has, and what it holds is released again.
func TestPasswordLimiterIsBounded(t *testing.T) {
	l := newPasswordLimiter()
	now := time.Now()
	sourceName := func(i int) string { return fmt.Sprintf("198.18.%d.%d", i/256, i%256) }
	size := func() int {
		l.mu.Lock()
		defer l.mu.Unlock()
		return len(l.sources)
	}

	for i := range 3 * maxPasswordSources {
		l.allow(sourceName(i), now)
		require.LessOrEqual(t, size(), maxPasswordSources)
	}
	require.Equal(t, maxPasswordSources, size())

	// The ceiling was reached long ago: nobody gets in right now, known
	// source or new one.
	require.False(t, l.allow(sourceName(0), now))
	require.False(t, l.allow("203.0.113.200", now))

	// Sources that found the table full share one bucket: they do not push
	// the limited ones out, which would give those a fresh burst. Once the
	// ceiling has refilled, the shared bucket is what limits them.
	now = now.Add(passwordCeilingEvery * passwordCeilingBurst)
	for i := range maxPasswordSources {
		l.sources[sourceName(i)].seen = now // still active
	}
	for i := range passwordAttemptBurst {
		require.True(t, l.allow(fmt.Sprintf("203.0.113.%d", i), now), "overflow attempt %d", i)
	}
	require.False(t, l.allow("203.0.113.99", now), "the shared bucket is spent")
	require.Equal(t, maxPasswordSources, size())
	_, known := l.sources["203.0.113.99"]
	require.False(t, known)

	// When the sources have been quiet for long enough to have their whole
	// burst back, they are forgotten, and a new one gets its own bucket.
	now = now.Add(passwordAttemptEvery * passwordAttemptBurst)
	require.True(t, l.allow("203.0.113.99", now))
	require.Equal(t, 1, size())
}

// The ceiling over all sources is a second line, and a generous one: a single
// source cannot reach it, because its own limit refuses it first and a
// refused attempt takes nothing from the ceiling.
func TestPasswordCeiling(t *testing.T) {
	l := newPasswordLimiter()
	now := time.Now()

	for range 100 * passwordCeilingBurst {
		l.allow("203.0.113.7", now)
	}
	require.True(t, l.allow("198.51.100.4", now), "one flooding source used the ceiling up")

	// Very many sources together do reach it.
	allowed := 0
	for i := range 4 * passwordCeilingBurst {
		if l.allow(fmt.Sprintf("192.0.2.%d", i), now) {
			allowed++
		}
	}
	require.Less(t, allowed, passwordCeilingBurst)
	require.Greater(t, allowed, passwordCeilingBurst/2)
	require.False(t, l.allow("198.51.100.99", now))
	// It refills.
	require.True(t, l.allow("198.51.100.99", now.Add(passwordCeilingEvery)))
}
