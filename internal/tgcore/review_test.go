package tgcore

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/store"
)

// A session file that cannot be read (permissions, too many open files, an
// I/O error) says nothing about the session in it: the account must not be
// reported as signed out, because a login deletes the session file.
func TestUnreadableSessionIsNotSignedOut(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	id := env.signIn("15550000001", testUser(1001, "15550000001"))
	require.NoError(t, env.m.Close())

	// Reading a directory fails like a file that is temporarily unreadable.
	session := env.paths.SessionFile(id)
	backup := session + ".bak"
	require.NoError(t, os.Rename(session, backup))
	require.NoError(t, os.Mkdir(session, 0o700))

	env.m = env.newManager()
	env.start()
	acc, err := env.m.Account(id)
	require.NoError(t, err)
	info := acc.Info()
	require.Equal(t, core.StateError, info.State, info.Error)
	require.NotEmpty(t, info.Error)
	require.ErrorIs(t, acc.Ready(), core.ErrNotReady)

	// A login would start from a clean session: it is refused.
	_, err = env.m.LoginBegin(testCtx(t), id)
	require.ErrorIs(t, err, core.ErrLoginState)
	_, err = os.Stat(backup)
	require.NoError(t, err)

	// Once the file can be read again, the account comes back by itself with
	// the session it had.
	require.NoError(t, os.Remove(session))
	require.NoError(t, os.Rename(backup, session))
	eventually(t, "the account to recover", func() bool { return env.accountState(id) == core.StateReady })
	require.Equal(t, 1, env.tg.authorizedSessions(1001))
	require.Zero(t, env.tg.count("auth.logOut"))
}

// A session written by a newer version is not damaged either.
func TestSessionUsable(t *testing.T) {
	dir := t.TempDir()
	f := &sessionFile{path: dir + "/session.json"}
	ctx := context.Background()

	require.NoError(t, f.usable(ctx), "no session yet")

	require.NoError(t, os.WriteFile(f.path, []byte(`{"Version":1,"Data":{}}`), 0o600))
	require.NoError(t, f.usable(ctx))

	require.NoError(t, os.WriteFile(f.path, []byte(`{"Version":1,"Da`), 0o600))
	err := f.usable(ctx)
	require.Error(t, err)
	require.NotErrorIs(t, err, errSessionUnreadable, "a truncated file is damaged")

	require.NoError(t, os.WriteFile(f.path, []byte(`{"Version":99,"Data":{}}`), 0o600))
	require.ErrorIs(t, f.usable(ctx), errSessionUnreadable)

	require.NoError(t, os.Remove(f.path))
	require.NoError(t, os.Mkdir(f.path, 0o700))
	require.ErrorIs(t, f.usable(ctx), errSessionUnreadable)
}

// scriptedUpdates plays the updates API of an account whose only event is
// one message with pts 2.
type scriptedUpdates struct {
	mu          sync.Mutex
	differences int
	message     tg.MessageClass
}

func (s *scriptedUpdates) state() tg.UpdatesState {
	return tg.UpdatesState{Pts: 2, Qts: 1, Date: int(time.Now().Unix()), Seq: 1}
}

func (s *scriptedUpdates) UpdatesGetState(context.Context) (*tg.UpdatesState, error) {
	st := s.state()
	return &st, nil
}

func (s *scriptedUpdates) UpdatesGetDifference(
	_ context.Context, req *tg.UpdatesGetDifferenceRequest,
) (tg.UpdatesDifferenceClass, error) {
	s.mu.Lock()
	s.differences++
	s.mu.Unlock()
	if req.Pts >= 2 {
		return &tg.UpdatesDifferenceEmpty{Date: int(time.Now().Unix()), Seq: 1}, nil
	}
	return &tg.UpdatesDifference{NewMessages: []tg.MessageClass{s.message}, State: s.state()}, nil
}

func (s *scriptedUpdates) UpdatesGetChannelDifference(
	context.Context, *tg.UpdatesGetChannelDifferenceRequest,
) (tg.UpdatesChannelDifferenceClass, error) {
	return nil, errors.New("not scripted")
}

