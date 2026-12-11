package tgcore

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/store"
)

func TestMatchAccount(t *testing.T) {
	work := core.AccountInfo{ID: "abc123", Label: "Work", Username: "Alice", Phone: "15551110000", UserID: 1001}
	home := core.AccountInfo{ID: "def456", Label: "home", Username: "bob", Phone: "15552220000", UserID: 1002, IsDefault: true}
	both := []core.AccountInfo{work, home}

	_, err := matchAccount(nil, "")
	require.ErrorIs(t, err, core.ErrNoAccounts)
	_, err = matchAccount(nil, "work")
	require.ErrorIs(t, err, core.ErrNoAccounts)

	for ref, want := range map[string]int{
		"":                  1, // the default account
		"abc123":            0,
		"ABC123":            0,
		" def456 ":          1,
		"work":              0,
		"HOME":              1,
		"@alice":            0,
		"alice":             0,
		"@BOB":              1,
		"+15551110000":      0,
		"15551110000":       0,
		"+1 (555) 222-0000": 1,
		"1001":              0,
		"1002":              1,
	} {
		got, err := matchAccount(both, ref)
		require.NoError(t, err, ref)
		require.Equal(t, want, got, ref)
	}

	for _, ref := range []string{"nobody", "@work", "+1001", "abc", "0"} {
		_, err := matchAccount(both, ref)
		require.ErrorIs(t, err, core.ErrAccountNotFound, ref)
	}

	// Without a default, the only account is used; several are ambiguous.
	got, err := matchAccount([]core.AccountInfo{work}, "")
	require.NoError(t, err)
	require.Zero(t, got)
	home.IsDefault = false
	_, err = matchAccount([]core.AccountInfo{work, home}, "")
	require.ErrorIs(t, err, core.ErrAmbiguousAccount)

	// The same label twice is ambiguous, but the ID still selects one.
	twin := core.AccountInfo{ID: "ghi789", Label: "work"}
	_, err = matchAccount([]core.AccountInfo{work, twin}, "work")
	require.ErrorIs(t, err, core.ErrAmbiguousAccount)
	got, err = matchAccount([]core.AccountInfo{work, twin}, "ghi789")
	require.NoError(t, err)
	require.Equal(t, 1, got)

	// An ID wins over another account's label that looks the same.
	shadow := core.AccountInfo{ID: "zzz999", Label: "abc123"}
	got, err = matchAccount([]core.AccountInfo{shadow, work}, "abc123")
	require.NoError(t, err)
	require.Equal(t, 1, got)

	// An account without a Telegram identity never matches by empty keys.
	_, err = matchAccount([]core.AccountInfo{{ID: "new001"}}, "0")
	require.ErrorIs(t, err, core.ErrAccountNotFound)
}

func TestRemoveStaleAccountDirs(t *testing.T) {
	paths, err := config.Resolve(t.TempDir())
	require.NoError(t, err)
	mkdir := func(name string) string {
		dir := filepath.Join(paths.AccountsDir(), name)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "session.json"), []byte("{}"), 0o600))
		return dir
	}
	mark := func(dir string) {
		require.NoError(t, os.WriteFile(pendingMarker(dir), nil, 0o600))
	}
	kept := mkdir("kept01")
	keptMarked := mkdir("kept02")
	mark(keptMarked) // a marker left behind must not endanger a stored account
	stale := mkdir("stale1")
	mark(stale)
	orphan := mkdir("orphan")
	foreign := mkdir("Not-An-Account-ID")
	mark(foreign)
	file := filepath.Join(paths.AccountsDir(), "notes1")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))

	records := []store.AccountRecord{{ID: "kept01"}, {ID: "kept02"}}
	require.NoError(t, removeStaleAccountDirs(paths, records, discardLog()))
	require.DirExists(t, kept)
	require.DirExists(t, keptMarked)
	require.NoDirExists(t, stale, "the directory of an abandoned login is removed")
	require.FileExists(t, filepath.Join(orphan, "session.json"),
		"a session without a record and without the pending marker is never deleted: it cannot be recreated")
	require.DirExists(t, foreign, "directories this package did not create are left alone")
	require.FileExists(t, file)

	// A lost or emptied state file must not cost every session.
	require.NoError(t, removeStaleAccountDirs(paths, nil, discardLog()))
	require.FileExists(t, filepath.Join(kept, "session.json"))
	require.FileExists(t, filepath.Join(orphan, "session.json"))

	// A missing accounts directory is not an error.
	require.NoError(t, os.RemoveAll(paths.AccountsDir()))
	require.NoError(t, removeStaleAccountDirs(paths, nil, discardLog()))
}

