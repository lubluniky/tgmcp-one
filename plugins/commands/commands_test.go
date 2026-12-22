package commands

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
	"github.com/lubluniky/tgmcp-one/internal/toolkit/toolkittest"
	"github.com/stretchr/testify/require"
)

func fixture(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	cfg, err := load(dir)
	require.NoError(t, err)
	require.Nil(t, cfg)
	b, err := os.ReadFile("../../site/commands.example.json")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "commands.json"), b, 0600))
	s, err := Open(dir, slog.Default())
	require.NoError(t, err)
	s.start = time.Now().Add(-time.Minute)
	s.cfg.Owners = map[string]int64{"main": toolkittest.SelfID}
	return s
}

func TestOwner(t *testing.T) {
	s := fixture(t)
	now := time.Now()
	msg := tg.Message{ID: 1, Out: true, Date: int(now.Unix()), PeerID: &tg.PeerUser{UserID: 10}, FromID: &tg.PeerUser{UserID: toolkittest.SelfID}}
	valid := func(m tg.Message) bool { return eligible(&m, toolkittest.SelfID, tg.Entities{}, s.start, now) }
	require.True(t, valid(msg))
	for _, change := range []func(*tg.Message){
		func(m *tg.Message) { m.Out = false },
		func(m *tg.Message) { m.FromID = &tg.PeerUser{UserID: 10} },
		func(m *tg.Message) { m.SetFwdFrom(tg.MessageFwdHeader{Date: 1}) },
		func(m *tg.Message) { m.FromScheduled = true },
		func(m *tg.Message) { m.Offline = true },
		func(m *tg.Message) { m.EditDate = 1 },
		func(m *tg.Message) { m.ViaBotID = 1 },
		func(m *tg.Message) { m.ViaBusinessBotID = 1 },
		func(m *tg.Message) { m.FromID = &tg.PeerChannel{ChannelID: 10} },
		func(m *tg.Message) { m.Date -= 80 },
		func(m *tg.Message) { m.Post = true },
	} {
		m := msg
		change(&m)
		require.False(t, valid(m))
	}
	require.False(t, s.owner(core.AccountInfo{ID: "main", UserID: 10}))
	require.False(t, s.owner(core.AccountInfo{ID: "main", UserID: toolkittest.SelfID, ReadOnly: true}))
}

func TestProfiles(t *testing.T) {
	s := fixture(t)
	for _, arg := range []string{"-agents 0", "-agents 5", "-look 1s", "-bad", "-model unknown", "-uf -fast"} {
		_, err := s.cfg.parse(".a", arg, time.Now())
		require.Error(t, err)
	}
	r, err := s.cfg.parse(".a", "-model uf -agents 3 -look 5m hello", time.Now())
	require.NoError(t, err)
	require.Equal(t, "uf", r.Profile.Route)
	require.Equal(t, "hello", r.Text)
	require.Equal(t, 3, r.Agents)
	require.NotEmpty(t, r.WatchUntil)
	r, err = s.cfg.parse(".fix", "-- -uf hello", time.Now())
	require.NoError(t, err)
	require.Equal(t, "-uf hello", r.Text)
}