func (s *scriptedUpdates) asked() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.differences
}

// Telegram pushes updates as soon as a client is connected, before the
// updates manager has loaded the stored state and asked for the difference.
// Such an update is part of that difference too: it must reach the event
// feed once, not twice.
func TestUpdateBeforeUpdatesManagerIsDeliveredOnce(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	id := env.signIn("15550000001", testUser(1001, "15550000001"))
	acc, err := env.m.Account(id)
	require.NoError(t, err)
	a := acc.(*account)
	eventually(t, "the updates state to be stored", func() bool {
		rt := a.current()
		if rt == nil {
			return false
		}
		_, found, _ := (&stateStore{kv: rt.store.kv}).GetState(context.Background(), 1001)
		return found
	})

	// A new client generation, as after a restart: the state (pts 1) is
	// stored, the updates manager is not running yet.
	cfg, ok := env.m.netConfig()
	require.True(t, ok)
	tr, err := env.m.transportFor(cfg)
	require.NoError(t, err)
	a.life.Lock()
	a.stopLocked()
	rt := newRuntime(a, cfg, tr, a.kv, false)
	a.life.Unlock()

	message := &tg.Message{ID: 10, PeerID: &tg.PeerUser{UserID: 777}, Message: "hello"}
	ctx := testCtx(t)
	require.NoError(t, rt.handleUpdates(ctx, &tg.Updates{
		Updates: []tg.UpdateClass{&tg.UpdateNewMessage{Message: message, Pts: 2, PtsCount: 1}},
		Date:    int(time.Now().Unix()),
	}))

	api := &scriptedUpdates{message: message}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = rt.gaps.Run(runCtx, api, 1001, updates.AuthOptions{})
	}()
	defer func() {
		cancel()
		<-done
	}()

	feed := acc.Events()
	eventually(t, "the message to arrive", func() bool {
		_, latest := feed.Since(0, 0)
		return latest > 0 && api.asked() > 0
	})
	// Give a duplicate the time to show up.
	time.Sleep(300 * time.Millisecond)
	events, _ := feed.Since(0, 0)
	require.Len(t, events, 1, "the message was delivered %d times", len(events))
	require.Equal(t, core.EventNewMessage, events[0].Kind)
	require.Equal(t, 10, events[0].Message.GetID())
}

// The QR login is signaled by an update that arrives before the account is
// signed in, i.e. before the updates manager runs: it must not wait for it.
func TestLoginTokenUpdateBypassesUpdatesManager(t *testing.T) {
	require.True(t, hasLoginToken(&tg.UpdateShort{Update: &tg.UpdateLoginToken{}}))
	require.True(t, hasLoginToken(&tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateLoginToken{}}}))
	require.True(t, hasLoginToken(&tg.UpdatesCombined{Updates: []tg.UpdateClass{&tg.UpdateLoginToken{}}}))
	require.False(t, hasLoginToken(&tg.UpdateShort{Update: &tg.UpdateUserTyping{}}))
	require.False(t, hasLoginToken(&tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateNewMessage{}}}))
	require.False(t, hasLoginToken(&tg.UpdatesTooLong{}))
}

