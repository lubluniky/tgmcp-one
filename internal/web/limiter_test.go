package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"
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

	// Without a public URL there is no reverse proxy to believe, and this
	// machine is one source, whichever loopback address the peer has.
	for _, remote := range []string{"127.0.0.1:5000", "127.0.0.2:5000", "127.255.255.254:5000", "[::1]:5000", "[::ffff:127.0.0.1]:5000", "[::ffff:127.9.9.9]:5000"} {
		require.Equal(t, loopbackSource, source(remote), remote)
		require.Equal(t, loopbackSource, source(remote, "203.0.113.7"), remote)
	}
	require.Equal(t, "203.0.113.9", source("203.0.113.9:5000", "198.51.100.4"))
	require.Equal(t, "203.0.113.9", source("203.0.113.9:5000", "127.0.0.1"))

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
		{"127.0.0.1:5000", nil, loopbackSource},
		{"127.0.0.2:5000", nil, loopbackSource},
		{"[::1]:5000", nil, loopbackSource},
		{"127.0.0.1:5000", []string{"unknown"}, loopbackSource},
		{"127.0.0.1:5000", []string{"203.0.113.7, "}, loopbackSource},
		{"127.0.0.1:5000", []string{""}, loopbackSource},
		// A client of the proxy on this machine is this machine as well.
		{"127.0.0.1:5000", []string{"127.0.0.1"}, loopbackSource},
		{"127.0.0.1:5000", []string{"203.0.113.7, 127.8.9.10"}, loopbackSource},
		{"[::1]:5000", []string{"::1"}, loopbackSource},
		{"127.0.0.1:5000", []string{"[::ffff:127.0.0.3]:4711"}, loopbackSource},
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

// Every loopback address is this machine. Each used to be a source with
// attempts of its own, and on Linux a local program can connect from any
// address of 127.0.0.0/8: more addresses than the ceiling has attempts.
func TestLoopbackPeersShareOneSource(t *testing.T) {
	e := newEnv(t)
	require.NoError(t, e.store.SetAdminPassword("correct horse battery"))
	const wrong = `{"password":"a wrong guess"}`
	peers := []string{"127.0.0.1:40000", "127.0.0.2:40000", "[::1]:40000", "[::ffff:127.0.0.1]:40000", "127.200.7.9:40000"}
	require.Len(t, peers, passwordAttemptBurst)

	// One attempt each, and the burst of this machine is spent, whatever
	// address they claim to speak for: there is no public URL, so no proxy.
	for i, peer := range peers {
		rec := e.serveFrom(peer, wrong, forwardedFor(fmt.Sprintf("198.51.100.%d", i+1)))
		require.Equal(t, http.StatusUnauthorized, rec.Code, peer)
	}
	for i, peer := range peers {
		rec := e.serveFrom(peer, wrong, forwardedFor(fmt.Sprintf("192.0.2.%d", i+1)))
		require.Equal(t, http.StatusTooManyRequests, rec.Code, peer)
		// The interval of one source, in seconds.
		require.Equal(t, strconv.Itoa(int(passwordAttemptEvery/time.Second)), rec.Header().Get("Retry-After"))
	}
	// A peer from the network is another source.
	require.Equal(t, http.StatusUnauthorized, e.serveFrom("192.168.1.20:40000", wrong).Code)

	// One attempt comes back per interval, for all of them together.
	e.clock.Advance(passwordAttemptEvery - time.Second)
	require.Equal(t, http.StatusTooManyRequests, e.serveFrom(peers[1], wrong).Code)
	e.clock.Advance(time.Second)
	require.Equal(t, http.StatusUnauthorized, e.serveFrom(peers[1], wrong).Code)
	for _, peer := range peers {
		require.Equal(t, http.StatusTooManyRequests, e.serveFrom(peer, wrong).Code, peer)
	}
}

// The numbers that are written out in the comments of limiter.go and in the
// documentation: whoever changes a limit has to change them there too.
func TestPasswordLimitNumbers(t *testing.T) {
	const day = 24 * time.Hour
	require.Equal(t, 5, passwordAttemptBurst)
	require.Equal(t, time.Minute, passwordAttemptEvery)
	require.EqualValues(t, 1440, day/passwordAttemptEvery)

	require.Equal(t, 24, passwordCeilingSources)
	require.Equal(t, 120, passwordCeilingBurst)
	require.Equal(t, 2500*time.Millisecond, passwordCeilingEvery)
	require.EqualValues(t, 34560, day/passwordCeilingEvery)
	// The ceiling is the limit of one source, taken that many times, and the
	// division of the interval loses nothing.
	require.Equal(t, passwordAttemptBurst*passwordCeilingSources, passwordCeilingBurst)
	require.Equal(t, passwordAttemptEvery, passwordCeilingEvery*passwordCeilingSources)
}

