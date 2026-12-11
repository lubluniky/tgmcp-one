package web

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"sync"
	"time"

	"github.com/lubluniky/tgmcp-one/internal/store"
)

const (
	// sessionTTL is the sliding lifetime of an admin session.
	sessionTTL = 7 * 24 * time.Hour
	// sessionRefresh is how often the cookie of an active session is re-sent
	// with a new expiry.
	sessionRefresh = time.Hour
	// maxSessions bounds the session table; the session closest to its expiry
	// is dropped first.
	maxSessions = 64

	// linkTTL is the lifetime of a one-time login link.
	linkTTL = 5 * time.Minute
	// maxLinks bounds the number of unused login links.
	maxLinks = 16

	// secretLength is the length of session IDs, session keys and login link
	// tokens in base62 characters: about 190 bits.
	secretLength = 32

	// sessionKeyHeader carries the session key of a request of the REST API.
	sessionKeyHeader = "X-Tgmcp-Session-Key"
	// sessionKeyFragment is the name under which a login link hands the
	// session key to the page, in the fragment of the URL it redirects to:
	// "/#session=<key>". See ui/assets/js/session.js.
	sessionKeyFragment = "session"
)

// secretKey is the SHA-256 of a session ID, a session key or a login token.
// Only hashes are kept in memory, so that a memory dump or a timing side
// channel of the map lookup does not reveal a usable secret.
type secretKey [sha256.Size]byte

// An admin session is held by two secrets, and a request of the REST API
// needs both:
//
//   - the session ID, in an HttpOnly cookie that scripts cannot read;
//   - the session key, which the page keeps in localStorage and sends in the
//     sessionKeyHeader of every request.
//
// Cookies are not isolated by port: the browser also sends the cookie to any
// other server on the same host name, such as a program of another user of
// this machine on another port of 127.0.0.1. localStorage is isolated by
// scheme, host and port, so that program never sees the key, and the cookie
// it captured opens nothing.
type session struct {
	// key is the hash of the session key.
	key     secretKey
	expires time.Time
	// cookieSent is when the cookie was last sent to the browser.
	cookieSent time.Time
	// ended is closed when the session leaves the table, whatever the reason.
	// The event streams that were opened with the session watch it.
	ended chan struct{}
}

// sessionState is what a request presented.
type sessionState int

const (
	// sessionNone: no session cookie, or not one of a live session.
	sessionNone sessionState = iota
	// sessionNoKey: the cookie of a live session, without its key.
	sessionNoKey
	// sessionValid: the cookie of a live session and its key.
	sessionValid
)

// sessionTable holds the admin sessions in memory: they do not survive a
// restart of the daemon. Expired entries are removed lazily, when they are
// looked up or a session is created; there is no background goroutine.
type sessionTable struct {
	mu       sync.Mutex
	sessions map[secretKey]*session
}

func newSessionTable() *sessionTable {
	return &sessionTable{sessions: map[secretKey]*session{}}
}

// drop takes a session out of the table and ends the event streams that were
// opened with it. Every removal goes through here: a session is in the table
// exactly as long as its ended channel is open. The caller holds t.mu.
func (t *sessionTable) drop(hash secretKey) {
	if sess, ok := t.sessions[hash]; ok {
		delete(t.sessions, hash)
		close(sess.ended)
	}
}

// create opens a session and returns its ID and its key.
func (t *sessionTable) create(now time.Time) (id, key string, err error) {
	if id, err = store.NewSecret(secretLength); err != nil {
		return "", "", err
	}
	if key, err = store.NewSecret(secretLength); err != nil {
		return "", "", err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for key, sess := range t.sessions {
		if !now.Before(sess.expires) {
			t.drop(key)
		}
	}
	for len(t.sessions) >= maxSessions {
		var oldest secretKey
		var oldestExpiry time.Time
		for key, sess := range t.sessions {
			if oldestExpiry.IsZero() || sess.expires.Before(oldestExpiry) {
				oldest, oldestExpiry = key, sess.expires
			}
		}
		t.drop(oldest)
	}
	t.sessions[sha256.Sum256([]byte(id))] = &session{
		key:        sha256.Sum256([]byte(key)),
		expires:    now.Add(sessionTTL),
		cookieSent: now,
		ended:      make(chan struct{}),
	}
	return id, key, nil
}

// lookup returns the live session with the ID, dropping it if it expired.
// The caller holds t.mu.
func (t *sessionTable) lookup(id string, now time.Time) *session {
	if id == "" {
		return nil
	}
	hash := secretKey(sha256.Sum256([]byte(id)))
	sess, ok := t.sessions[hash]
	if !ok {
		return nil
	}
	if !now.Before(sess.expires) {
		t.drop(hash)
		return nil
	}
	return sess
}

// exists reports whether id is the ID of a live session. It does not extend
// the session: the cookie alone keeps nothing alive.
func (t *sessionTable) exists(id string, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lookup(id, now) != nil
}

// watch returns a channel that is closed when the session with the ID ends:
// when it is signed out, when it is dropped to make room, and when somebody
// finds it expired. Nothing looks at an idle session, so a watcher that must
// notice the expiry has to ask exists from time to time. If there is no live
// session with the ID, the channel is closed already. Like exists, watch does
// not extend the session.
func (t *sessionTable) watch(id string, now time.Time) <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	if sess := t.lookup(id, now); sess != nil {
		return sess.ended
	}
	ended := make(chan struct{})
	close(ended)
	return ended
}

