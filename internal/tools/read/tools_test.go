package readtools_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/gotd/td/tgmock"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
	"github.com/lubluniky/tgmcp-one/internal/toolkit/toolkittest"
	readtools "github.com/lubluniky/tgmcp-one/internal/tools/read"
)

// Peers used across the tests.
var (
	alice = &tg.User{ID: 100, AccessHash: 1100, FirstName: "Alice", LastName: "Doe", Username: "alice", Contact: true, Phone: "15550100"}
	bob   = &tg.User{ID: 101, AccessHash: 1101, FirstName: "Bob"}
	bot   = &tg.User{ID: 300, AccessHash: 1300, FirstName: "Helper", Username: "helper_bot", Bot: true}
	group = &tg.Chat{ID: 500, Title: "Family", ParticipantsCount: 3, Photo: &tg.ChatPhotoEmpty{}}
	news  = &tg.Channel{ID: 700, AccessHash: 1700, Title: "News", Username: "news", Broadcast: true, Photo: &tg.ChatPhotoEmpty{}}
	forum = &tg.Channel{ID: 800, AccessHash: 1800, Title: "Dev forum", Megagroup: true, Forum: true, Photo: &tg.ChatPhotoEmpty{}}
	super = &tg.Channel{ID: 900, AccessHash: 1900, Title: "Chatter", Megagroup: true, Photo: &tg.ChatPhotoEmpty{}}
)

// Chat IDs and input peers of the peers above.
const (
	newsID  = "-1000000000700"
	forumID = "-1000000000800"
	superID = "-1000000000900"
)

var (
	alicePeer = &tg.InputPeerUser{UserID: 100, AccessHash: 1100}
	groupPeer = &tg.InputPeerChat{ChatID: 500}
	newsPeer  = &tg.InputPeerChannel{ChannelID: 700, AccessHash: 1700}
	forumPeer = &tg.InputPeerChannel{ChannelID: 800, AccessHash: 1800}
	superPeer = &tg.InputPeerChannel{ChannelID: 900, AccessHash: 1900}
)

var (
	allUsers = []tg.UserClass{alice, bob, bot}
	allChats = []tg.ChatClass{group, news, forum, super}
)

// newEnv returns an environment with the read tools and the peers above
// known to the account.
func newEnv(t *testing.T) *toolkittest.Env {
	t.Helper()
	env := toolkittest.New(t, readtools.Register)
	env.Seed(allUsers, allChats)
	return env
}

// expect registers an expected Telegram request of type T and checks it with
// check before the scripted answer is returned.
func expect[T bin.Encoder](t *testing.T, mock *tgmock.Mock, check func(req T)) *tgmock.RequestBuilder {
	t.Helper()
	return mock.ExpectFunc(func(b bin.Encoder) {
		req, ok := b.(T)
		if !ok {
			var want T
			t.Errorf("Telegram request is %T, want %T", b, want)
			return
		}
		if check != nil {
			check(req)
		}
	})
}

// tgErr builds a Telegram RPC error, e.g. tgErr(400, "CHANNEL_PRIVATE").
func tgErr(code int, message string) *tgerr.Error { return tgerr.New(code, message) }

// text builds an incoming text message of a chat.
func text(id int, peer tg.PeerClass, from int64, date int, body string) *tg.Message {
	m := &tg.Message{ID: id, PeerID: peer, Date: date, Message: body}
	if from != 0 {
		m.FromID = &tg.PeerUser{UserID: from}
	}
	return m
}

// ids returns the IDs of rendered messages.
func ids(msgs []*toolkit.Message) []int {
	out := make([]int, len(msgs))
	for i, m := range msgs {
		out[i] = m.ID
	}
	return out
}

