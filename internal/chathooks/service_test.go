package chathooks

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/store"
)

type hookEnv struct {
	*serviceEnv
	hook   store.ChatHook
	bodies chan string
	status atomic.Int32
}

// newHookEnv runs a service with a hook on the chat with Alice. The hook is
// put into the store directly: Set accepts only addresses of T3.
func newHookEnv(t *testing.T, mods ...func(*store.ChatHook)) *hookEnv {
	t.Helper()
	h := &hookEnv{serviceEnv: newServiceEnv(t), bodies: make(chan string, 100)}
	hook := store.ChatHook{AccountID: "main", ChatID: aliceID, MinIntervalSeconds: 30, CreatedAt: testStart}
	for _, mod := range mods {
		mod(&hook)
	}
	h.serve(t, hook)
	h.run()
	return h
}

// serve starts the server that receives the calls and stores the hook.
func (h *hookEnv) serve(t *testing.T, hook store.ChatHook) {
	t.Helper()
	h.status.Store(http.StatusOK)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.WriteHeader(int(h.status.Load()))
		h.bodies <- string(body)
	}))
	t.Cleanup(server.Close)
	hook.WebhookURL = server.URL + "/s3cr3t"
	var err error
	h.hook, err = h.store.PutChatHook(hook)
	require.NoError(t, err)
}

func (h *hookEnv) incoming(peer tg.PeerClass, mods ...func(*tg.Message)) {
	h.t.Helper()
	msg := h.message(peer, "secret text", append([]func(*tg.Message){func(m *tg.Message) {
		m.SetOut(false)
		m.SetFromID(alicePeer)
	}}, mods...)...)
	h.push(newMessage(msg))
}

// push gives the service an event and waits until it was looked at.
func (h *hookEnv) push(ev core.Event) {
	h.t.Helper()
	h.svc.fire(h.acc, ev)
}

func (h *hookEnv) expect(what string) {
	h.t.Helper()
	select {
	case body := <-h.bodies:
		assert.Equal(h.t, `{"event":"tgmcp_chat_hook","hook_id":"`+h.hook.ID+`"}`, body)
	case <-time.After(10 * time.Second):
		h.t.Fatalf("no call: %s", what)
	}
}

func (h *hookEnv) none(what string) {
	h.t.Helper()
	select {
	case <-h.bodies:
		h.t.Fatalf("unexpected call: %s", what)
	case <-time.After(50 * time.Millisecond):
	}
}

// TestHookThrottle: the first message calls at once, those that follow are
// gathered into one call after the interval, and then there is silence.
func TestHookThrottle(t *testing.T) {
	h := newHookEnv(t)
	h.incoming(alicePeer)
	h.expect("for the first message")
	h.incoming(alicePeer)
	h.incoming(alicePeer)
	h.none("within the interval")
	h.clock.BlockUntil(t, 1)
	h.clock.Advance(30 * time.Second)
	h.expect("for the gathered messages")
	h.clock.Advance(time.Hour)
	h.none("nothing new arrived")

	view := h.svc.Hooks(func(string) bool { return true })
	require.Len(t, view, 1)
	assert.Equal(t, 103, view[0].LastMessageID)
	assert.Empty(t, view[0].LastError)
}

// TestHookThroughTheFeed: events reach the hooks by way of the watcher.
func TestHookThroughTheFeed(t *testing.T) {
	h := newHookEnv(t)
	msg := h.message(alicePeer, "hi", func(m *tg.Message) { m.SetOut(false) })
	h.acc.Feed().Push(newMessage(msg))
	h.expect("for a message of the feed")
}

func TestHookIgnores(t *testing.T) {
	h := newHookEnv(t)
	h.incoming(superPeer)
	h.incoming(alicePeer, func(m *tg.Message) { m.Date = int(testStart.Add(-time.Minute).Unix()) })
	h.push(newMessage(h.message(alicePeer, "written by the owner")))
	edit := newMessage(h.message(alicePeer, "edited", func(m *tg.Message) { m.SetOut(false) }))
	edit.Kind = core.EventEditedMessage
	h.push(edit)
	h.push(newMessage(&tg.MessageService{ID: 900, PeerID: alicePeer}))
	h.none("other chat, old, own, edited and service messages")
}

// TestHookIncludeOwn: with include_own the owner's messages count, those of
// this daemon still do not.
func TestHookIncludeOwn(t *testing.T) {
	h := newHookEnv(t, func(hook *store.ChatHook) { hook.IncludeOwn = true })
	local := newMessage(h.message(alicePeer, "an answer of the agent"))
	local.Local = true
	h.push(local)
	h.none("the daemon sent it")
	h.push(newMessage(h.message(alicePeer, "written by the owner")))
	h.expect("the owner wrote it")
}