// touch validates a session ID with its session key and extends the session.
// refresh reports that the cookie should be sent again to move its expiry
// along.
func (t *sessionTable) touch(id, key string, now time.Time) (state sessionState, refresh bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	sess := t.lookup(id, now)
	if sess == nil {
		return sessionNone, false
	}
	presented := sha256.Sum256([]byte(key))
	if key == "" || subtle.ConstantTimeCompare(presented[:], sess.key[:]) != 1 {
		return sessionNoKey, false
	}
	sess.expires = now.Add(sessionTTL)
	if now.Sub(sess.cookieSent) >= sessionRefresh {
		sess.cookieSent = now
		refresh = true
	}
	return sessionValid, refresh
}

// remove closes a session.
func (t *sessionTable) remove(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.drop(sha256.Sum256([]byte(id)))
}

// removeOthers closes every session except keep.
func (t *sessionTable) removeOthers(keep string) {
	keepKey := secretKey(sha256.Sum256([]byte(keep)))
	t.mu.Lock()
	defer t.mu.Unlock()
	for key := range t.sessions {
		if key != keepKey {
			t.drop(key)
		}
	}
}

// removeAll closes every session and returns how many there were.
func (t *sessionTable) removeAll() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(t.sessions)
	for key := range t.sessions {
		t.drop(key)
	}
	return n
}

// linkTable holds the one-time login tokens minted for the CLI.
type linkTable struct {
	mu    sync.Mutex
	links map[secretKey]time.Time // hash of the token -> expiry
}

func newLinkTable() *linkTable {
	return &linkTable{links: map[secretKey]time.Time{}}
}

// mint creates a single-use token.
func (t *linkTable) mint(now time.Time) (token string, expires time.Time, err error) {
	token, err = store.NewSecret(secretLength)
	if err != nil {
		return "", time.Time{}, err
	}
	expires = now.Add(linkTTL)
	t.mu.Lock()
	defer t.mu.Unlock()
	for key, exp := range t.links {
		if !now.Before(exp) {
			delete(t.links, key)
		}
	}
	for len(t.links) >= maxLinks {
		var oldest secretKey
		var oldestExpiry time.Time
		for key, exp := range t.links {
			if oldestExpiry.IsZero() || exp.Before(oldestExpiry) {
				oldest, oldestExpiry = key, exp
			}
		}
		delete(t.links, oldest)
	}
	t.links[sha256.Sum256([]byte(token))] = expires
	return token, expires, nil
}

// consume reports whether token is a valid unused login token, and uses it up.
func (t *linkTable) consume(token string, now time.Time) bool {
	if token == "" {
		return false
	}
	key := secretKey(sha256.Sum256([]byte(token)))
	t.mu.Lock()
	defer t.mu.Unlock()
	expires, ok := t.links[key]
	if !ok {
		return false
	}
	delete(t.links, key)
	return now.Before(expires)
}

// setSessionCookie sends the session cookie.
func (s *server) setSessionCookie(w http.ResponseWriter, r *http.Request, id string) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookieName,
		Value:    id,
		Path:     "/",
		MaxAge:   int(sessionTTL / time.Second),
		HttpOnly: true,
		Secure:   s.requestIsHTTPS(r),
		SameSite: http.SameSiteStrictMode,
	})
}

func (s *server) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.requestIsHTTPS(r),
		SameSite: http.SameSiteStrictMode,
	})
}

// sessionID returns the session ID presented by the request, or "".
func (s *server) sessionID(r *http.Request) string {
	c, err := r.Cookie(s.cookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// hasSessionCookie reports whether the request carries the cookie of a live
// session. That is enough for the static shell of the application, which
// holds no data; it is not an authenticated request.
func (s *server) hasSessionCookie(r *http.Request) bool {
	return s.sessions.exists(s.sessionID(r), s.now())
}

// sessionOf validates the session of a request of the REST API, cookie and
// key, and keeps a valid session alive.
func (s *server) sessionOf(w http.ResponseWriter, r *http.Request) sessionState {
	id := s.sessionID(r)
	state, refresh := s.sessions.touch(id, r.Header.Get(sessionKeyHeader), s.now())
	if state == sessionValid && refresh {
		s.setSessionCookie(w, r, id)
	}
	return state
}

// startSession opens a session for the browser that made the request, sends
// its cookie and returns its key, which the caller hands to the page: in the
// fragment of a redirect or in a response body, never in a URL that reaches a
// server and never in the log.
func (s *server) startSession(w http.ResponseWriter, r *http.Request) (key string, err error) {
	id, key, err := s.sessions.create(s.now())
	if err != nil {
		return "", err
	}
	s.setSessionCookie(w, r, id)
	return key, nil
}

// requireSession guards the REST API of the UI: every endpoint, the event
// stream and the images included, needs the session cookie and the session
// key.
func (s *server) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch s.sessionOf(w, r) {
		case sessionValid:
			next.ServeHTTP(w, r)
		case sessionNoKey:
			writeError(w, http.StatusUnauthorized, "session_key_required",
				"This browser does not hold the key of its tgmcp session. Run \"tgmcp open\" again.")
		default:
			writeError(w, http.StatusUnauthorized, "unauthorized", "Sign in to the tgmcp admin UI: run \"tgmcp open\".")
		}
	})
}