func TestSubscribeFanOut(t *testing.T) {
	env := newTestEnv(t)
	fast, cancelFast := env.m.Subscribe()
	slow, cancelSlow := env.m.Subscribe()
	defer cancelSlow()

	// Far more notifications than a subscriber buffers: nothing blocks.
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 10 * subscriberBuffer {
			env.m.notify(core.NotifyAccount, "acc")
		}
	}()
	received := 0
	for received < subscriberBuffer {
		select {
		case n := <-fast:
			require.Equal(t, core.Notification{Kind: core.NotifyAccount, AccountID: "acc"}, n)
			received++
		case <-time.After(5 * time.Second):
			t.Fatal("no notification")
		}
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("notify blocked on a slow subscriber")
	}
	require.Len(t, slow, subscriberBuffer, "a slow subscriber keeps a full buffer and loses the rest")

	cancelFast()
	cancelFast() // idempotent
	for range fast {
	}
	env.m.notify(core.NotifyLogin, "acc") // must not panic on the closed channel

	require.NoError(t, env.m.Close())
	for range slow {
	}
	late, cancelLate := env.m.Subscribe()
	_, open := <-late
	require.False(t, open, "a closed manager hands out a closed channel")
	cancelLate()
}

func TestNoCredentials(t *testing.T) {
	env := newTestEnv(t)
	_, err := env.store.UpdateSettings(func(s *store.Settings) error {
		s.APIID, s.APIHash = 0, ""
		return nil
	})
	require.NoError(t, err)
	require.NoError(t, env.store.PutAccount(store.AccountRecord{ID: "acc001", FirstName: "Ann", UserID: 5}))
	env.start()

	infos := env.m.Accounts()
	require.Len(t, infos, 1)
	require.Equal(t, core.StateStopped, infos[0].State)
	require.Contains(t, infos[0].Error, "api_id")
	require.True(t, infos[0].IsDefault)

	acc, err := env.m.Account("")
	require.NoError(t, err)
	require.Equal(t, "acc001", acc.ID())
	require.ErrorIs(t, acc.Ready(), core.ErrNoCredentials)
	require.Nil(t, acc.Self())
	require.Nil(t, acc.Client())

	// The API of a stopped account fails with the reason instead of panicking.
	_, err = acc.API().UsersGetUsers(context.Background(), []tg.InputUserClass{&tg.InputUserSelf{}})
	require.ErrorIs(t, err, core.ErrNoCredentials)
	require.NotNil(t, acc.Peers())
	require.NotNil(t, acc.Sender())
	_, err = acc.ResolvePeer(context.Background(), "me")
	require.ErrorIs(t, err, core.ErrNoCredentials)

	_, err = env.m.LoginBegin(context.Background(), "")
	require.ErrorIs(t, err, core.ErrNoCredentials)
	_, err = env.m.LoginBegin(context.Background(), "acc001")
	require.ErrorIs(t, err, core.ErrNoCredentials)
	require.NoError(t, env.m.Reload(context.Background()))
	require.Zero(t, env.tg.count("users.getUsers"), "no client was started")
}

