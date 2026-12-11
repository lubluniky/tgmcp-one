package writetools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
	"github.com/lubluniky/tgmcp-one/internal/toolkit/toolkittest"
)

// IDs of the peers every test environment knows, and the chat references the
// tools take for them.
const (
	selfID      = toolkittest.SelfID
	userID      = int64(10)
	botID       = int64(11)
	groupID     = int64(20)
	superID     = int64(30)
	broadcastID = int64(31)

	userRef      = "10"
	botRef       = "11"
	groupRef     = "-20"
	superRef     = "-1000000000030"
	broadcastRef = "-1000000000031"

	userHash      = int64(1010)
	botHash       = int64(1111)
	superHash     = int64(3030)
	broadcastHash = int64(3131)
)

// Input peers of the seeded chats, as the tools must send them.
var (
	userPeer         = &tg.InputPeerUser{UserID: userID, AccessHash: userHash}
	botPeer          = &tg.InputPeerUser{UserID: botID, AccessHash: botHash}
	groupPeer        = &tg.InputPeerChat{ChatID: groupID}
	superPeer        = &tg.InputPeerChannel{ChannelID: superID, AccessHash: superHash}
	superChannel     = &tg.InputChannel{ChannelID: superID, AccessHash: superHash}
	broadcastChannel = &tg.InputChannel{ChannelID: broadcastID, AccessHash: broadcastHash}
	userInput        = &tg.InputUser{UserID: userID, AccessHash: userHash}
	botInput         = &tg.InputUser{UserID: botID, AccessHash: botHash}
)

// remotePrincipal is a full-access token used over HTTP, as opposed to the
// local stdio bridge.
var remotePrincipal = toolkit.Principal{TokenID: "tok1", Name: "remote", Access: core.AccessFull}

// env is a toolkittest environment with the write tools and a few known
// peers: a user, a bot, a basic group, a supergroup and a broadcast channel.
type env struct {
	*toolkittest.Env
	t *testing.T
}

func newEnv(t *testing.T) *env {
	t.Helper()
	// Most tests send files from temporary directories as the local principal:
	// they run with the confinement of the stdio bridge lifted. The default is
	// covered by TestSendFileConfinesTheStdioBridgeByDefault.
	t.Setenv(config.EnvStdioAnyFile, "1")
	e := &env{Env: toolkittest.New(t, Register), t: t}
	e.Seed(
		[]tg.UserClass{
			&tg.User{ID: userID, AccessHash: userHash, FirstName: "Alice", Username: "alice"},
			&tg.User{ID: botID, AccessHash: botHash, FirstName: "Bot", Bot: true, Username: "somebot"},
		},
		[]tg.ChatClass{
			&tg.Chat{ID: groupID, Title: "Group"},
			&tg.Channel{ID: superID, AccessHash: superHash, Title: "Super", Megagroup: true, Username: "supergroup"},
			&tg.Channel{ID: broadcastID, AccessHash: broadcastHash, Title: "News", Broadcast: true},
		},
	)
	return e
}

// writePrincipal is a token with write access: it sees the write tools and
// not the destructive ones.
var writePrincipal = toolkit.Principal{TokenID: "tok2", Name: "writer", Access: core.AccessWrite}

// newDaemonEnv is newEnv with the directory layout of the real daemon: the
// download directory of an account is downloads/<id> in the data directory.
// The fake accounts of newEnv keep their downloads in a temporary directory
// of their own, outside the data directory.
func newDaemonEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.Registry = toolkit.NewRegistry(toolkit.Deps{
		Manager: placedManager{Manager: e.Manager, downloads: filepath.Join(e.DataDir, "downloads")},
		Audit:   e.Audit,
		DataDir: e.DataDir,
	})
	Register(e.Registry)
	return e
}

// downloads is the download directory of an account of newDaemonEnv.
func (e *env) downloads(account string) string {
	return filepath.Join(e.DataDir, "downloads", account)
}

// placedManager hands out the accounts of a manager with their download
// directories moved below one directory, by account ID.
type placedManager struct {
	core.Manager
	downloads string
}

func (m placedManager) Account(ref string) (core.Account, error) {
	acc, err := m.Manager.Account(ref)
	if err != nil {
		return nil, err
	}
	return placedAccount{Account: acc, dir: filepath.Join(m.downloads, acc.ID())}, nil
}

type placedAccount struct {
	core.Account
	dir string
}

func (a placedAccount) DownloadDir() string {
	_ = os.MkdirAll(a.dir, 0o700)
	return a.dir
}

// args is the argument object of a tool call.
type args map[string]any

// call invokes a tool as the local principal and returns its structured
// result, failing the test if the tool reported an error.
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
// model, which must contain the given fragments.
func (e *env) callErr(tool string, a args, contains ...string) string {
	e.t.Helper()
	return e.CallAs(toolkittest.LocalPrincipal(), tool, map[string]any(a)).RequireError(contains...)
}

// expect scripts the next Telegram request: it must be of type R, check
// inspects it, and result is what Telegram answers.
//
// Checks use assert, not require: they run on a goroutine of the MCP server.
func expect[R bin.Encoder](e *env, result bin.Encoder, check func(req R)) {
	e.t.Helper()
	e.Mock.ExpectFunc(typed(e, check)).ThenResult(result)
}

// expectErr scripts the next Telegram request to fail with an RPC error.
func expectErr[R bin.Encoder](e *env, errType string, check func(req R)) {
	e.t.Helper()
	e.Mock.ExpectFunc(typed(e, check)).ThenRPCErr(&tgerr.Error{Code: 400, Message: errType, Type: errType})
}

func typed[R bin.Encoder](e *env, check func(req R)) func(bin.Encoder) {
	return func(b bin.Encoder) {
		req, ok := b.(R)
		if !assert.Truef(e.t, ok, "Telegram request is %T, want %T", b, *new(R)) {
			return
		}
		if check != nil {
			check(req)
		}
	}
}

// sent is the answer of Telegram to a request that sends one message.
func sent(id int, peer tg.PeerClass, text string) *tg.Updates {
	return &tg.Updates{Updates: []tg.UpdateClass{
		&tg.UpdateNewMessage{Message: &tg.Message{ID: id, PeerID: peer, Message: text, Out: true, Date: 1700000000}},
	}}
}

// messagesOf is the answer of Telegram to a request for messages by ID.
func messagesOf(msgs ...tg.MessageClass) *tg.MessagesMessages {
	return &tg.MessagesMessages{Messages: msgs}
}

// affected is the answer of Telegram to a request that deletes or reads
// count messages.
func affected(count int) *tg.MessagesAffectedMessages {
	return &tg.MessagesAffectedMessages{Pts: 100, PtsCount: count}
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

// number returns a numeric field of a decoded tool result.
func number(t *testing.T, v any, path ...string) int64 {
	t.Helper()
	f, ok := field(t, v, path...).(float64)
	require.Truef(t, ok, "result field %v is not a number", path)
	return int64(f)
}

// fixClock sets the clock of the package for the duration of the test.
func fixClock(t *testing.T, at time.Time) {
	t.Helper()
	prev := now
	now = func() time.Time { return at }
	t.Cleanup(func() { now = prev })
}

// toJSON renders a decoded result for assertions on its text.
func toJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	return string(data)
}