// simulationStart is where the simulations below start their clock.
var simulationStart = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

// The ceiling used to be 60 attempts at once and one every 2 seconds, over
// sources that had 5 at once and one every 10 seconds each: 12 sources
// emptied it at a stroke, and 5 took all that came back.
//
// Now a number of sources guess for an hour, each as fast as its own limit
// allows, and the owner, one more source, does the same from the first
// moment, which is the worst one: all the bursts at once. The ceiling must
// not refuse anybody a single attempt that the limit of the source allows.
func TestFloodingSourcesDoNotReachTheCeiling(t *testing.T) {
	type source struct {
		name string
		// own is the limit of the source alone: what it would be allowed if
		// there were no ceiling.
		own     *rate.Limiter
		allowed int
	}
	for _, flooders := range []int{20, passwordCeilingSources - 1} {
		t.Run(fmt.Sprintf("%d sources and the owner", flooders), func(t *testing.T) {
			l := newPasswordLimiter()
			// The owner is the last one: at every moment the others have
			// taken what they could before the owner asks.
			sources := make([]*source, flooders+1)
			for i := range sources {
				sources[i] = &source{name: fmt.Sprintf("198.51.100.%d", i+1), own: newSourceLimiter()}
			}
			for elapsed := time.Duration(0); elapsed <= time.Hour; elapsed += time.Second {
				now := simulationStart.Add(elapsed)
				for _, src := range sources {
					// Until the limit of the source refuses, that attempt
					// included: a refused one must take nothing either.
					for {
						want := src.own.AllowN(now, 1)
						if got := l.allow(src.name, now); got != want {
							require.FailNowf(t, "the ceiling was reached", "%s after %s: allowed %t, its own limit says %t",
								src.name, elapsed, got, want)
						}
						if !want {
							break
						}
						src.allowed++
					}
				}
			}
			for _, src := range sources {
				require.Equal(t, passwordAttemptBurst+int(time.Hour/passwordAttemptEvery), src.allowed, src.name)
			}
		})
	}
}

// A peer that has a new source in every request is held by the ceiling
// alone. A program on this machine can be that peer when a public URL is
// set: it names the address it likes, as the local reverse proxy does, and
// the two cannot be told apart. This is what it gets in a day, next to a peer
// from the network, which is one source whatever it names.
func TestRotatingSourcesGetTheCeilingAndNoMore(t *testing.T) {
	e := newEnv(t)
	_, err := e.store.UpdateSettings(func(s *storeSettings) error { s.PublicURL = "https://tg.example.com"; return nil })
	require.NoError(t, err)
	local := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
	local.RemoteAddr = "127.0.0.1:40000"
	remote := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
	remote.RemoteAddr = "203.0.113.9:40000"

	const day = 24 * time.Hour
	rotating, single := newPasswordLimiter(), newPasswordLimiter()
	var gotRotating, gotSingle int
	// An attempt every second: more than twice what the ceiling refills.
	for n := 0; n <= int(day/time.Second); n++ {
		now := simulationStart.Add(time.Duration(n) * time.Second)
		named := netip.AddrFrom4([4]byte{198, byte(n >> 16), byte(n >> 8), byte(n)}).String()
		local.Header.Set("X-Forwarded-For", named)
		remote.Header.Set("X-Forwarded-For", named)
		if rotating.allow(e.s.passwordSourceOf(local), now) {
			gotRotating++
		}
		if single.allow(e.s.passwordSourceOf(remote), now) {
			gotSingle++
		}
	}
	// The burst and then the refill of a day: 5 + 1,440 for one source, and
	// 120 + 34,560 for all sources together. Before the limits were resized
	// the ceiling let 43,200 a day through, after the first 60.
	require.Equal(t, passwordAttemptBurst+int(day/passwordAttemptEvery), gotSingle)
	require.Equal(t, passwordCeilingBurst+int(day/passwordCeilingEvery), gotRotating)
	require.Less(t, gotRotating, 43200)
}
