package web

import (
	"crypto/sha256"
	"crypto/subtle"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// contentSecurityPolicy allows only same-origin resources: no inline script
// or style, no remote origins, no framing. Images may also come from blob
// URLs, which only a script of this origin can create: the page fetches the
// QR code of a login with its session key, which an <img> could not send.
const contentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; " +
	"img-src 'self' blob:; connect-src 'self'; font-src 'self'; form-action 'self'; " +
	"base-uri 'none'; frame-ancestors 'none'"

func setSecurityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", contentSecurityPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
}

// splitHost splits a Host header or URL host into a lower-case host name
// (without IPv6 brackets or a trailing dot) and a port, which may be empty.
func splitHost(hostport string) (host, port string, ok bool) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host, port = hostport, ""
		if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
			host = host[1 : len(host)-1]
		} else if strings.ContainsAny(host, ":[]") {
			return "", "", false
		}
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return host, port, host != ""
}

// hostAllowed validates the Host header against the allow-list, which stops
// DNS rebinding: a page of a foreign site whose name was re-pointed to this
// machine still sends its own name as Host. Allowed are
//
//   - loopback names and addresses with the listen port;
//   - the host of Deps.ListenURL with the listen port;
//   - the IP address the connection actually arrived on (covers a listener
//     bound to all interfaces; an IP literal cannot be rebound);
//   - the host of the public URL.
func (s *server) hostAllowed(r *http.Request) bool {
	host, port, ok := splitHost(r.Host)
	if !ok {
		return false
	}
	listenPort := port
	if listenPort == "" {
		listenPort = s.listenDefaultPort
	}
	if listenPort == s.listenPort {
		if host == "localhost" || host == s.listenHost {
			return true
		}
		if ip, err := netip.ParseAddr(host); err == nil {
			ip = ip.Unmap()
			if ip.IsLoopback() {
				return true
			}
			if local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
				if ap, err := netip.ParseAddrPort(local.String()); err == nil && ap.Addr().Unmap() == ip {
					return true
				}
			}
		}
	}
	if pub, err := url.Parse(s.deps.Store.PublicURL()); err == nil && pub.Host != "" {
		publicPort := port
		if publicPort == "" {
			publicPort = defaultPort(pub.Scheme)
		}
		pubPort := pub.Port()
		if pubPort == "" {
			pubPort = defaultPort(pub.Scheme)
		}
		if host == strings.ToLower(strings.TrimSuffix(pub.Hostname(), ".")) && publicPort == pubPort {
			return true
		}
	}
	return false
}

// sameOrigin reports whether two absolute URLs have the same scheme, host and
// port.
func sameOrigin(a, b string) bool {
	ua, err := url.Parse(a)
	if err != nil || ua.Host == "" {
		return false
	}
	ub, err := url.Parse(b)
	if err != nil || ub.Host == "" {
		return false
	}
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		return defaultPort(u.Scheme)
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) &&
		strings.EqualFold(ua.Hostname(), ub.Hostname()) && port(ua) == port(ub)
}

// crossOriginAllowed reports whether a request may change state: it must not
// come from a page of another origin.
func (s *server) crossOriginAllowed(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if r.Header.Get("Sec-Fetch-Site") != "" || origin == "" {
		// The browser's own verdict, or no sign of a browser at all.
		return s.crossOrigin.Check(r) == nil
	}
	// An older browser: only Origin tells where the request comes from. The
	// standard check compares its host with Host and ignores the scheme, so
	// that a page of http://tg.example could write to https://tg.example. It
	// also fails for a legitimate request when a reverse proxy rewrites Host.
	// Compare the whole origin, scheme included, with the origins this
	// application is served from: the public URL, and the address the
	// request was sent to.
	pub := s.deps.Store.PublicURL()
	if pub != "" && sameOrigin(origin, pub) {
		return true
	}
	if pubURL, err := url.Parse(pub); err == nil && pub != "" {
		if host, _, ok := splitHost(r.Host); ok && host == strings.ToLower(strings.TrimSuffix(pubURL.Hostname(), ".")) {
			// The request names the public host: its origin is the public
			// URL and nothing else, whatever scheme the proxy speaks to us.
			return false
		}
	}
	scheme := "http"
	if s.requestIsHTTPS(r) {
		scheme = "https"
	}
	return sameOrigin(origin, scheme+"://"+r.Host)
}

// browserWrite protects state-changing requests of the browser-facing APIs:
// they must be same-origin and, if they carry a body, JSON. Requiring a JSON
// content type also keeps plain HTML forms of other sites out.
func (s *server) browserWrite(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		if !s.crossOriginAllowed(r) {
			writeError(w, http.StatusForbidden, "cross_origin", "Cross-origin requests are not allowed.")
			return
		}
		if r.ContentLength != 0 {
			mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || mediaType != "application/json" {
				writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type",
					"The request body must be JSON (Content-Type: application/json).")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// isLocalRequest reports whether the request comes directly from this
// machine: a loopback TCP peer and no sign of a reverse proxy in between.
func isLocalRequest(r *http.Request) bool {
	for _, name := range []string{"X-Forwarded-For", "Forwarded", "X-Real-Ip"} {
		if len(r.Header.Values(name)) > 0 {
			return false
		}
	}
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	return err == nil && ap.Addr().Unmap().IsLoopback()
}

// secretsEqual compares two secrets in constant time, without leaking their
// lengths.
func secretsEqual(a, b string) bool {
	ha, hb := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

// requireAdminSecret guards the control API: only the CLI on this machine,
// which reads the admin secret from the runtime file, may call it. A daemon
// published behind a reverse proxy does not expose it, even to a caller that
// learned the secret.
func (s *server) requireAdminSecret(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLocalRequest(r) {
			writeError(w, http.StatusForbidden, "forbidden", "The control API is only available from this machine.")
			return
		}
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" || s.deps.AdminSecret == "" || !secretsEqual(token, s.deps.AdminSecret) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, http.StatusUnauthorized, "unauthorized", "The admin secret is missing or wrong.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requestIsHTTPS reports whether the browser reached the daemon over HTTPS:
// directly, or through a TLS-terminating reverse proxy.
func (s *server) requestIsHTTPS(r *http.Request) bool {
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return true
	}
	pub, err := url.Parse(s.deps.Store.PublicURL())
	if err != nil || pub.Scheme != "https" {
		return false
	}
	host, _, ok := splitHost(r.Host)
	return ok && host == strings.ToLower(pub.Hostname())
}