func TestAccountProperties(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	first := env.signIn("15550000001", testUser(1001, "15550000001"))
	second := env.signIn("15550000002", testUser(1002, "15550000002"))
	events, cancel := env.m.Subscribe()
	defer cancel()

	infos := env.m.Accounts()
	require.Len(t, infos, 2)
	require.Equal(t, first, infos[0].ID, "ordered by creation time")
	require.True(t, infos[0].IsDefault, "the first account is the default")
	require.False(t, infos[1].IsDefault)

	require.NoError(t, env.m.SetDefault(second))
	acc, err := env.m.Account("")
	require.NoError(t, err)
	require.Equal(t, second, acc.ID())
	require.ErrorIs(t, env.m.SetDefault("nope00"), core.ErrAccountNotFound)

	label, readOnly := "  work  ", true
	info, err := env.m.UpdateAccount(first, core.AccountPatch{Label: &label, ReadOnly: &readOnly})
	require.NoError(t, err)
	require.Equal(t, "work", info.Label)
	require.True(t, info.ReadOnly)
	require.Equal(t, "work", info.DisplayName())
	rec, ok := env.store.Account(first)
	require.True(t, ok)
	require.Equal(t, "work", rec.Label)
	require.True(t, rec.ReadOnly)
	require.Equal(t, int64(1001), rec.UserID, "the patch keeps the identity")

	// Nil fields are kept.
	info, err = env.m.UpdateAccount(first, core.AccountPatch{})
	require.NoError(t, err)
	require.Equal(t, "work", info.Label)
	require.True(t, info.ReadOnly)
	_, err = env.m.UpdateAccount("nope00", core.AccountPatch{Label: &label})
	require.ErrorIs(t, err, core.ErrAccountNotFound)

	for ref, want := range map[string]string{"work": first, "@user1002": second, "+15550000001": first, "1002": second} {
		acc, err := env.m.Account(ref)
		require.NoError(t, err, ref)
		require.Equal(t, want, acc.ID(), ref)
	}
	_, err = env.m.Account("unknown")
	require.ErrorIs(t, err, core.ErrAccountNotFound)

	seen := map[string]bool{}
	for len(events) > 0 {
		n := <-events
		require.Equal(t, core.NotifyAccount, n.Kind)
		seen[n.AccountID] = true
	}
	require.True(t, seen[first] && seen[second], "changes notify subscribers")
}

func TestStartConnectsStoredAccounts(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	id := env.signIn("15550000001", testUser(1001, "15550000001"))
	acc, err := env.m.Account(id)
	require.NoError(t, err)
	oldFeed := acc.Events()

	// A leftover of a login that was abandoned when the daemon stopped.
	stale := env.accountDir("stale9")
	require.NoError(t, os.MkdirAll(stale, 0o700))
	require.NoError(t, os.WriteFile(pendingMarker(stale), nil, 0o600))

	env.restart()
	require.NoDirExists(t, stale)
	_, err = oldFeed.Wait(context.Background(), 1<<40)
	require.ErrorIs(t, err, errFeedClosed, "Wait returns when the account stops")

	// Start returns at once; the account connects in the background on the
	// stored session, without a new login.
	eventually(t, "the account to be ready", func() bool { return env.accountState(id) == core.StateReady })
	acc, err = env.m.Account(id)
	require.NoError(t, err)
	require.NoError(t, acc.Ready())
	require.Equal(t, int64(1001), acc.Self().ID)
	require.Equal(t, 1, env.tg.count("auth.signIn"))
	require.Error(t, env.m.Start(context.Background()), "Start twice is a mistake")

	// The session was terminated from another device while tgmcp was down.
	require.NoError(t, env.m.Close())
	env.tg.revoke(1001)
	env.m = env.newManager()
	env.start()
	eventually(t, "the account to need a login", func() bool { return env.accountState(id) == core.StateAuthRequired })
	acc, err = env.m.Account(id)
	require.NoError(t, err)
	require.ErrorIs(t, acc.Ready(), core.ErrNotReady)
	require.Contains(t, acc.Ready().Error(), "sign in again")
	require.NotEmpty(t, acc.Info().Error)
	require.Nil(t, acc.Self())
}

