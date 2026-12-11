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
	// attempts of one source: a burst, then one attempt per interval.
	passwordAttemptEvery = 10 * time.Second
	passwordAttemptBurst = 5
	// passwordCeilingEvery and passwordCeilingBurst are the second line: the
	// attempts of all sources together. Generous, so that one source, or a
	// few, cannot use it up and lock the owner out; it bounds what an
	// attacker with very many addresses gets.
	passwordCeilingEvery = 2 * time.Second
	passwordCeilingBurst = 60
	// maxPasswordSources bounds the table of sources. Sources that do not
	// fit share one bucket.
	maxPasswordSources = 1024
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
