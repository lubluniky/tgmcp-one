package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// maxEventStreams bounds the number of open event streams, each of which
// holds a subscription of the manager.
const maxEventStreams = 32

// handleEvents streams change notifications of the manager as Server-Sent
// Events. A notification only says what changed ("account" or "login" and the
// account ID): the UI re-reads the state. Notifications may be lost, so the UI
// also re-reads after reconnecting.
//
// The stream starts with a comment, once the subscription is active, and
// carries a comment every keep-alive interval. It ends when the browser goes
// away, when the manager closes, and when the session it was opened with
// ends: at once when that session is signed out, alone or with others, or is
// dropped to make room for a new one, and within a keep-alive interval when
// it expires.
func (s *server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if s.streams.Add(1) > maxEventStreams {
		s.streams.Add(-1)
		writeError(w, http.StatusServiceUnavailable, "too_many_streams", "Too many open tgmcp tabs. Close some of them.")
		return
	}
	defer s.streams.Add(-1)

	rc := http.NewResponseController(w)
	// The stream lives as long as the page: no write deadline.
	_ = rc.SetWriteDeadline(time.Time{})

	events, cancel := s.deps.Manager.Subscribe()
	defer cancel()
	// The session was checked when the stream was opened, and the stream is
	// good for as long as that session is: after it the page has to come back
	// with a session that exists. The stream itself does not extend the
	// session, only requests do.
	sessionID := s.sessionID(r)
	ended := s.sessions.watch(sessionID, s.now())

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	// Ask nginx-style reverse proxies not to buffer the stream.
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	send := func(format string, args ...any) bool {
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !send("retry: 3000\n: connected\n\n") {
		return
	}

	keepAlive := time.NewTicker(s.keepAlive)
	defer keepAlive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ended:
			return
		case n, ok := <-events:
			if !ok {
				// The manager is closing.
				return
			}
			data, err := json.Marshal(n)
			if err != nil {
				continue
			}
			if !send("data: %s\n\n", data) {
				return
			}
		case <-keepAlive.C:
			// Nothing removes an expired session until somebody looks it up,
			// and on an idle page nobody else does.
			if !s.sessions.exists(sessionID, s.now()) {
				return
			}
			if !send(": keep-alive\n\n") {
				return
			}
		}
	}
}