func TestAuthLostWhileRunning(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	id := env.signIn("15550000001", testUser(1001, "15550000001"))
	acc, err := env.m.Account(id)
	require.NoError(t, err)

	env.tg.revoke(1001)
	// The next request reveals the lost authorization.
	_, err = acc.API().UpdatesGetState(testCtx(t))
	require.True(t, tgerr.Is(err, "AUTH_KEY_UNREGISTERED"), "%v", err)
	eventually(t, "the account to need a login", func() bool { return env.accountState(id) == core.StateAuthRequired })
	require.Contains(t, acc.Info().Error, "Sign in again")

	// The account is signed in again on the same ID.
	ctx := testCtx(t)
	st, err := env.m.LoginBegin(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepStart, st.Step, st.Error)
	require.Equal(t, id, st.AccountID)
	require.Equal(t, core.StateAuthRequired, env.accountState(id), "still signed out while the login runs")
	st, err = env.m.LoginSendCode(ctx, id, "+1 555 000 0001")
	require.NoError(t, err)
	st, err = env.m.LoginSubmitCode(ctx, id, "12345")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepDone, st.Step, st.Error)
	require.Equal(t, core.StateReady, env.accountState(id))
	require.Len(t, env.m.Accounts(), 1)
	require.NoError(t, acc.Ready(), "the same Account object is usable again")
}

func TestReloadRestartsClients(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	id := env.signIn("15550000001", testUser(1001, "15550000001"))
	acc, err := env.m.Account(id)
	require.NoError(t, err)
	before := acc.Client()
	feed := acc.Events()

	require.NoError(t, env.m.Reload(context.Background()))
	eventually(t, "the account to reconnect", func() bool { return env.accountState(id) == core.StateReady })
	require.NotSame(t, before, acc.Client(), "a new client was built")
	require.Same(t, feed, acc.Events(), "the event feed survives the restart")

	// An invalid proxy is reported and shown on the accounts.
	env.m.transportHook = nil
	_, err = env.store.UpdateSettings(func(s *store.Settings) error {
		s.Proxy = "http://127.0.0.1:1"
		return nil
	})
	require.NoError(t, err)
	err = env.m.Reload(context.Background())
	require.ErrorContains(t, err, "socks5://")
	require.Equal(t, core.StateError, env.accountState(id))
	require.Contains(t, acc.Info().Error, "proxy")
	require.ErrorIs(t, acc.Ready(), core.ErrNotReady)

	// Fixing the settings brings the account back.
	env.m.transportHook = env.tg.transport
	require.NoError(t, env.m.Reload(context.Background()))
	eventually(t, "the account to reconnect", func() bool { return env.accountState(id) == core.StateReady })
}

func TestRemoveAccount(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	id := env.signIn("15550000001", testUser(1001, "15550000001"))
	other := env.signIn("15550000002", testUser(1002, "15550000002"))
	acc, err := env.m.Account(id)
	require.NoError(t, err)
	downloads := acc.DownloadDir()
	info, err := os.Stat(downloads)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	require.DirExists(t, env.accountDir(id))

	require.ErrorIs(t, env.m.RemoveAccount(context.Background(), "nope00"), core.ErrAccountNotFound)
	require.NoError(t, env.m.RemoveAccount(testCtx(t), id))

	require.Equal(t, 1, env.tg.count("auth.logOut"), "the Telegram session is terminated")
	require.Zero(t, env.tg.authorizedSessions(1001))
	require.NoDirExists(t, env.accountDir(id))
	require.NoDirExists(t, downloads)
	_, ok := env.store.Account(id)
	require.False(t, ok)
	infos := env.m.Accounts()
	require.Len(t, infos, 1)
	require.Equal(t, other, infos[0].ID)
	require.True(t, infos[0].IsDefault, "the remaining account becomes the default")
	_, err = env.m.Account(id)
	require.ErrorIs(t, err, core.ErrAccountNotFound)
	require.ErrorIs(t, acc.Ready(), core.ErrNotReady, "a stale Account object is not usable")
	require.ErrorIs(t, env.m.RemoveAccount(context.Background(), id), core.ErrAccountNotFound)

	// The slot is free again.
	env.signIn("15550000003", testUser(1003, "15550000003"))
	require.Len(t, env.m.Accounts(), 2)
}