// TestHookFailures: a failed call is repeated, less and less often and not
// forever; a webhook that does not exist is not called again until the next
// message.
func TestHookFailures(t *testing.T) {
	h := newHookEnv(t)
	h.status.Store(http.StatusInternalServerError)
	h.incoming(alicePeer)
	h.expect("first attempt")
	for i := 1; i < maxAttempts; i++ {
		h.clock.BlockUntil(t, 1)
		h.clock.Advance(lastRetryDelay)
		h.expect("another attempt")
	}
	lastError := func() string { return h.svc.Hooks(func(string) bool { return true })[0].LastError }
	eventually(t, "the error", func() bool { return lastError() != "" })
	assert.Contains(t, lastError(), "500")
	h.clock.Advance(time.Hour)
	h.none("given up")

	h.status.Store(http.StatusNotFound)
	h.incoming(alicePeer)
	h.expect("a new message starts again")
	eventually(t, "the 404", func() bool { return lastError() == "the webhook answered with status 404" })
	h.clock.Advance(time.Hour)
	h.none("gone")

	h.status.Store(http.StatusOK)
	h.incoming(alicePeer)
	h.expect("it is back")
	eventually(t, "the error to go away", func() bool { return lastError() == "" })
	assert.NotContains(t, h.logs.String(), "s3cr3t")
	assert.NotContains(t, h.logs.String(), "secret text")
}

func TestHookRemoved(t *testing.T) {
	h := newHookEnv(t)
	h.incoming(alicePeer)
	h.expect("while it is set")
	h.incoming(alicePeer)
	shared, err := h.svc.Remove(h.hook.ID)
	require.NoError(t, err)
	assert.Zero(t, shared)
	h.clock.Advance(time.Hour)
	h.none("a call that was pending goes with the hook")
	h.incoming(alicePeer)
	h.none("it was removed")
	_, err = h.svc.Remove(h.hook.ID)
	assert.ErrorIs(t, err, store.ErrNotFound)
}

// TestHookGap: when Telegram skipped updates, the hooks of the chats they may
// belong to fire, as nobody knows whether a message was among them.
func TestHookGap(t *testing.T) {
	gap := func(channel int64, at time.Time) core.Event {
		return core.Event{Kind: core.EventGap, ChannelID: channel, Time: at}
	}
	private := newHookEnv(t)
	private.push(gap(superID, testStart.Add(time.Minute)))
	private.push(gap(0, testStart.Add(-time.Minute)))
	private.none("another chat, and before the hook was set")
	private.push(gap(0, testStart.Add(time.Minute)))
	private.expect("the updates of private chats and basic groups")

	channel := newHookEnv(t, func(hook *store.ChatHook) { hook.ChatID = superChatID })
	channel.push(gap(0, testStart.Add(time.Minute)))
	channel.none("private chats")
	channel.push(gap(superID, testStart.Add(time.Minute)))
	channel.expect("the updates of the supergroup")
}

// TestHookEvictedEvents: when the feed dropped events before the watcher read
// them, nobody knows their chats, and every hook of the account fires.
func TestHookEvictedEvents(t *testing.T) {
	e := newServiceEnv(t)
	h := &hookEnv{serviceEnv: e, bodies: make(chan string, 100)}
	h.serve(t, store.ChatHook{AccountID: "main", ChatID: aliceID, MinIntervalSeconds: 30, CreatedAt: testStart})
	h.acc.Feed().Push(newMessage(h.message(alicePeer, "lost", func(m *tg.Message) { m.SetOut(false) })))
	for range 5000 {
		h.acc.Feed().Push(newMessage(h.message(superPeer, "another chat", func(m *tg.Message) { m.SetOut(false) })))
	}
	events, _ := h.acc.Feed().Since(0, 1)
	require.Greater(t, events[0].Seq, uint64(1), "the first event is gone")
	h.run()
	h.expect("events are missing")
	h.clock.Advance(time.Hour)
	h.none("only once")
}

// TestHookSurvivesARestart: a call that did not get through before the daemon
// ended is made by the next one, and only once.
func TestHookSurvivesARestart(t *testing.T) {
	h := newHookEnv(t)
	h.status.Store(http.StatusInternalServerError)
	h.incoming(alicePeer)
	h.expect("the attempt that fails")
	pending := func() bool { return h.store.ChatHooks()[0].Pending }
	eventually(t, "the failure", func() bool { return h.svc.Hooks(func(string) bool { return true })[0].LastError != "" })
	require.True(t, pending())

	h.status.Store(http.StatusOK)
	h.svc = h.next(t)
	h.run()
	h.expect("the next daemon makes it")
	eventually(t, "the call to be done", func() bool { return !pending() })
	h.svc = h.next(t)
	h.run()
	h.none("nothing is due")
}

// next is the service of the daemon that follows, on the same store.
func (h *hookEnv) next(t *testing.T) *Service {
	t.Helper()
	svc, err := New(Options{Manager: h.svc.manager, Store: h.store, Clock: h.clock, Logger: h.svc.log})
	require.NoError(t, err)
	return svc
}