// A flood wait that is too long to sleep on is returned to the caller. Until
// it is over the method must not be sent to Telegram again, however often
// the caller retries: repeating a request during its flood wait is what gets
// accounts limited.
func TestLongFloodWaitIsNotSentAgain(t *testing.T) {
	var (
		mu    sync.Mutex
		calls = map[uint32]int{}
	)
	next := tg.Invoker(invokerFunc(func(_ context.Context, input bin.Encoder, _ bin.Decoder) error {
		id := input.(interface{ TypeID() uint32 }).TypeID()
		mu.Lock()
		calls[id]++
		mu.Unlock()
		if id == tg.MessagesGetDialogsRequestTypeID {
			return tgerr.New(420, "FLOOD_WAIT_3600")
		}
		return nil
	}))
	sent := func(id uint32) int {
		mu.Lock()
		defer mu.Unlock()
		return calls[id]
	}

	waiter := newFloodWaiter()
	ctx, cancel := context.WithCancel(context.Background())
	running := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = waiter.Run(ctx, func(ctx context.Context) error {
			close(running)
			<-ctx.Done()
			return nil
		})
	}()
	<-running
	defer func() {
		cancel()
		<-done
	}()

	now := time.Now()
	gate := newFloodGate()
	gate.now = func() time.Time { return now }
	invoke := floodMiddleware{waiter: waiter, gate: gate}.Handle(next)
	dialogs := func(ctx context.Context) error {
		return invoke(ctx, &tg.MessagesGetDialogsRequest{}, &tg.MessagesDialogsBox{})
	}

	err := dialogs(context.Background())
	wait, ok := tgerr.AsFloodWait(err)
	require.True(t, ok, "%v", err)
	require.Equal(t, time.Hour, wait)
	require.Equal(t, 1, sent(tg.MessagesGetDialogsRequestTypeID))

	// Retries are answered locally with the time that is left.
	now = now.Add(10 * time.Minute)
	for range 3 {
		err = dialogs(context.Background())
		wait, ok = tgerr.AsFloodWait(err)
		require.True(t, ok, "%v", err)
		require.Equal(t, 50*time.Minute, wait)
	}
	require.Equal(t, 1, sent(tg.MessagesGetDialogsRequestTypeID), "the method was sent again during its flood wait")

	// Also inside an invokeWith* wrapper.
	err = invoke(context.Background(), &tg.InvokeWithoutUpdatesRequest{Query: &tg.MessagesGetDialogsRequest{}}, &tg.MessagesDialogsBox{})
	_, ok = tgerr.AsFloodWait(err)
	require.True(t, ok, "%v", err)
	require.Equal(t, 1, sent(tg.MessagesGetDialogsRequestTypeID))

	// Other methods are not affected.
	require.NoError(t, invoke(context.Background(), &tg.HelpGetConfigRequest{}, &tg.Config{}))
	require.Equal(t, 1, sent(tg.HelpGetConfigRequestTypeID))

	// A login request is the user's own, explicit retry: it is not held back.
	err = invoke(withDirect(context.Background()), &tg.MessagesGetDialogsRequest{}, &tg.MessagesDialogsBox{})
	_, ok = tgerr.AsFloodWait(err)
	require.True(t, ok)
	require.Equal(t, 2, sent(tg.MessagesGetDialogsRequestTypeID))

	// After the wait the method is sent again.
	now = now.Add(51 * time.Minute)
	_ = dialogs(context.Background())
	require.Equal(t, 3, sent(tg.MessagesGetDialogsRequestTypeID))
}

// Requests are answered out of order. gotd reports the AUTH_KEY_UNREGISTERED
// answer to a request that was sent just before a login completed as a lost
// authorization when it handles it after the answer of the login, which
// happens when a QR login moves to another data center. The session must
// only be given up when Telegram confirms it.
func TestUnconfirmedAuthorizationErrorKeepsTheSession(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	id := env.signIn("15550000001", testUser(1001, "15550000001"))
	acc, err := env.m.Account(id)
	require.NoError(t, err)
	a := acc.(*account)
	rt := a.current()
	require.NotNil(t, rt)
	ctx := testCtx(t)
	stale := tgerr.New(401, "AUTH_KEY_UNREGISTERED")

	// The session is fine on the server: both reports of gotd are ignored
	// and the client keeps running.
	require.NoError(t, a.onAuthLost(ctx, rt, stale))
	require.NoError(t, a.onSelfError(ctx, rt, stale))
	require.False(t, a.markSignedOut(rt, "late answer of a login request", true),
		"an answer from before the login must not sign out the account after it")
	require.Equal(t, core.StateReady, acc.Info().State)
	require.NoError(t, acc.Ready())
	require.NotNil(t, acc.Self())
	select {
	case <-rt.done:
		t.Fatal("the client was stopped")
	default:
	}

	// The session was terminated: Telegram confirms, the account is signed
	// out and the client is told to stop. The session file stays until the
	// user signs in again.
	env.tg.revoke(1001)
	require.Error(t, a.onAuthLost(ctx, rt, stale))
	info := acc.Info()
	require.Equal(t, core.StateAuthRequired, info.State)
	require.NotEmpty(t, info.Error)
	require.FileExists(t, env.paths.SessionFile(id))
}