func TestEventsAndPeerCache(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	id := env.signIn("15550000001", testUser(1001, "15550000001"))
	acc, err := env.m.Account(id)
	require.NoError(t, err)
	ctx := testCtx(t)

	// "me" needs no request and no cache.
	me, err := acc.ResolvePeer(ctx, "me")
	require.NoError(t, err)
	require.Equal(t, int64(1001), me.ID())

	// Unknown IDs are refused locally with advice, without asking Telegram.
	for _, ref := range []string{"777", "-1001234567890"} {
		_, err := acc.ResolvePeer(ctx, ref)
		require.ErrorContains(t, err, "list_chats", ref)
		_, isRPC := tgerr.As(err)
		require.False(t, isRPC)
	}
	_, err = acc.ResolvePeer(ctx, "@nobody_here")
	require.ErrorContains(t, err, "No user, group or channel has the username @nobody_here")

	// A username is resolved once; then the cache answers, also by ID.
	friend := &tg.User{ID: 777, FirstName: "Friend", AccessHash: 4242}
	friend.SetUsername("Friend_Name")
	friend.SetFlags()
	env.tg.mu.Lock()
	env.tg.resolve["friend_name"] = &tg.ContactsResolvedPeer{Peer: &tg.PeerUser{UserID: 777}, Users: []tg.UserClass{friend}}
	env.tg.mu.Unlock()
	for _, ref := range []string{"@Friend_Name", "https://t.me/friend_name", "friend_name", "777"} {
		p, err := acc.ResolvePeer(ctx, ref)
		require.NoError(t, err, ref)
		require.Equal(t, int64(777), p.ID(), ref)
		input, ok := p.InputPeer().(*tg.InputPeerUser)
		require.True(t, ok)
		require.Equal(t, int64(4242), input.AccessHash, "the access hash comes from the cache")
	}
	require.Equal(t, 2, env.tg.count("contacts.resolveUsername"), "one miss and one hit reached Telegram")

	// Updates pass the updates manager and reach the event feed in order.
	feed := acc.Events()
	_, latest := feed.Since(0, 0)
	env.tg.push(1001, &tg.UpdateNewMessage{
		Message: &tg.Message{ID: 10, PeerID: &tg.PeerUser{UserID: 777}, Message: "hello"},
		Pts:     2, PtsCount: 1,
	})
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	latest, err = feed.Wait(waitCtx, latest)
	require.NoError(t, err)
	events, _ := feed.Since(latest-1, 0)
	require.Len(t, events, 1)
	require.Equal(t, core.EventNewMessage, events[0].Kind)
	msg, ok := events[0].Message.(*tg.Message)
	require.True(t, ok)
	require.Equal(t, "hello", msg.Message)
	require.Equal(t, latest, events[0].Seq)

	env.tg.push(1001, &tg.UpdateDeleteMessages{Messages: []int{10}, Pts: 3, PtsCount: 1})
	latest, err = feed.Wait(waitCtx, latest)
	require.NoError(t, err)
	events, _ = feed.Since(latest-1, 0)
	require.Equal(t, core.EventDeletedMessage, events[0].Kind)
	require.Equal(t, []int{10}, events[0].DeletedIDs)
	require.Zero(t, events[0].ChannelID)

	// The peer cache and the username index are on disk after a restart:
	// the username resolves without contacts.resolveUsername.
	env.restart()
	eventually(t, "the account to be ready", func() bool { return env.accountState(id) == core.StateReady })
	acc, err = env.m.Account(id)
	require.NoError(t, err)
	env.tg.mu.Lock()
	delete(env.tg.resolve, "friend_name")
	env.tg.mu.Unlock()
	rt := acc.(*account).current()
	require.True(t, rt.store.hasAccessHash(peerPrefixUsers, 777))
	id777, ok := rt.store.findUsername("friend_name", time.Now())
	require.True(t, ok)
	require.Equal(t, tdlibUserID(777), id777)
}

