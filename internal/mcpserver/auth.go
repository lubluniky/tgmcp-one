package mcpserver

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/store"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// Reasons a request is not authenticated. They are logged, never sent to the
// client, which always gets the same 401.
var (
	errNoToken        = errors.New("no bearer token")
	errUnknownToken   = errors.New("unknown access token")
	errLocalNotDirect = errors.New("local token used from a non-loopback peer or through a proxy")
)

// forwardingHeaders are set by reverse proxies. A request that carries one
// did not come straight from a local process, whatever its TCP peer is.
var forwardingHeaders = []string{"X-Forwarded-For", "Forwarded", "X-Real-IP"}

// principal authenticates a request by its bearer token.
func (e *endpoint) principal(r *http.Request) (toolkit.Principal, error) {
	token, ok := bearerToken(r)
	if !ok {
		return toolkit.Principal{}, errNoToken
	}
	if e.deps.LocalToken != "" && secretsEqual(token, e.deps.LocalToken) {
		// The local token is the stdio bridge on this machine. Presented from
		// anywhere else it has leaked: reject it rather than fall through.
		if !isDirectLoopback(r) {
			return toolkit.Principal{}, errLocalNotDirect
		}
		return toolkit.Principal{TokenID: toolkit.LocalTokenID, Name: "stdio", Access: core.AccessFull}, nil
	}
	if e.deps.Store == nil {
		return toolkit.Principal{}, errUnknownToken
	}
	info, ok := e.deps.Store.VerifyToken(token)
	if !ok || !info.Access.Valid() {
		return toolkit.Principal{}, errUnknownToken
	}
	return toolkit.Principal{
		TokenID:  info.ID,
		Name:     info.Name,
		Access:   info.Access,
		Accounts: info.Accounts,
	}, nil
}

// bearerToken extracts the token of "Authorization: Bearer <token>".
func bearerToken(r *http.Request) (string, bool) {
	fields := strings.Fields(r.Header.Get("Authorization"))
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
		return "", false
	}
	return fields[1], true
}

// secretsEqual compares two secrets in constant time, without revealing
// their lengths.
func secretsEqual(a, b string) bool {
	ha, hb := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

// isDirectLoopback reports whether the request comes straight from a process
// on this machine: the TCP peer is a loopback address and no proxy has
// forwarded the request.
func isDirectLoopback(r *http.Request) bool {
	for _, name := range forwardingHeaders {
		if len(r.Header.Values(name)) > 0 {
			return false
		}
	}
	return isLoopbackAddr(r.RemoteAddr)
}

// isLoopbackAddr reports whether a "host:port" address is a loopback IP,
// including IPv4 loopback mapped into IPv6.
func isLoopbackAddr(hostport string) bool {
	addr, err := netip.ParseAddrPort(hostport)
	if err != nil {
		return false
	}
	return addr.Addr().Unmap().IsLoopback()
}

// hostPolicy protects against DNS rebinding: a request that arrives on a
// loopback address must name a host this installation is known by. A browser
// page that points its own domain at 127.0.0.1 is thereby refused before
// anything else looks at the request.
//
// Requests arriving on other addresses are not restricted: the listener was
// deliberately opened to the network there, and the bearer token is the
// protection.
type hostPolicy struct {
	store *store.Store
}

func newHostPolicy(s *store.Store) *hostPolicy { return &hostPolicy{store: s} }

func (p *hostPolicy) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && local != nil {
			if isLoopbackAddr(local.String()) && !p.allowed(r.Host) {
				http.Error(w, "Forbidden: this Host header is not accepted on a loopback address.", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// allowed reports whether a Host header names this installation: a loopback
// name, the configured listen host or the host of the public URL. The
// settings are read on every request, as they can change at run time.
func (p *hostPolicy) allowed(hostHeader string) bool {
	host := hostOnly(hostHeader)
	if host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	if ip, err := netip.ParseAddr(host); err == nil && ip.Unmap().IsLoopback() {
		return true
	}
	if p.store == nil {
		return false
	}
	if listen := hostOnly(p.store.ListenAddr()); listen != "" && listen == host {
		return true
	}
	if public := p.store.PublicURL(); public != "" {
		if u, err := url.Parse(public); err == nil && strings.EqualFold(u.Hostname(), host) {
			return true
		}
	}
	return false
}

// hostOnly returns the lower-case host of a "host", "host:port" or
// "[ipv6]:port" value.
func hostOnly(hostport string) string {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	return strings.ToLower(strings.Trim(host, "[]"))
}