// https://core.telegram.org/api/links: t.me/+<phone_number> and
// tg://resolve?phone=<phone_number> link to a user by phone number, while
// t.me/+<hash> is an invite link; the web clients live under /a, /k and /z.
func TestParsePeerRefLinksFromDocs(t *testing.T) {
	for ref, phone := range map[string]string{
		"https://t.me/+15551234567":            "15551234567",
		"t.me/+15551234567?text=hi":            "15551234567",
		"tg://resolve?phone=15551234567":       "15551234567",
		"tg://resolve?phone=%2B15551234567":    "15551234567",
		"tg:resolve?phone=15551234567&profile": "15551234567",
	} {
		got, err := parsePeerRef(ref)
		require.NoError(t, err, ref)
		require.Equal(t, peerRef{kind: refPhone, phone: phone}, got, ref)
	}
	for _, ref := range []string{
		"https://t.me/+AbCdEf0123456789", // an invite link
		"https://t.me/+1234",             // too short for a phone number
		"https://t.me/joinchat/AbCdEf0123456789",
	} {
		_, err := parsePeerRef(ref)
		require.ErrorContains(t, err, "invite link", ref)
	}
	for _, ref := range []string{
		"https://t.me/a/#-1001234567890", "https://t.me/k/", "https://t.me/z/#777",
		"https://t.me/auth?token=x", "https://t.me/call/abc", "https://t.me/nft/slug-1",
		"https://t.me/addstyle/x", "https://t.me/auction/x", "https://t.me/web",
		"tg://resolve?phone=12",
	} {
		_, err := parsePeerRef(ref)
		require.ErrorContains(t, err, "does not point to a chat", ref)
	}
	got, err := parsePeerRef("tg://resolve?domain=Telegram&phone=15551234567")
	require.NoError(t, err)
	require.Equal(t, peerRef{kind: refUsername, username: "telegram"}, got)
}

// Servers that do not know the key of a session make gotd create a new key
// over the stored session. A session of the production servers must
// therefore not be connected to the test servers when test_dc is switched
// (and the other way round): that would destroy it.
func TestSessionOfOtherServersIsNotConnected(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	id := env.signIn("15550000001", testUser(1001, "15550000001"))
	require.NoError(t, env.m.Close())
	session := env.paths.SessionFile(id)
	before, err := os.ReadFile(session)
	require.NoError(t, err)

	setTestDC := func(on bool) {
		_, err := env.store.UpdateSettings(func(s *store.Settings) error {
			s.TestDC = on
			return nil
		})
		require.NoError(t, err)
	}
	setTestDC(true)
	env.m = env.newManager()
	env.start()
	acc, err := env.m.Account(id)
	require.NoError(t, err)
	info := acc.Info()
	require.Equal(t, core.StateError, info.State, info.Error)
	require.Contains(t, info.Error, "test_dc")
	_, err = env.m.LoginBegin(testCtx(t), id)
	require.ErrorIs(t, err, core.ErrLoginState, "a login would delete the session")
	after, err := os.ReadFile(session)
	require.NoError(t, err)
	require.Equal(t, before, after, "the session was touched")

	// With the setting back the account returns with its session.
	setTestDC(false)
	require.NoError(t, env.m.Reload(testCtx(t)))
	eventually(t, "the account to be ready", func() bool { return env.accountState(id) == core.StateReady })
	require.Equal(t, 1, env.tg.authorizedSessions(1001))
}
