package chathooks

import (
	"encoding/json"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit/toolkittest"
)

func TestToolSetAndClasses(t *testing.T) {
	e := newEnv(t)
	assert.ElementsMatch(t, []string{"list_hooks"}, e.Tools(scoped(core.AccessRead)), "a read token can look at the hooks and nothing else")
	all := []string{"set_hook", "read_hook", "remove_hook", "list_hooks"}
	assert.ElementsMatch(t, all, e.Tools(scoped(core.AccessWrite)))
	for _, spec := range e.Registry.Specs() {
		assert.NotEmpty(t, spec.Title, spec.Name)
		assert.Equal(t, spec.Name != "read_hook", spec.Idempotent, "%s: read_hook moves the position", spec.Name)
	}
	for _, tool := range e.ToolDefinitions(toolkittest.LocalPrincipal()) {
		var schema struct {
			Properties map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
		}
		raw, err := json.Marshal(tool.InputSchema)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, &schema))
		for name, prop := range schema.Properties {
			assert.NotEmpty(t, prop.Description, "%s.%s", tool.Name, name)
		}
	}
}

// latest scripts the answer to the next request for a history: messages with
// these IDs, newest first.
func (e *env) latest(peer tg.PeerClass, ids ...int) {
	e.history(peer, nil, ids...)
}

func (e *env) history(peer tg.PeerClass, check func(*tg.MessagesGetHistoryRequest), ids ...int) {
	e.t.Helper()
	res := &tg.MessagesMessages{Users: []tg.UserClass{&tg.User{ID: aliceID, AccessHash: aliceHash, FirstName: "Alice"}}}
	for _, id := range ids {
		m := &tg.Message{ID: id, PeerID: peer, Message: "text", Date: int(e.clock.Now().Unix())}
		m.SetFromID(alicePeer)
		res.Messages = append(res.Messages, m)
	}
	expect(e, res, func(req *tg.MessagesGetHistoryRequest) {
		if check != nil {
			check(req)
		}
	})
}

func messageIDs(t *testing.T, out map[string]any) []int {
	t.Helper()
	ids := []int{}
	for _, m := range out["messages"].([]any) {
		ids = append(ids, int(field(t, m, "id").(float64)))
	}
	return ids
}

// TestReadHook: the position begins where the chat stood when the hook was
// set, moves on with every read, survives setting the hook again, and does
// not move back when messages are read again.
func TestReadHook(t *testing.T) {
	e := newEnv(t)
	e.latest(alicePeer, 50)
	id := field(t, e.call("set_hook", args{"chat": "10", "webhook_url": hookURL, "note": "the goal"}), "hook", "id")

	after := func(want int) func(*tg.MessagesGetHistoryRequest) {
		return func(req *tg.MessagesGetHistoryRequest) { assert.Equal(t, want+1, req.OffsetID) }
	}
	e.history(alicePeer, after(50), 52, 51, 50)
	out := e.call("read_hook", args{"hook_id": id})
	assert.Equal(t, []int{51, 52}, messageIDs(t, out))
	assert.EqualValues(t, 50, out["after_id"])
	assert.Equal(t, false, out["more"])
	assert.Equal(t, "the goal", out["note"])
	assert.EqualValues(t, 10, field(t, out, "chat", "id"))

	e.latest(alicePeer, 53)
	e.call("set_hook", args{"chat": "10", "webhook_url": hookURL})
	e.history(alicePeer, after(52), 53, 52)
	assert.Equal(t, []int{53}, messageIDs(t, e.call("read_hook", args{"hook_id": id})), "53 came before the hook was set again and is not lost")

	e.history(alicePeer, after(50), 51, 50)
	assert.Equal(t, []int{51}, messageIDs(t, e.call("read_hook", args{"hook_id": id, "after_id": 50, "limit": 2})))
	e.history(alicePeer, after(53), 53)
	assert.Empty(t, messageIDs(t, e.call("read_hook", args{"hook_id": id})))
}

// TestReadHookOfAnEmptyChat: nothing was in the chat when the hook was set, so
// reading begins with its first message, however small the page.
func TestReadHookOfAnEmptyChat(t *testing.T) {
	e := newEnv(t)
	e.latest(alicePeer)
	id := field(t, e.call("set_hook", args{"chat": "10", "webhook_url": hookURL}), "hook", "id")
	e.history(alicePeer, func(req *tg.MessagesGetHistoryRequest) {
		assert.Equal(t, 1, req.OffsetID)
		assert.Equal(t, -1, req.AddOffset)
	}, 5)
	out := e.call("read_hook", args{"hook_id": id, "limit": 1})
	assert.Equal(t, []int{5}, messageIDs(t, out))
	e.history(alicePeer, func(req *tg.MessagesGetHistoryRequest) { assert.Equal(t, 6, req.OffsetID) }, 6)
	assert.Equal(t, []int{6}, messageIDs(t, e.call("read_hook", args{"hook_id": id, "limit": 1})))
}

