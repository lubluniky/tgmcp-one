package web

import (
	"net/http"
	"strconv"
	"time"
)

// handleExchange consumes a one-time login link minted for the CLI
// (POST /internal/v1/login-link) and signs the browser in.
func (s *server) handleExchange(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.links.consume(r.URL.Query().Get("token"), s.now()) {
		if s.hasSessionCookie(r) {
			// A stale link in a browser that is signed in anyway.
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		s.rejections.Do(func() { s.log.Warn("login link rejected: invalid, expired or already used") })
		s.serveSignIn(w, noticeBadLink)
		return
	}
	key, err := s.startSession(w, r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.log.Info("admin signed in", "method", "link")
	// The session key travels in the fragment: the browser keeps a fragment
	// to itself, so the key reaches neither this server (and its log) nor a
	// Referer header. The page stores it and removes it from the address bar.
	w.Header().Set("Location", "/#"+sessionKeyFragment+"="+key)
	w.WriteHeader(http.StatusSeeOther)
}

type passwordLoginRequest struct {
	Password string `json:"password"`
}

// sessionKeyResponse is the body of a successful POST /auth/login: the key of
// the new session, for the page to keep.
type sessionKeyResponse struct {
	SessionKey string `json:"session_key"`
}

// allowPasswordAttempt applies the rate limit of password checks, per source
// and before the (deliberately expensive) password hash is computed. It
// answers the request itself when the limit is reached.
func (s *server) allowPasswordAttempt(w http.ResponseWriter, r *http.Request) bool {
	if s.passwords.allow(s.passwordSourceOf(r), s.now()) {
		return true
	}
	// The interval of one source: after it, the limit of the source itself
	// allows an attempt again.
	w.Header().Set("Retry-After", strconv.Itoa(int(passwordAttemptEvery/time.Second)))
	s.rejections.Do(func() { s.log.Warn("password attempt rate limited") })
	writeError(w, http.StatusTooManyRequests, "rate_limited", "Too many password attempts. Wait a little and try again.")
	return false
}

// handlePasswordLogin signs in with the admin password, if one is set.
func (s *server) handlePasswordLogin(w http.ResponseWriter, r *http.Request) {
	var req passwordLoginRequest
	if err := decodeJSON(w, r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if !s.deps.Store.HasAdminPassword() {
		writeError(w, http.StatusForbidden, "password_disabled",
			"No admin password is set. Run \"tgmcp open\" on the machine where tgmcp runs.")
		return
	}
	if !s.allowPasswordAttempt(w, r) {
		return
	}
	if !s.deps.Store.CheckAdminPassword(req.Password) {
		s.log.Warn("password login failed")
		writeError(w, http.StatusUnauthorized, "invalid_password", "The password is wrong.")
		return
	}
	key, err := s.startSession(w, r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.log.Info("admin signed in", "method", "password")
	writeJSON(w, http.StatusOK, sessionKeyResponse{SessionKey: key})
}

// handleLogout signs the browser out: its cookie is cleared, and its session
// is closed if the request proves to hold it, with the cookie and the key. A
// cookie alone, which another server on this host may have seen, cannot end
// the session of the owner.
func (s *server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if s.sessionOf(w, r) == sessionValid {
		s.sessions.remove(s.sessionID(r))
	}
	s.clearSessionCookie(w, r)
	noContent(w)
}

// handleSessionsRevoke signs every browser out, the calling one included:
// what an owner does who suspects that a session is in the wrong hands.
func (s *server) handleSessionsRevoke(w http.ResponseWriter, r *http.Request) {
	n := s.sessions.removeAll()
	s.clearSessionCookie(w, r)
	s.log.Info("all admin sessions signed out", "sessions", n)
	noContent(w)
}
