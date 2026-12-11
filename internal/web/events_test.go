package web

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

// browser is what a browser holds of its session: the cookie, in the jar of
// its client, and the session key.
type browser struct {
	client *http.Client
	key    string
}

// browser returns the browser the env sends its requests as.
func (e *env) browser() browser { return browser{client: e.client, key: e.key} }

// use makes the env send its requests as b.
func (e *env) use(b browser) { e.client, e.key = b.client, b.key }

// signInAnother signs a new browser in, with a session of its own, and makes
// the env send its requests as that one.
func (e *env) signInAnother() browser {
	e.t.Helper()
	e.client = newEnvClient(e.t)
	e.signIn()
	return e.browser()
}

// expectEnd waits until the server has ended the stream.
func (s *eventStream) expectEnd(t *testing.T, msg string) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case _, open := <-s.lines:
			if !open {
				return
			}
		case <-timeout:
			require.FailNow(t, "the event stream is still open", msg)
		}
	}
}

// expectDelivery proves that the stream is still served: a change of the
// manager arrives on it.
func (e *env) expectDelivery(stream *eventStream) {
	e.t.Helper()
	id := e.mgr.AddAccount(core.AccountInfo{FirstName: "Ada"}, nil).ID()
	stream.expect(e.t, `data: {"kind":"account","account_id":"`+id+`"}`)
}

// expectStreams waits until the server holds n open streams.
func (e *env) expectStreams(n int) {
	e.t.Helper()
	require.Eventually(e.t, func() bool { return int(e.s.streams.Load()) == n }, 5*time.Second, 5*time.Millisecond,
		"want %d open event streams", n)
}

// A stream used to outlive the session it was opened with, unless all
// sessions were signed out at once: after "Sign out" in one browser, whoever
// held its stream went on receiving.
func TestEventStreamEndsOnLogout(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	first := e.browser()
	firstStream := e.openEvents()
	e.signInAnother()
	secondStream := e.openEvents()

	require.Equal(t, http.StatusNoContent, e.request(http.MethodPost, "/auth/logout", nil).StatusCode)
	secondStream.expectEnd(t, "its session was signed out")
	e.expectStreams(1)

	// The stream of the other session is not touched.
	e.use(first)
	e.expectDelivery(firstStream)
	require.Equal(t, http.StatusOK, e.request(http.MethodGet, "/api/v1/state", nil).StatusCode)

	require.Equal(t, http.StatusNoContent, e.request(http.MethodPost, "/auth/logout", nil).StatusCode)
	firstStream.expectEnd(t, "its session was signed out")
	e.expectStreams(0)
}

// Nothing removes a session at the moment it expires, and an idle page sends
// no request that would find it expired: the stream looks itself, every
// keep-alive interval. Looking is not using: an open stream does not keep its
// session alive.
func TestEventStreamEndsWhenItsSessionExpires(t *testing.T) {
	e := newEnv(t)
	e.s.keepAlive = 20 * time.Millisecond
	e.signIn()
	stream := e.openEvents()

	// Half of the lifetime passes. The notification is written after the
	// clock has moved and the keep-alive after the notification, so the
	// stream has looked at its session at the new time.
	e.clock.Advance(sessionTTL / 2)
	e.expectDelivery(stream)
	stream.expect(t, ": keep-alive")

	// The other half, counted from the last request and not from that look.
	e.clock.Advance(sessionTTL / 2)
	stream.expectEnd(t, "its session has expired")
	e.expectStreams(0)
	require.Equal(t, http.StatusUnauthorized, e.request(http.MethodGet, "/api/v1/state", nil).StatusCode)
}

// The oldest session is dropped when the table is full, and its stream with
// it.
func TestEventStreamEndsOnEviction(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	oldestStream := e.openEvents()
	e.clock.Advance(time.Second)
	e.signInAnother()
	stream := e.openEvents()

	// Two sessions are open: this fills the table and asks for one more.
	for range maxSessions - 1 {
		e.clock.Advance(time.Second)
		_, _, err := e.s.sessions.create(e.clock.Now())
		require.NoError(t, err)
	}
	oldestStream.expectEnd(t, "its session was dropped to make room")
	e.expectStreams(1)
	e.expectDelivery(stream)
}

// Setting the admin password signs the other browsers out. Their streams end;
// the one of the browser that set it goes on, like its session.
func TestEventStreamEndsWhenOtherSessionsAreSignedOut(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	otherStream := e.openEvents()
	e.signInAnother()
	stream := e.openEvents()

	require.Equal(t, http.StatusNoContent, e.request(http.MethodPut, "/api/v1/settings/password",
		map[string]any{"password": "correct horse battery"}).StatusCode)
	otherStream.expectEnd(t, "its session was signed out")
	e.expectStreams(1)
	e.expectDelivery(stream)

	// "Sign out all sessions" ends this one too.
	require.Equal(t, http.StatusNoContent, e.request(http.MethodDelete, "/api/v1/sessions", nil).StatusCode)
	stream.expectEnd(t, "all sessions were signed out")
	e.expectStreams(0)
}

// The signal the streams watch: open exactly as long as the session is in the
// table, whichever way it leaves.
func TestSessionWatch(t *testing.T) {
	now := time.Now()
	ended := func(ch <-chan struct{}) bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
	table := newSessionTable()
	create := func() (id, key string) {
		id, key, err := table.create(now)
		require.NoError(t, err)
		return id, key
	}

	// No session, no stream.
	require.True(t, ended(table.watch("", now)))
	require.True(t, ended(table.watch("no such session", now)))

	id, _ := create()
	other, _ := create()
	watched, otherWatched := table.watch(id, now), table.watch(other, now)
	require.False(t, ended(watched))
	table.remove(id)
	require.True(t, ended(watched), "removed")
	require.True(t, ended(table.watch(id, now)))
	require.False(t, ended(otherWatched), "the signal of another session")
	// Removing what is gone, or what never was, is harmless.
	table.remove(id)
	table.remove("no such session")

	// Watching does not extend the session, and the signal comes when the
	// expiry is found: here by exists, as the stream does it.
	id, key := create()
	watched = table.watch(id, now)
	now = now.Add(sessionTTL - time.Second)
	require.False(t, ended(table.watch(id, now)))
	require.False(t, ended(watched))
	now = now.Add(time.Second)
	require.False(t, ended(watched), "nobody has looked yet")
	require.False(t, table.exists(id, now))
	require.True(t, ended(watched), "expired")
	state, _ := table.touch(id, key, now)
	require.Equal(t, sessionNone, state)

	// A new session sweeps the expired ones out.
	id, _ = create()
	watched = table.watch(id, now)
	now = now.Add(sessionTTL)
	kept, _ := create()
	require.True(t, ended(watched), "expired, found when a session was created")

	// Signing the others out, then all.
	gone, _ := create()
	keptWatched, goneWatched := table.watch(kept, now), table.watch(gone, now)
	table.removeOthers(kept)
	require.True(t, ended(goneWatched))
	require.False(t, ended(keptWatched))
	require.Equal(t, 1, table.removeAll())
	require.True(t, ended(keptWatched))
}