// TestSameWebhook: another chat can be attached to the webhook of a hook, and
// the webhook is reported free only when its last hook goes.
func TestSameWebhook(t *testing.T) {
	e := newEnv(t)
	e.latest(alicePeer, 5)
	first := field(t, e.call("set_hook", args{"chat": "10", "webhook_url": hookURL}), "hook", "id")
	e.latest(superPeer, 7)
	second := field(t, e.call("set_hook", args{"chat": "-1000000000030", "same_webhook_as": first}), "hook", "id")
	assert.NotEqual(t, first, second)
	hooks := e.store.ChatHooks()
	require.Len(t, hooks, 2)
	assert.Equal(t, hookURL, hooks[1].WebhookURL)
	assert.Contains(t, e.call("remove_hook", args{"hook_id": first})["status"], "Keep the T3 scheduled task")
	assert.Contains(t, e.call("remove_hook", args{"hook_id": second})["status"], "delete its T3 scheduled task")
}

const hookURL = "https://relay.t3.codes/v1/hooks/s3cr3t"

// TestHookLife: an agent attaches itself to a chat, sees the hook, sets it
// again without making a second one, and detaches. The webhook URL is shown
// nowhere.
func TestHookLife(t *testing.T) {
	e := newEnv(t)
	for range 3 {
		e.latest(alicePeer)
	}
	set := e.call("set_hook", args{"chat": "10", "webhook_url": hookURL, "note": "wait for the answer"})
	id := field(t, set, "hook", "id")
	require.NotEmpty(t, id)
	assert.EqualValues(t, 10, field(t, set, "hook", "chat_id"))
	assert.Equal(t, "Alice", field(t, set, "hook", "chat_title"))
	assert.Equal(t, false, field(t, set, "hook", "include_own"))
	assert.EqualValues(t, 30, field(t, set, "hook", "min_interval_seconds"))

	again := e.call("set_hook", args{"chat": "10", "webhook_url": hookURL, "min_interval_seconds": 60})
	assert.Equal(t, id, field(t, again, "hook", "id"))
	saved := e.call("set_hook", args{"chat": "me", "webhook_url": hookURL})
	assert.Equal(t, true, field(t, saved, "hook", "include_own"), "Saved Messages hold nothing but own messages")

	listed := e.call("list_hooks", nil)
	require.Len(t, listed["hooks"], 2)
	e.call("remove_hook", args{"hook_id": id})
	assert.Len(t, e.call("list_hooks", nil)["hooks"], 1)
	e.callErr(toolkittest.LocalPrincipal(), "remove_hook", args{"hook_id": id}, "no hook with the ID")

	entries := e.Audit.Recent(100)
	raw, err := json.Marshal([]any{set, again, saved, listed, entries, e.logs.String()})
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "s3cr3t")
	for _, entry := range entries {
		if entry.Tool == "remove_hook" && entry.OK {
			assert.Equal(t, "main", entry.Account)
			assert.Equal(t, "10", entry.Target)
		}
	}
}

// TestHookRefusals: only the webhooks of T3 are called, and a token does not
// reach the hooks of an account it may not use.
func TestHookRefusals(t *testing.T) {
	e := newEnv(t)
	local := toolkittest.LocalPrincipal()
	for _, url := range []string{
		"", "https://evil.example/s3cr3t", "http://relay.t3.codes/v1/hooks/s3cr3t", "https://relay.t3.codes", "https://relay.t3.codes/",
		"https://relay.t3.codes.evil.example/s3cr3t", "https://relay.t3.codes@evil.example/s3cr3t", "https://u@relay.t3.codes/s3cr3t",
		"https://relay.t3.codes:8443/s3cr3t", "http://127.0.0.1:8484/s3cr3t",
	} {
		msg := e.callErr(local, "set_hook", args{"chat": "10", "webhook_url": url}, "webhook_url must be")
		assert.NotContains(t, msg, "s3cr3t")
	}
	e.callErr(local, "set_hook", args{"chat": "10", "webhook_url": hookURL, "min_interval_seconds": 1}, "between 5 and 86400")
	assert.Empty(t, e.call("list_hooks", nil)["hooks"])

	e.latest(alicePeer, 5)
	id := field(t, e.call("set_hook", args{"chat": "10", "webhook_url": hookURL}), "hook", "id")
	other := scoped(core.AccessFull, "other")
	assert.Empty(t, e.callAs(other, "list_hooks", nil)["hooks"])
	e.callErr(other, "remove_hook", args{"hook_id": id}, "no hook with the ID")
	e.callErr(other, "read_hook", args{"hook_id": id}, "no hook with the ID")
	e.callErr(other, "set_hook", args{"chat": "10", "same_webhook_as": id}, "no hook with the ID")
	e.callErr(local, "set_hook", args{"chat": "10", "same_webhook_as": id, "webhook_url": hookURL}, "not both")
	assert.Len(t, e.call("list_hooks", nil)["hooks"], 1)

	e.Account.Update(func(info *core.AccountInfo) { info.ReadOnly = true })
	e.callErr(local, "set_hook", args{"chat": "10", "webhook_url": hookURL}, "read-only")
}