func TestToolDefinitions(t *testing.T) {
	env := newEnv(t)
	want := []string{
		"download_media", "get_chat", "get_me", "get_message", "get_message_link", "get_messages",
		"get_pinned_messages", "get_thread", "get_updates", "get_user", "list_accounts",
		"list_chat_members", "list_chats", "list_contacts", "list_folders", "list_scheduled_messages",
		"list_topics", "search_chats", "search_messages", "wait_for_messages",
	}
	// A token with read access sees every tool of this package.
	tools := env.ToolDefinitions(toolkit.Principal{TokenID: "t", Name: "reader", Access: core.AccessRead})
	var names []string
	for _, tool := range tools {
		names = append(names, tool.Name)
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("%s: not annotated as read-only", tool.Name)
		}
		if len(tool.Description) < 80 {
			t.Errorf("%s: description is too short to guide a model: %q", tool.Name, tool.Description)
		}
		if tool.Title == "" {
			t.Errorf("%s: no title", tool.Name)
		}

		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Properties map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
			Required []string `json:"required"`
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		for name, prop := range schema.Properties {
			if prop.Description == "" {
				t.Errorf("%s: argument %q has no description", tool.Name, name)
			}
		}
		if tool.Name != "list_accounts" {
			if _, ok := schema.Properties["account"]; !ok {
				t.Errorf("%s: no \"account\" argument", tool.Name)
			}
		}
		if slices.Contains(schema.Required, "account") {
			t.Errorf("%s: \"account\" is required", tool.Name)
		}
		for _, optional := range []string{"limit", "cursor"} {
			if slices.Contains(schema.Required, optional) {
				t.Errorf("%s: %q is required", tool.Name, optional)
			}
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, want) {
		t.Errorf("tools = %v\nwant    %v", names, want)
	}
}

func TestListAccounts(t *testing.T) {
	env := newEnv(t)
	env.AddAccount(core.AccountInfo{ID: "work", Label: "Work", UserID: 2, FirstName: "Me", LastName: "At Work", ReadOnly: true})
	env.AddAccount(core.AccountInfo{ID: "away", UserID: 3, State: core.StateAuthRequired, Error: "session was terminated"})

	var out struct {
		Accounts []readtools.Account `json:"accounts"`
		Note     string              `json:"note"`
	}
	env.Call("list_accounts", nil).Decode(&out)
	if len(out.Accounts) != 3 {
		t.Fatalf("got %d accounts, want 3: %+v", len(out.Accounts), out.Accounts)
	}
	main, work, away := out.Accounts[0], out.Accounts[1], out.Accounts[2]
	if main.ID != "main" || !main.IsDefault || main.State != "ready" || main.Name != "Me" || main.Username != "me_user" {
		t.Errorf("main account = %+v", main)
	}
	if work.Label != "Work" || work.Name != "Me At Work" || !work.ReadOnly || work.IsDefault {
		t.Errorf("work account = %+v", work)
	}
	if away.State != "auth_required" || away.Problem != "session was terminated" {
		t.Errorf("account that needs a login = %+v", away)
	}

	// A token scoped to one account sees only that one.
	scoped := toolkit.Principal{TokenID: "t", Name: "scoped", Access: core.AccessRead, Accounts: []string{"work"}}
	env.CallAs(scoped, "list_accounts", nil).Decode(&out)
	if len(out.Accounts) != 1 || out.Accounts[0].ID != "work" {
		t.Errorf("scoped token sees %+v, want only work", out.Accounts)
	}

	// A token whose accounts are all gone gets an explanation.
	gone := toolkit.Principal{TokenID: "t", Name: "gone", Access: core.AccessRead, Accounts: []string{"deleted"}}
	out.Note = ""
	env.CallAs(gone, "list_accounts", nil).Decode(&out)
	if len(out.Accounts) != 0 || !strings.Contains(out.Note, "sign in") {
		t.Errorf("accounts %+v, note %q", out.Accounts, out.Note)
	}
}

func TestGetMe(t *testing.T) {
	env := newEnv(t)
	var out struct {
		Account readtools.Account `json:"account"`
		User    toolkit.User      `json:"user"`
	}
	env.Call("get_me", nil).Decode(&out)
	if out.User.ID != toolkittest.SelfID || out.User.FirstName != "Me" || out.User.Username != "me_user" || !out.User.IsSelf {
		t.Errorf("user = %+v", out.User)
	}
	if out.Account.ID != "main" || !out.Account.IsDefault {
		t.Errorf("account = %+v", out.Account)
	}

	env.Account.Update(func(info *core.AccountInfo) { info.State = core.StateAuthRequired })
	env.Call("get_me", nil).RequireError("ACCOUNT_NOT_READY")
}