func TestLocalWorkflow(t *testing.T) {
	s := fixture(t)
	e := toolkittest.New(t, s.Register)
	require.Empty(t, e.Tools(toolkit.Principal{TokenID: "remote", Access: core.AccessFull}))
	require.ElementsMatch(t, []string{"claim_command", "update_command"}, e.Tools(toolkittest.LocalPrincipal()))
	e.Seed([]tg.UserClass{&tg.User{ID: 10, AccessHash: 77, FirstName: "Test"}}, nil)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx, e.Manager) }()
	defer func() { stop(); <-done }()
	for i, text := range []string{"inline .a no", " .a no", ".aX no", ".a local", ".a -uf test", ".a -uf test"} {
		id := min(5, i+1)
		m := &tg.Message{PeerID: &tg.PeerUser{UserID: 10}, ID: id, Date: int(time.Now().Unix()), Out: true, Message: text}
		e.Account.Feed().Push(core.Event{Kind: core.EventNewMessage, Message: m, Local: i == 3})
	}
	require.Eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.jobs) == 1 }, time.Second, time.Millisecond)
	var r claimResult
	e.Call("claim_command", nil).Decode(&r)
	require.Nil(t, r.Task)
	e.Call("claim_command", claimArgs{Route: "uf"}).Decode(&r)
	require.NotNil(t, r.Task)
	require.Equal(t, 5, r.Task.Message)
	for _, state := range []string{"progress", "done"} {
		e.Mock.ExpectFunc(func(enc bin.Encoder) {
			req := enc.(*tg.MessagesEditMessageRequest)
			require.Equal(t, 5, req.ID)
			require.Equal(t, state, req.Message)
			require.Equal(t, int64(10), req.Peer.(*tg.InputPeerUser).UserID)
		}).ThenResult(&tg.Updates{})
		var out updateResult
		e.Call("update_command", updateArgs{ID: r.Task.ID, State: state, Text: state}).Decode(&out)
		require.Equal(t, state == "progress", out.Active)
	}
	var empty claimResult
	e.Call("claim_command", claimArgs{Route: "uf"}).Decode(&empty)
	require.Nil(t, empty.Task)
}

func TestCancelScope(t *testing.T) {
	s := fixture(t)
	target := Task{ID: "job", Account: "one", Chat: 1, Topic: 2, Message: 3}
	s.jobs = []*job{{Task: target, expires: time.Now().Add(time.Hour), claimed: true}}
	for _, x := range []Task{{Account: "two", Chat: 1, Topic: 2}, {Account: "one", Chat: 2, Topic: 2}, {Account: "one", Chat: 1, Topic: 1}, {Account: "one", Chat: 1, Topic: 2, Reply: 5}} {
		require.Nil(t, s.cancel(x))
	}
	require.Equal(t, &target, s.cancel(Task{Account: "one", Chat: 1, Topic: 2, Reply: 3}))
	require.Nil(t, s.find("job"))
}

func TestWakeBudgetAndBadInput(t *testing.T) {
	s := fixture(t)
	e := toolkittest.New(t, s.Register)
	s.cfg.Routes["uf"] = true
	now := time.Now()
	s.cfg.Commands[".rewrite"] = s.cfg.Commands[".fix"]
	for _, tc := range []struct{ key, body string }{{".a", "-5 is too cold"}, {".rewrite", ""}} {
		s.handle(t.Context(), e.Account, Task{Account: "main", Message: 1}, tc.key, tc.body, s.cfg.Commands[tc.key])
	}
	require.Empty(t, s.jobs)
	s.handle(t.Context(), e.Account, Task{Account: "main", Message: 2}, ".a", "-uf test", s.cfg.Commands[".a"])
	e.Account.Update(func(i *core.AccountInfo) { i.ReadOnly = true })
	require.Empty(t, s.due(e.Manager, now))
	e.Account.Update(func(i *core.AccountInfo) { i.ReadOnly = false })
	for i := 0; i < 4; i++ {
		require.Len(t, s.due(e.Manager, now)["uf"], 1)
		require.Empty(t, s.due(e.Manager, now))
		now = now.Add(5 * time.Minute)
	}
	require.Empty(t, s.due(e.Manager, now))
}

// Saved Messages: Telegram sends neither the out flag nor from_id.
func TestSavedMessagesWithoutFromID(t *testing.T) {
	now := time.Now()
	msg := func(peer int64) *tg.Message {
		return &tg.Message{ID: 1, Date: int(now.Unix()), PeerID: &tg.PeerUser{UserID: peer}, Message: ".h"}
	}
	start := now.Add(-time.Minute)
	if !eligible(msg(7), 7, tg.Entities{}, start, now) {
		t.Error("own Saved Messages command rejected")
	}
	if eligible(msg(8), 7, tg.Entities{}, start, now) {
		t.Error("incoming message from another user accepted")
	}
	fwd := msg(7)
	fwd.SetFwdFrom(tg.MessageFwdHeader{})
	if eligible(fwd, 7, tg.Entities{}, start, now) {
		t.Error("forward accepted")
	}
}
