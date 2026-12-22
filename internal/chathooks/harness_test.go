package chathooks

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/chathooks/clock"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/core/coretest"
	"github.com/lubluniky/tgmcp-one/internal/store"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
	"github.com/lubluniky/tgmcp-one/internal/toolkit/toolkittest"
)

// The peers the tests know.
const (
	selfID  = toolkittest.SelfID
	aliceID = int64(10)
	superID = int64(30)

	aliceHash = int64(1010)
	superHash = int64(3030)

	superChatID = int64(-1000000000030)
)

var (
	alicePeer = &tg.PeerUser{UserID: aliceID}
	superPeer = &tg.PeerChannel{ChannelID: superID}

	// testStart is what the fake clock shows when a test begins.
	testStart = time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
)

type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newService(t *testing.T, mgr core.Manager) (*Service, *store.Store, *clock.Fake, *logBuffer) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.json"))
	require.NoError(t, err)
	require.NoError(t, st.PutAccount(store.AccountRecord{ID: "main"}))
	clk, logs := clock.NewFake(testStart), &logBuffer{}
	svc, err := New(Options{Manager: mgr, Store: st, Clock: clk,
		Logger: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	require.NoError(t, err)
	return svc, st, clk, logs
}

// serviceEnv is a service over a fake account manager with one account
// ("main"), a store in a temporary directory and a clock that only the test
// moves.
type serviceEnv struct {
	t     *testing.T
	svc   *Service
	acc   *coretest.Account
	store *store.Store
	clock *clock.Fake
	logs  *logBuffer
	msgID int
}

func newServiceEnv(t *testing.T) *serviceEnv {
	t.Helper()
	mgr := coretest.NewManager()
	e := &serviceEnv{t: t, msgID: 100}
	e.acc = mgr.AddAccount(core.AccountInfo{ID: "main", UserID: selfID, FirstName: "Me"}, nil)
	e.svc, e.store, e.clock, e.logs = newService(t, mgr)
	return e
}

// run starts the service; it stops when the test ends.
func (e *serviceEnv) run() {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.svc.Run(ctx)
	}()
	e.t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			e.t.Error("the service did not stop")
		}
	})
}

// message builds a message of the account in the shape the updates manager
// gives the short updates of private chats and basic groups: outgoing, sent
// just now, from the account's own user, with no users or chats beside it.
func (e *serviceEnv) message(peer tg.PeerClass, text string, mods ...func(*tg.Message)) *tg.Message {
	e.msgID++
	m := &tg.Message{ID: e.msgID, PeerID: peer, Message: text, Date: int(e.clock.Now().Unix())}
	m.SetOut(true)
	m.SetFromID(&tg.PeerUser{UserID: selfID})
	for _, mod := range mods {
		mod(m)
	}
	return m
}

func newMessage(m tg.MessageClass) core.Event {
	return core.Event{Kind: core.EventNewMessage, Message: m}
}

// env is a toolkittest environment with the hook tools; the service does not
// run.
type env struct {
	*toolkittest.Env
	t     *testing.T
	store *store.Store
	clock *clock.Fake
	logs  *logBuffer
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{Env: toolkittest.New(t), t: t}
	e.Seed(
		[]tg.UserClass{&tg.User{ID: aliceID, AccessHash: aliceHash, FirstName: "Alice", Username: "alice"}},
		[]tg.ChatClass{&tg.Channel{ID: superID, AccessHash: superHash, Title: "Super", Megagroup: true, Forum: true}},
	)
	var svc *Service
	svc, e.store, e.clock, e.logs = newService(t, e.Manager)
	svc.Register(e.Registry)
	return e
}

type args map[string]any

// call invokes a tool as the local principal; the tool must succeed.
func (e *env) call(tool string, a args) map[string]any {
	e.t.Helper()
	return e.callAs(toolkittest.LocalPrincipal(), tool, a)
}

func (e *env) callAs(p toolkit.Principal, tool string, a args) map[string]any {
	e.t.Helper()
	var out map[string]any
	e.CallAs(p, tool, map[string]any(a)).Decode(&out)
	return out
}

// callErr invokes a tool that must fail and returns the error shown to the
// model.
func (e *env) callErr(p toolkit.Principal, tool string, a args, contains ...string) string {
	e.t.Helper()
	return e.CallAs(p, tool, map[string]any(a)).RequireError(contains...)
}

// expect scripts the next Telegram request of the default account.
func expect[R bin.Encoder](e *env, result bin.Encoder, check func(req R)) {
	e.t.Helper()
	e.Mock.ExpectFunc(func(b bin.Encoder) {
		req, ok := b.(R)
		if !assert.Truef(e.t, ok, "Telegram request is %T, want %T", b, *new(R)) {
			return
		}
		if check != nil {
			check(req)
		}
	}).ThenResult(result)
}

// field digs a value out of a decoded tool result.
func field(t *testing.T, v any, path ...string) any {
	t.Helper()
	for _, key := range path {
		m, ok := v.(map[string]any)
		require.Truef(t, ok, "result has no object at %q: %v", key, v)
		v = m[key]
	}
	return v
}

func scoped(access core.Access, accounts ...string) toolkit.Principal {
	return toolkit.Principal{TokenID: "tok-" + strings.Join(accounts, "-") + string(access), Name: "token", Access: access, Accounts: accounts}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}