func TestEventHandlers(t *testing.T) {
	acc := &account{feed: newFeed(16)}
	rt := &runtime{acc: acc}
	d := tg.NewUpdateDispatcher()
	rt.registerEvents(d)

	message := func(id int) tg.MessageClass { return &tg.Message{ID: id} }
	users := []tg.UserClass{&tg.User{ID: 7}}
	require.NoError(t, d.Handle(context.Background(), &tg.Updates{
		Users: users,
		Updates: []tg.UpdateClass{
			&tg.UpdateNewMessage{Message: message(1)},
			&tg.UpdateNewChannelMessage{Message: message(2)},
			&tg.UpdateEditMessage{Message: message(3)},
			&tg.UpdateEditChannelMessage{Message: message(4)},
			&tg.UpdateDeleteMessages{Messages: []int{5, 6}},
			&tg.UpdateDeleteChannelMessages{ChannelID: 555, Messages: []int{7}},
			&tg.UpdateUserTyping{UserID: 7}, // not a message event
		},
	}))

	events, latest := acc.feed.Since(0, 0)
	require.Equal(t, uint64(6), latest)
	kinds := make([]core.EventKind, len(events))
	for i, e := range events {
		kinds[i] = e.Kind
		require.Contains(t, e.Entities.Users, int64(7), "the entities of the update come along")
	}
	require.Equal(t, []core.EventKind{
		core.EventNewMessage, core.EventNewMessage, core.EventEditedMessage, core.EventEditedMessage,
		core.EventDeletedMessage, core.EventDeletedMessage,
	}, kinds)
	require.Equal(t, 2, events[1].Message.GetID())
	require.Equal(t, 4, events[3].Message.GetID())
	require.Equal(t, []int{5, 6}, events[4].DeletedIDs)
	require.Zero(t, events[4].ChannelID, "Telegram does not tell the chat of deleted private messages")
	require.Equal(t, []int{7}, events[5].DeletedIDs)
	require.Equal(t, int64(555), events[5].ChannelID)
	require.Nil(t, events[5].Message)
}

func TestFloodPolicy(t *testing.T) {
	// A request that is not part of a login waits out a short flood wait and
	// gets a long one back as an error at once.
	calls := 0
	var waits []int
	next := tg.Invoker(invokerFunc(func(context.Context, bin.Encoder, bin.Decoder) error {
		calls++
		if len(waits) == 0 {
			return nil
		}
		wait := waits[0]
		waits = waits[1:]
		return tgerr.New(420, "FLOOD_WAIT_"+strconv.Itoa(wait))
	}))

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
	invoke := floodMiddleware{waiter: waiter}.Handle(next)

	waits = []int{1}
	start := time.Now()
	require.NoError(t, invoke(context.Background(), &tg.HelpGetConfigRequest{}, &tg.Config{}))
	require.Equal(t, 2, calls, "retried after the wait")
	require.GreaterOrEqual(t, time.Since(start), 900*time.Millisecond)

	calls, waits = 0, []int{3600}
	start = time.Now()
	err := invoke(context.Background(), &tg.MessagesGetDialogsRequest{}, &tg.MessagesDialogsBox{})
	wait, ok := tgerr.AsFloodWait(err)
	require.True(t, ok, "the caller learns how long to wait: %v", err)
	require.Equal(t, time.Hour, wait)
	require.Equal(t, 1, calls)
	require.Less(t, time.Since(start), 5*time.Second)

	// Requests of a login are never slept on, not even for a second.
	calls, waits = 0, []int{2}
	start = time.Now()
	err = invoke(withDirect(context.Background()), &tg.AuthSendCodeRequest{}, &tg.AuthSentCodeBox{})
	_, ok = tgerr.AsFloodWait(err)
	require.True(t, ok)
	require.Equal(t, 1, calls)
	require.Less(t, time.Since(start), 500*time.Millisecond)
}

type invokerFunc func(ctx context.Context, input bin.Encoder, output bin.Decoder) error

func (f invokerFunc) Invoke(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
	return f(ctx, input, output)
}
