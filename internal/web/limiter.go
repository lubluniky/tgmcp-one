package web

import (
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const (
	// passwordAttemptEvery and passwordAttemptBurst limit the password
	// attempts of one source: 5 at once, for an owner who mistypes, then one
	// a minute, which is 1,440 a day.
	passwordAttemptEvery = time.Minute
	passwordAttemptBurst = 5
	// passwordCeilingSources sizes the second line, the ceiling over the
	// attempts of all sources together: it is the limit of one source, 24
	// times. That makes 120 attempts at once, then one every 2.5 seconds.
	//
	// So the ceiling never refuses what 24 sources do within their own
	// limits: 23 sources that guess as fast as they may, for as long as they
	// like, do not take one attempt from the owner. More sources than that,
	// or a peer that passes for a new source in every request (see
	// passwordSourceOf), can use the ceiling up and keep the owner from
	// signing in with the password, as long as they go on; the login link of
	// "tgmcp open" is not limited here. What all of them get together is what
	// the ceiling lets through: 34,560 attempts a day after the first 120.
	passwordCeilingSources = 24
	passwordCeilingEvery   = passwordAttemptEvery / passwordCeilingSources
	passwordCeilingBurst   = passwordAttemptBurst * passwordCeilingSources
	// maxPasswordSources bounds the table of sources. Sources that do not
	// fit share one bucket.
	maxPasswordSources = 1024

	// loopbackSource is the source of the requests that come from this
	// machine, whichever of its loopback addresses they use.
	loopbackSource = "loopback"
)

// passwordLimiter limits password attempts per source, so that the wrong
// guesses of a stranger do not take the attempts of the owner away.
type passwordLimiter struct {
	mu      sync.Mutex
	sources map[string]*passwordSource
	// overflow is the bucket of the sources that found the table full of
	// sources that are still limited. Evicting one of those instead would
	// hand it a fresh burst.
	overflow *rate.Limiter
	ceiling  *rate.Limiter
}

type passwordSource struct {
	limiter *rate.Limiter
	// seen is when the source made its last attempt.
	seen time.Time
}

func newSourceLimiter() *rate.Limiter {
	return rate.NewLimiter(rate.Every(passwordAttemptEvery), passwordAttemptBurst)
}

func newPasswordLimiter() *passwordLimiter {
	return &passwordLimiter{
		sources:  map[string]*passwordSource{},
		overflow: newSourceLimiter(),
		ceiling:  rate.NewLimiter(rate.Every(passwordCeilingEvery), passwordCeilingBurst),
	}
}

// allow reports whether the source may make a password attempt now, and
// counts it.
func (l *passwordLimiter) allow(source string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.sources[source]
	if !ok {
		if len(l.sources) >= maxPasswordSources {
			// A source that was quiet for long enough has its whole burst
			// back: forgetting it changes nothing.
			for key, old := range l.sources {
				if now.Sub(old.seen) >= passwordAttemptEvery*passwordAttemptBurst {
					delete(l.sources, key)
				}
			}
		}
		if len(l.sources) < maxPasswordSources {
			entry = &passwordSource{limiter: newSourceLimiter()}
			l.sources[source] = entry
		}
	}
	limiter := l.overflow
	if entry != nil {
		entry.seen = now
		limiter = entry.limiter
	}
	// The source first: an attempt that its own limit refuses must not take
	// from the ceiling, or one flooding source would still lock everyone out.
	return limiter.AllowN(now, 1) && l.ceiling.AllowN(now, 1)
}

// passwordSourceOf returns what the password limiter takes as the source of
// a request: the TCP peer, or, when the peer is this machine and a public URL
// is configured, the client the local reverse proxy names. X-Forwarded-For is
// honored only then: anybody else could put any address there.
//
// So can a program on this machine that is not the proxy: the two cannot be
// told apart. Such a program has a new source in every request if it likes,
// and is held by the ceiling alone.
//
// This machine is one source, whatever loopback address a request comes from
// or the proxy names: a local program can connect from ::1 as well as from
// 127.0.0.1, and on Linux from any other address of 127.0.0.0/8.
//
// An IPv6 source is its /64, which is what one customer usually gets: a
// single machine has more addresses in it than the table has room for.
func (s *server) passwordSourceOf(r *http.Request) string {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return "unknown"
	}
	addr := ap.Addr().Unmap()
	if addr.IsLoopback() && s.deps.Store.PublicURL() != "" {
		if forwarded, ok := lastForwardedFor(r); ok {
			addr = forwarded
		}
	}
	if addr.IsLoopback() {
		return loopbackSource
	}
	if addr.Is6() {
		if prefix, err := addr.WithZone("").Prefix(64); err == nil {
			return prefix.String()
		}
	}
	return addr.String()
}

// lastForwardedFor returns the right-most address of X-Forwarded-For: the one
// the nearest proxy added, the peer it saw. The addresses to its left are
// whatever the client claimed.
func lastForwardedFor(r *http.Request) (netip.Addr, bool) {
	values := r.Header.Values("X-Forwarded-For")
	if len(values) == 0 {
		return netip.Addr{}, false
	}
	last := values[len(values)-1]
	if i := strings.LastIndexByte(last, ','); i >= 0 {
		last = last[i+1:]
	}
	last = strings.TrimSpace(last)
	if addr, err := netip.ParseAddr(last); err == nil {
		return addr.Unmap(), true
	}
	// Some proxies add the port.
	if ap, err := netip.ParseAddrPort(last); err == nil {
		return ap.Addr().Unmap(), true
	}
	return netip.Addr{}, false
}
