package readtools_test

import (
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/toolkit"
	readtools "github.com/lubluniky/tgmcp-one/internal/tools/read"
)

type listChatsOut struct {
	Chats      []readtools.Dialog `json:"chats"`
	Total      int                `json:"total"`
	NextCursor string             `json:"next_cursor"`
}

func chatIDs(dialogs []readtools.Dialog) []int64 {
	out := make([]int64, len(dialogs))
	for i, d := range dialogs {
		out[i] = d.Chat.ID
	}
	return out
}

// Dialogs of the fixtures, each with its latest message.
var (
	aliceDialog = &tg.Dialog{Peer: &tg.PeerUser{UserID: 100}, TopMessage: 10, UnreadCount: 2, ReadInboxMaxID: 8}
	groupDialog = &tg.Dialog{Peer: &tg.PeerChat{ChatID: 500}, TopMessage: 20}
	newsDialog  = &tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 700}, TopMessage: 30, UnreadCount: 5, UnreadMentionsCount: 1}
	botDialog   = &tg.Dialog{Peer: &tg.PeerUser{UserID: 300}, TopMessage: 40}
	bobDialog   = &tg.Dialog{Peer: &tg.PeerUser{UserID: 101}, TopMessage: 50}
	forumDialog = &tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 800}, TopMessage: 60}
	superDialog = &tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 900}, TopMessage: 70}

	dialogMessages = []tg.MessageClass{
		text(10, &tg.PeerUser{UserID: 100}, 0, 1700000300, "see   you\ntomorrow"),
		text(20, &tg.PeerChat{ChatID: 500}, 101, 1700000200, "dinner at 7"),
		&tg.Message{ID: 30, Post: true, PeerID: &tg.PeerChannel{ChannelID: 700}, Date: 1700000100, Media: &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: 1, Sizes: []tg.PhotoSizeClass{&tg.PhotoSize{Type: "x", W: 800, H: 600, Size: 5000}}}}},
		text(40, &tg.PeerUser{UserID: 300}, 0, 1700000000, "/start"),
		text(50, &tg.PeerUser{UserID: 101}, 0, 1699999900, "hi"),
		text(60, &tg.PeerChannel{ChannelID: 800}, 100, 1699999800, "a topic"),
		text(70, &tg.PeerChannel{ChannelID: 900}, 101, 1699999700, "chatter"),
	}
)

func dialogsSlice(count int, dialogs ...tg.DialogClass) *tg.MessagesDialogsSlice {
	return &tg.MessagesDialogsSlice{Count: count, Dialogs: dialogs, Messages: dialogMessages, Chats: allChats, Users: allUsers}
}

func pinned(d *tg.Dialog) *tg.Dialog {
	c := *d
	c.Pinned = true
	return &c
}

func archived(d *tg.Dialog) *tg.Dialog {
	c := *d
	c.FolderID = 1
	return &c
}

func TestListChats(t *testing.T) {
	env := newEnv(t)
	muted := *groupDialog
	muted.NotifySettings = tg.PeerNotifySettings{MuteUntil: int(time.Now().Add(time.Hour).Unix())}
	muted.Draft = &tg.DraftMessage{Message: "unsent"}

	expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
		// Encode and decode the request, to see what Telegram receives: the
		// folder must be named even though it is 0, or the answer would mix
		// in the archived chats.
		var buf bin.Buffer
		var wire tg.MessagesGetDialogsRequest
		if err := req.Encode(&buf); err != nil {
			t.Fatal(err)
		}
		if err := wire.Decode(&buf); err != nil {
			t.Fatal(err)
		}
		folder, set := wire.GetFolderID()
		if !set || folder != 0 {
			t.Errorf("folder_id on the wire = %d (set: %v), want the main list (0) named explicitly", folder, set)
		}
		// The page and the lookahead: the last chats of an answer that may
		// not be the end are not taken.
		if req.Limit != 35 || req.OffsetDate != 0 || req.OffsetID != 0 || req.ExcludePinned {
			t.Errorf("unexpected request: %+v", req)
		}
		if _, ok := req.OffsetPeer.(*tg.InputPeerEmpty); !ok {
			t.Errorf("offset peer = %T, want empty", req.OffsetPeer)
		}
	}).ThenResult(dialogsSlice(3,
		pinned(aliceDialog),
		&tg.DialogFolder{Folder: tg.Folder{ID: 1, Title: "Archive"}, Peer: &tg.PeerUser{UserID: 100}},
		&muted,
		newsDialog,
	))
	// The slice holds every chat Telegram counted: it is the whole list.

	var out listChatsOut
	env.Call("list_chats", nil).Decode(&out)
	if out.NextCursor != "" || out.Total != 3 {
		t.Errorf("cursor %q, total %d; want the end of the list and 3", out.NextCursor, out.Total)
	}
	if len(out.Chats) != 3 {
		t.Fatalf("got %d chats, want 3 (the archive entry is skipped)", len(out.Chats))
	}

	a := out.Chats[0]
	if a.Chat.ID != 100 || a.Chat.Type != "user" || a.Chat.Title != "Alice Doe" || !a.Pinned || a.UnreadCount != 2 || a.LastReadMessageID != 8 {
		t.Errorf("first chat = %+v (%+v)", a, a.Chat)
	}
	// Whitespace of the preview is collapsed; the sender of an incoming
	// private message is the chat itself.
	if p := a.LastMessage; p == nil || p.ID != 10 || p.Text != "see you tomorrow" || p.Sender != "" || p.Date != "2023-11-14T22:18:20Z" {
		t.Errorf("preview = %+v", a.LastMessage)
	}

	g := out.Chats[1]
	if g.Chat.ID != -500 || g.Chat.Type != "group" || !g.Muted || g.Draft != "unsent" || g.LastMessage.Sender != "Bob" {
		t.Errorf("group = %+v (%+v, %+v)", g, g.Chat, g.LastMessage)
	}

	n := out.Chats[2]
	if n.Chat.ID != -1000000000700 || n.Chat.Type != "channel" || n.UnreadMentions != 1 || n.LastMessage.Media != "photo" {
		t.Errorf("channel = %+v (%+v, %+v)", n, n.Chat, n.LastMessage)
	}
	if n.Chat.CanSend == nil || *n.Chat.CanSend {
		t.Errorf("a subscriber can post to the channel: %+v", n.Chat)
	}
}

func TestListChatsPagesByDate(t *testing.T) {
	env := newEnv(t)
	expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
		if req.Limit != 7 {
			t.Errorf("limit = %d, want 7: the page and the lookahead", req.Limit)
		}
	}).ThenResult(dialogsSlice(9, aliceDialog, groupDialog, newsDialog, botDialog, bobDialog, forumDialog, superDialog))

	var out listChatsOut
	env.Call("list_chats", map[string]any{"limit": 2}).Decode(&out)
	if got := chatIDs(out.Chats); len(got) != 2 || got[0] != 100 || got[1] != -500 {
		t.Fatalf("first page = %v", got)
	}
	if out.NextCursor == "" {
		t.Fatal("a full page has no next_cursor")
	}

	// The next page starts after the last chat of the first: its latest
	// message and its peer are the offset, and pinned chats are not repeated.
	expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
		peer, ok := req.OffsetPeer.(*tg.InputPeerChat)
		if !ok || peer.ChatID != 500 {
			t.Errorf("offset peer = %+v", req.OffsetPeer)
		}
		if req.OffsetDate != 1700000200 || req.OffsetID != 20 || !req.ExcludePinned || req.Limit != 7 {
			t.Errorf("unexpected request: %+v", req)
		}
		if folder, set := req.GetFolderID(); !set || folder != 0 {
			t.Errorf("folder_id = %d (set: %v), want the main list named", folder, set)
		}
	}).ThenResult(dialogsSlice(9, newsDialog, botDialog, bobDialog, forumDialog, superDialog))
	// A slice shorter than asked for is not the end of the list (Telegram
	// may return fewer chats than requested), so its last chats are not
	// taken: only the first one is, and the rest is left to a request that
	// asks for as many chats as Telegram gives. That one ends with the same
	// chat although it reaches further down the list: the list ends there.
	expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
		peer, ok := req.OffsetPeer.(*tg.InputPeerChannel)
		if !ok || peer.ChannelID != 700 || peer.AccessHash != 1700 {
			t.Errorf("offset peer = %+v", req.OffsetPeer)
		}
		if req.OffsetDate != 1700000100 || req.OffsetID != 30 || !req.ExcludePinned || req.Limit != 100 {
			t.Errorf("unexpected request: %+v", req)
		}
	}).ThenResult(dialogsSlice(9, botDialog, bobDialog, forumDialog, superDialog))

	var second listChatsOut
	env.Call("list_chats", map[string]any{"limit": 2, "cursor": out.NextCursor}).Decode(&second)
	if got := chatIDs(second.Chats); len(got) != 2 || got[0] != -1000000000700 || got[1] != 300 {
		t.Errorf("second page = %v", got)
	}
	if second.NextCursor == "" {
		t.Fatal("no next_cursor although three chats are left")
	}

	// The last page.
	expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
		peer, ok := req.OffsetPeer.(*tg.InputPeerUser)
		if !ok || peer.UserID != 300 || peer.AccessHash != 1300 || req.OffsetID != 40 || req.OffsetDate != 1700000000 || req.Limit != 15 {
			t.Errorf("unexpected request: %+v (peer %+v)", req, req.OffsetPeer)
		}
	}).ThenResult(dialogsSlice(9, bobDialog, forumDialog, superDialog))
	expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
		if req.OffsetID != 50 || req.OffsetDate != 1699999900 || req.Limit != 100 {
			t.Errorf("unexpected request: %+v", req)
		}
	}).ThenResult(dialogsSlice(9, forumDialog, superDialog))
	var third listChatsOut
	env.Call("list_chats", map[string]any{"limit": 10, "cursor": second.NextCursor}).Decode(&third)
	if got := chatIDs(third.Chats); len(got) != 3 || got[0] != 101 || got[1] != -1000000000800 || got[2] != -1000000000900 {
		t.Errorf("third page = %v", got)
	}
	if third.NextCursor != "" {
		t.Error("the end of the list has a next_cursor")
	}
}

// A slice shorter than the limit does not end the chat list: the chats after
// it must stay reachable.
func TestListChatsShortSliceIsNotTheEnd(t *testing.T) {
	env := newEnv(t)
	// Telegram answers every request with two chats at most. The last chat
	// of an answer is never taken unless something tells that the list ends
	// there, so each request yields one chat.
	expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
		if req.Limit != 8 || req.OffsetDate != 0 {
			t.Errorf("unexpected request: %+v", req)
		}
	}).ThenResult(dialogsSlice(7, aliceDialog, groupDialog))
	expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
		if req.OffsetID != 10 || req.OffsetDate != 1700000300 || req.Limit != 100 {
			t.Errorf("unexpected request: %+v", req)
		}
	}).ThenResult(dialogsSlice(7, groupDialog, newsDialog))
	expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
		if req.OffsetID != 20 || req.OffsetDate != 1700000200 {
			t.Errorf("unexpected request: %+v", req)
		}
	}).ThenResult(dialogsSlice(7, newsDialog, botDialog))
	var out listChatsOut
	env.Call("list_chats", map[string]any{"limit": 3}).Decode(&out)
	if got := chatIDs(out.Chats); len(got) != 3 || got[2] != -1000000000700 {
		t.Fatalf("chats = %v", got)
	}
	if out.NextCursor == "" {
		t.Fatal("no next_cursor: the fourth chat would be hidden")
	}
	// Then Telegram ignores the offset and answers with the chat the answer
	// was to start after, again and again: the chat is not listed twice, and
	// a position that does not move ends the list instead of being followed
	// for ever.
	expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
		if req.OffsetID != 30 || req.OffsetDate != 1700000100 {
			t.Errorf("unexpected request: %+v", req)
		}
	}).ThenResult(dialogsSlice(7, botDialog))
	expect[*tg.MessagesGetDialogsRequest](t, env.Mock, nil).ThenResult(dialogsSlice(7, botDialog))
	expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
		if req.OffsetID != 40 || req.OffsetDate != 1700000000 {
			t.Errorf("unexpected request: %+v", req)
		}
	}).ThenResult(dialogsSlice(7, botDialog))
	var next listChatsOut
	env.Call("list_chats", map[string]any{"limit": 3, "cursor": out.NextCursor}).Decode(&next)
	if got := chatIDs(next.Chats); len(got) != 1 || got[0] != 300 || next.NextCursor != "" {
		t.Errorf("chats = %v, cursor %q", got, next.NextCursor)
	}
}

// The archive entry of the main list is not a chat: when it comes with as
// many entries as Telegram counted, one chat may still be missing, so the
// list is not taken for complete.
func TestListChatsArchiveEntryDoesNotCompleteTheList(t *testing.T) {
	env := newEnv(t)
	archive := &tg.DialogFolder{Folder: tg.Folder{ID: 1, Title: "Archive"}, Peer: &tg.PeerUser{UserID: 300}, TopMessage: 40}
	top := func() *tg.MessagesDialogsSlice { return dialogsSlice(2, archive, aliceDialog) }
	fromTop := func(req *tg.MessagesGetDialogsRequest) {
		if req.OffsetDate != 0 || req.ExcludePinned || req.Limit != 100 {
			t.Errorf("unexpected request: %+v", req)
		}
	}
	// Two entries and no way to tell the end: one entry per request, the
	// position counted from the top while no chat with a date was passed.
	expect(t, env.Mock, fromTop).ThenResult(top())
	expect(t, env.Mock, fromTop).ThenResult(top())
	// Nothing new: the question whether the list goes on is put to Telegram
	// with the offset of the last chat.
	expect(t, env.Mock, fromTop).ThenResult(top())
	var out listChatsOut
	env.Call("list_chats", map[string]any{"type": "group"}).Decode(&out)
	if len(out.Chats) != 0 || out.NextCursor == "" {
		t.Fatalf("chats = %v, cursor %q: the list was taken for complete", chatIDs(out.Chats), out.NextCursor)
	}

	afterAlice := func(req *tg.MessagesGetDialogsRequest) {
		if req.OffsetID != 10 || req.OffsetDate != 1700000300 || !req.ExcludePinned {
			t.Errorf("unexpected request: %+v", req)
		}
	}
	expect(t, env.Mock, afterAlice).ThenResult(dialogsSlice(2, groupDialog))
	expect(t, env.Mock, afterAlice).ThenResult(dialogsSlice(2, groupDialog))
	expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
		if req.OffsetID != 20 || req.OffsetDate != 1700000200 {
			t.Errorf("unexpected request: %+v", req)
		}
	}).ThenResult(dialogsSlice(2))
	var next listChatsOut
	env.Call("list_chats", map[string]any{"type": "group", "cursor": out.NextCursor}).Decode(&next)
	if got := chatIDs(next.Chats); len(got) != 1 || got[0] != -500 || next.NextCursor != "" {
		t.Errorf("chats = %v (cursor %q), want the group that came after the first slice", got, next.NextCursor)
	}
}

// A cursor is input from the caller: one that was tampered with must not make
// the tool index out of range or ask Telegram for a negative number of chats.
func TestListChatsRejectsTamperedCursor(t *testing.T) {
	env := newEnv(t)
	for _, skip := range []int{-1, -1 << 40, 100, 1 << 62} {
		cursor := toolkit.EncodeCursor(map[string]int{"s": skip})
		env.Call("list_chats", map[string]any{"cursor": cursor}).RequireError("next_cursor")
	}
}

// The date offset is never taken from a pinned chat: pinned chats are
// ordered by hand, and the date of an old one would skip every chat that is
// newer than it.
func TestListChatsOffsetIgnoresPinnedChats(t *testing.T) {
	env := newEnv(t)
	// The chat after the pinned one has no dated message (its history was
	// cleared), so the boundary cannot be expressed as a date.
	empty := &tg.Dialog{Peer: &tg.PeerUser{UserID: 101}}
	top := func() *tg.MessagesDialogsSlice {
		return dialogsSlice(9, pinned(botDialog), empty, aliceDialog, groupDialog, newsDialog, forumDialog, superDialog)
	}
	expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
		if req.Limit != 7 {
			t.Errorf("unexpected request: %+v", req)
		}
	}).ThenResult(top())
	var out listChatsOut
	env.Call("list_chats", map[string]any{"limit": 2}).Decode(&out)
	if got := chatIDs(out.Chats); len(got) != 2 || got[0] != 300 || got[1] != 101 || out.NextCursor == "" {
		t.Fatalf("chats = %v, cursor %q", got, out.NextCursor)
	}
	// The position is counted from the top instead.
	expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
		if req.OffsetDate != 0 || req.OffsetID != 0 || req.ExcludePinned || req.Limit != 9 {
			t.Errorf("unexpected request: %+v", req)
		}
	}).ThenResult(top())
	// The answer is shorter than asked for: see TestListChatsPagesByDate.
	expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
		if req.OffsetDate != 1700000300 || req.OffsetID != 10 || !req.ExcludePinned {
			t.Errorf("unexpected request: %+v", req)
		}
	}).ThenResult(dialogsSlice(9, groupDialog, newsDialog, forumDialog, superDialog))
	var next listChatsOut
	env.Call("list_chats", map[string]any{"limit": 2, "cursor": out.NextCursor}).Decode(&next)
	if got := chatIDs(next.Chats); len(got) != 2 || got[0] != 100 || got[1] != -500 {
		t.Errorf("chats = %v", got)
	}
}

// A group or channel the account was removed from stays in the chat list; it
// comes as chatForbidden / channelForbidden and must keep its name and kind.
func TestListChatsShowsForbiddenChats(t *testing.T) {
	env := newEnv(t)
	res := dialogsSlice(2,
		&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 950}, TopMessage: 5},
		&tg.Dialog{Peer: &tg.PeerChat{ChatID: 550}, TopMessage: 6},
	)
	res.Chats = append([]tg.ChatClass{
		&tg.ChannelForbidden{ID: 950, AccessHash: 1, Title: "Closed club", Megagroup: true},
		&tg.ChatForbidden{ID: 550, Title: "Old group"},
	}, res.Chats...)
	expect[*tg.MessagesGetDialogsRequest](t, env.Mock, nil).ThenResult(res)
	var out listChatsOut
	env.Call("list_chats", map[string]any{"type": "group"}).Decode(&out)
	if len(out.Chats) != 2 {
		t.Fatalf("chats = %v: forbidden chats fell out of the type filter", chatIDs(out.Chats))
	}
	club, old := out.Chats[0].Chat, out.Chats[1].Chat
	if club.ID != -1000000000950 || club.Title != "Closed club" || club.Type != "supergroup" || club.Role != "banned" {
		t.Errorf("forbidden channel = %+v", club)
	}
	if old.ID != -550 || old.Title != "Old group" || old.Type != "group" || old.Role != "banned" {
		t.Errorf("forbidden group = %+v", old)
	}
}

func TestListChatsPagesThroughPinnedChats(t *testing.T) {
	env := newEnv(t)
	var out listChatsOut
	call := func(skip int, cursor string) {
		t.Helper()
		expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
			// Among pinned chats there is no date offset: the list is read
			// from the top again and the chats already seen are skipped.
			if req.Limit != skip+1+5 || req.OffsetDate != 0 || req.ExcludePinned {
				t.Errorf("unexpected request, want %d chats, the page and the lookahead from the top: %+v", skip, req)
			}
		}).ThenResult(dialogsSlice(3, pinned(aliceDialog), pinned(groupDialog), newsDialog))
		args := map[string]any{"limit": 1}
		if cursor != "" {
			args["cursor"] = cursor
		}
		out = listChatsOut{}
		env.Call("list_chats", args).Decode(&out)
	}

	call(0, "")
	if got := chatIDs(out.Chats); len(got) != 1 || got[0] != 100 || out.NextCursor == "" {
		t.Fatalf("page 1 = %v, cursor %q", got, out.NextCursor)
	}
	call(1, out.NextCursor)
	if got := chatIDs(out.Chats); len(got) != 1 || got[0] != -500 || out.NextCursor == "" {
		t.Fatalf("page 2 = %v, cursor %q", got, out.NextCursor)
	}
	call(2, out.NextCursor)
	if got := chatIDs(out.Chats); len(got) != 1 || got[0] != -1000000000700 || out.NextCursor != "" {
		t.Fatalf("page 3 = %v, cursor %q", got, out.NextCursor)
	}
}

func TestListChatsFilters(t *testing.T) {
	env := newEnv(t)
	all := func() *tg.MessagesDialogsSlice {
		return dialogsSlice(4, aliceDialog, groupDialog, newsDialog, botDialog)
	}
	// Filters are applied here, so a full batch is requested.
	wantBatch := func(folder int) func(*tg.MessagesGetDialogsRequest) {
		return func(req *tg.MessagesGetDialogsRequest) {
			if got, _ := req.GetFolderID(); req.Limit != 100 || got != folder {
				t.Errorf("limit %d, folder %d; want 100 and %d", req.Limit, got, folder)
			}
		}
	}

	var unread listChatsOut
	expect(t, env.Mock, wantBatch(0)).ThenResult(all())
	env.Call("list_chats", map[string]any{"unread_only": true}).Decode(&unread)
	if got := chatIDs(unread.Chats); len(got) != 2 || got[0] != 100 || got[1] != -1000000000700 {
		t.Errorf("unread chats = %v", got)
	}

	// The archive is asked for without pinned chats; its own are fetched
	// apart.
	var private listChatsOut
	env.Mock.ExpectCall(&tg.MessagesGetPinnedDialogsRequest{FolderID: 1}).ThenResult(&tg.MessagesPeerDialogs{})
	expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
		wantBatch(1)(req)
		if !req.ExcludePinned {
			t.Errorf("the archive is asked for with pinned chats: %+v", req)
		}
	}).ThenResult(dialogsSlice(4, archived(aliceDialog), archived(groupDialog), archived(newsDialog), archived(botDialog)))
	env.Call("list_chats", map[string]any{"type": "private", "archived": true}).Decode(&private)
	if got := chatIDs(private.Chats); len(got) != 2 || got[0] != 100 || got[1] != 300 {
		t.Errorf("private chats = %v", got)
	}

	env.Call("list_chats", map[string]any{"type": "spaceship"}).RequireError("private, user, bot, group or channel")
	env.Call("list_chats", map[string]any{"cursor": "garbage"}).RequireError("next_cursor")
}

func TestListChatsByFolder(t *testing.T) {
	env := newEnv(t)
	filters := &tg.MessagesDialogFilters{Filters: []tg.DialogFilterClass{
		&tg.DialogFilterDefault{},
		&tg.DialogFilter{
			ID: 2, Title: tg.TextWithEntities{Text: "Work"}, Emoticon: "💼",
			Contacts: true, Broadcasts: true, ExcludeRead: true,
			IncludePeers: []tg.InputPeerClass{&tg.InputPeerChat{ChatID: 500}},
			ExcludePeers: []tg.InputPeerClass{&tg.InputPeerChannel{ChannelID: 800, AccessHash: 1}},
		},
		&tg.DialogFilterChatlist{ID: 3, Title: tg.TextWithEntities{Text: "Shared"}, IncludePeers: []tg.InputPeerClass{&tg.InputPeerUser{UserID: 300}}},
	}}

	t.Run("list_folders", func(t *testing.T) {
		expect[*tg.MessagesGetDialogFiltersRequest](t, env.Mock, nil).ThenResult(filters)
		var out struct {
			Folders []readtools.Folder `json:"folders"`
		}
		env.Call("list_folders", nil).Decode(&out)
		if len(out.Folders) != 3 {
			t.Fatalf("got %d folders", len(out.Folders))
		}
		if f := out.Folders[0]; f.ID != 0 || f.Kind != "all" {
			t.Errorf("default folder = %+v", f)
		}
		work := out.Folders[1]
		if work.ID != 2 || work.Title != "Work" || work.Kind != "custom" || work.ChatCount != 1 ||
			len(work.Includes) != 2 || work.Includes[0] != "contacts" || work.Includes[1] != "channels" ||
			len(work.Excludes) != 1 || work.Excludes[0] != "read" ||
			len(work.ChatIDs) != 1 || work.ChatIDs[0] != -500 ||
			len(work.ExcludedChatIDs) != 1 || work.ExcludedChatIDs[0] != -1000000000800 {
			t.Errorf("custom folder = %+v", work)
		}
		if f := out.Folders[2]; f.Kind != "shared" || len(f.ChatIDs) != 1 || f.ChatIDs[0] != 300 {
			t.Errorf("shared folder = %+v", f)
		}
	})

	t.Run("rules of a custom folder", func(t *testing.T) {
		expect[*tg.MessagesGetDialogFiltersRequest](t, env.Mock, nil).ThenResult(filters)
		// The chat the folder names is asked for directly and comes first.
		env.Mock.ExpectCall(&tg.MessagesGetPeerDialogsRequest{
			Peers: []tg.InputDialogPeerClass{&tg.InputDialogPeer{Peer: &tg.InputPeerChat{ChatID: 500}}},
		}).ThenResult(&tg.MessagesPeerDialogs{Dialogs: []tg.DialogClass{groupDialog}, Messages: dialogMessages, Chats: allChats, Users: allUsers})
		expect[*tg.MessagesGetDialogsRequest](t, env.Mock, nil).ThenResult(dialogsSlice(4, aliceDialog, groupDialog, newsDialog, botDialog))
		var out listChatsOut
		env.Call("list_chats", map[string]any{"folder": 2}).Decode(&out)
		// The group: added explicitly, although it is read. Alice: an unread
		// contact. News: an unread channel. The bot: no rule takes bots.
		if got := chatIDs(out.Chats); len(got) != 3 || got[0] != -500 || got[1] != 100 || got[2] != -1000000000700 {
			t.Errorf("chats of the folder = %v", got)
		}
		if out.Chats[0].LastMessage == nil || out.Chats[0].LastMessage.Text != "dinner at 7" {
			t.Errorf("the explicit chat has no preview: %+v", out.Chats[0].LastMessage)
		}
	})

	// A chat folder takes chats from the main list and from the archive, so
	// the request names no peer folder; "exclude archived" is a rule of the
	// chat folder.
	t.Run("a folder includes archived chats unless it excludes them", func(t *testing.T) {
		archivedAlice := *aliceDialog
		archivedAlice.FolderID = 1
		for excludeArchived, want := range map[bool]int{false: 1, true: 0} {
			expect[*tg.MessagesGetDialogFiltersRequest](t, env.Mock, nil).ThenResult(&tg.MessagesDialogFilters{Filters: []tg.DialogFilterClass{
				&tg.DialogFilter{ID: 2, Title: tg.TextWithEntities{Text: "People"}, Contacts: true, ExcludeArchived: excludeArchived},
			}})
			expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
				if id, set := req.GetFolderID(); set {
					t.Errorf("the request is limited to the peer folder %d", id)
				}
			}).ThenResult(dialogsSlice(1, &archivedAlice))
			var out listChatsOut
			env.Call("list_chats", map[string]any{"folder": 2}).Decode(&out)
			if len(out.Chats) != want {
				t.Errorf("exclude_archived=%v: %d chats, want %d", excludeArchived, len(out.Chats), want)
			}
		}
	})

	// Its chats are asked for directly; the chat list is not read at all.
	t.Run("shared folder holds only its chats", func(t *testing.T) {
		expect[*tg.MessagesGetDialogFiltersRequest](t, env.Mock, nil).ThenResult(filters)
		env.Mock.ExpectCall(&tg.MessagesGetPeerDialogsRequest{
			Peers: []tg.InputDialogPeerClass{&tg.InputDialogPeer{Peer: &tg.InputPeerUser{UserID: 300}}},
		}).ThenResult(&tg.MessagesPeerDialogs{Dialogs: []tg.DialogClass{botDialog}, Messages: dialogMessages, Chats: allChats, Users: allUsers})
		var out listChatsOut
		env.Call("list_chats", map[string]any{"folder": 3}).Decode(&out)
		if got := chatIDs(out.Chats); len(got) != 1 || got[0] != 300 || out.NextCursor != "" {
			t.Errorf("chats of the folder = %v, cursor %q", got, out.NextCursor)
		}
	})

	t.Run("unknown folder", func(t *testing.T) {
		expect[*tg.MessagesGetDialogFiltersRequest](t, env.Mock, nil).ThenResult(filters)
		env.Call("list_chats", map[string]any{"folder": 9}).RequireError("list_folders")
	})
}

func TestSearchChats(t *testing.T) {
	env := newEnv(t)
	env.Mock.ExpectCall(&tg.ContactsSearchRequest{Q: "ali", Limit: 10}).ThenResult(&tg.ContactsFound{
		MyResults: []tg.PeerClass{&tg.PeerUser{UserID: 100}, &tg.PeerChat{ChatID: 500}},
		Results:   []tg.PeerClass{&tg.PeerChannel{ChannelID: 700}, &tg.PeerUser{UserID: 999}},
		Chats:     allChats,
		Users:     allUsers,
	})
	var out struct {
		Chats       []toolkit.Chat `json:"chats"`
		GlobalChats []toolkit.Chat `json:"global_chats"`
	}
	env.Call("search_chats", map[string]any{"query": " @ali "}).Decode(&out)
	if len(out.Chats) != 2 || out.Chats[0].ID != 100 || out.Chats[1].ID != -500 {
		t.Errorf("own chats = %+v", out.Chats)
	}
	// A peer Telegram did not describe is left out.
	if len(out.GlobalChats) != 1 || out.GlobalChats[0].ID != -1000000000700 || out.GlobalChats[0].Username != "news" {
		t.Errorf("global chats = %+v", out.GlobalChats)
	}

	env.Call("search_chats", map[string]any{"query": "a"}).RequireError("at least 2 characters")
}

func TestGetChat(t *testing.T) {
	env := newEnv(t)

	t.Run("supergroup", func(t *testing.T) {
		raw := *super
		raw.AdminRights = tg.ChatAdminRights{DeleteMessages: true, PinMessages: true}
		raw.DefaultBannedRights = tg.ChatBannedRights{SendPolls: true, ChangeInfo: true}
		env.Mock.ExpectCall(&tg.ChannelsGetFullChannelRequest{Channel: &tg.InputChannel{ChannelID: 900, AccessHash: 1900}}).ThenResult(&tg.MessagesChatFull{
			FullChat: &tg.ChannelFull{
				ID: 900, About: "Talk about anything", ChatPhoto: &tg.PhotoEmpty{}, ParticipantsCount: 1234, OnlineCount: 56, AdminsCount: 3,
				PinnedMsgID: 77, LinkedChatID: 700, SlowmodeSeconds: 30, CanViewParticipants: true,
				ExportedInvite:     &tg.ChatInviteExported{Link: "https://t.me/+abc"},
				AvailableReactions: &tg.ChatReactionsSome{Reactions: []tg.ReactionClass{&tg.ReactionEmoji{Emoticon: "👍"}}},
			},
			Chats: []tg.ChatClass{&raw, news},
		})
		var out readtools.ChatInfo
		env.Call("get_chat", map[string]any{"chat": superID}).Decode(&out)
		if out.Chat.ID != -1000000000900 || out.Chat.Type != "supergroup" || out.Chat.MemberCount != 1234 || out.Chat.Role != "admin" {
			t.Errorf("chat = %+v", out.Chat)
		}
		if out.Description != "Talk about anything" || out.OnlineCount != 56 || out.AdminCount != 3 || out.PinnedMessageID != 77 ||
			out.LinkedChatID != -1000000000700 || out.SlowModeSeconds != 30 || !out.CanViewMembers || out.InviteLink != "https://t.me/+abc" {
			t.Errorf("info = %+v", out)
		}
		if len(out.AdminRights) != 2 || out.AdminRights[0] != "delete_messages" || out.AdminRights[1] != "pin_messages" {
			t.Errorf("admin rights = %v", out.AdminRights)
		}
		if out.Permissions == nil || len(out.Permissions.MembersCannot) != 2 || out.Permissions.MembersCannot[0] != "send_polls" {
			t.Errorf("permissions = %+v", out.Permissions)
		}
		if len(out.AvailableReactions) != 1 || out.AvailableReactions[0] != "👍" {
			t.Errorf("reactions = %v", out.AvailableReactions)
		}
	})

	t.Run("basic group", func(t *testing.T) {
		expect[*tg.MessagesGetFullChatRequest](t, env.Mock, func(req *tg.MessagesGetFullChatRequest) {
			if req.ChatID != 500 {
				t.Errorf("chat id = %d", req.ChatID)
			}
		}).ThenResult(&tg.MessagesChatFull{
			FullChat: &tg.ChatFull{ID: 500, About: "Us", Participants: &tg.ChatParticipants{ChatID: 500}, AvailableReactions: &tg.ChatReactionsAll{}},
			Chats:    []tg.ChatClass{group},
		})
		var out readtools.ChatInfo
		env.Call("get_chat", map[string]any{"chat": "-500"}).Decode(&out)
		if out.Chat.ID != -500 || out.Description != "Us" || !out.CanViewMembers || len(out.AvailableReactions) != 1 || out.AvailableReactions[0] != "all" {
			t.Errorf("info = %+v (%+v)", out, out.Chat)
		}
	})

	t.Run("user", func(t *testing.T) {
		env.Mock.ExpectCall(&tg.UsersGetFullUserRequest{ID: &tg.InputUser{UserID: 300, AccessHash: 1300}}).ThenResult(&tg.UsersUserFull{
			FullUser: tg.UserFull{
				ID: 300, About: "I help", PinnedMsgID: 5,
				BotInfo: tg.BotInfo{Description: "A helper bot", Commands: []tg.BotCommand{{Command: "start", Description: "Begin"}}},
			},
			Users: []tg.UserClass{bot},
		})
		var out readtools.ChatInfo
		env.Call("get_chat", map[string]any{"chat": "@helper_bot"}).Decode(&out)
		if out.Chat.ID != 300 || out.Chat.Type != "bot" || out.PinnedMessageID != 5 {
			t.Errorf("chat = %+v, info %+v", out.Chat, out)
		}
		u := out.User
		if u == nil || u.ID != 300 || !u.Bot || u.Bio != "I help" || u.BotDescription != "A helper bot" ||
			len(u.BotCommands) != 1 || u.BotCommands[0].Command != "/start" {
			t.Errorf("profile = %+v", u)
		}
	})

	t.Run("errors", func(t *testing.T) {
		env.Call("get_chat", nil).RequireError("chat")
		env.Mock.ExpectCall(&tg.ChannelsGetFullChannelRequest{Channel: &tg.InputChannel{ChannelID: 700, AccessHash: 1700}}).ThenRPCErr(tgErr(400, "CHANNEL_PRIVATE"))
		env.Call("get_chat", map[string]any{"chat": newsID}).RequireError("no access", "CHANNEL_PRIVATE")
	})
}

func TestListTopics(t *testing.T) {
	env := newEnv(t)
	env.Mock.ExpectCall(&tg.MessagesGetForumTopicsRequest{Peer: forumPeer, Q: "rel", Limit: 2}).ThenResult(&tg.MessagesForumTopics{
		Count: 5,
		Topics: []tg.ForumTopicClass{
			&tg.ForumTopic{ID: 12, Peer: &tg.PeerChannel{ChannelID: 800}, Title: "Releases", Pinned: true, Date: 1690000000, TopMessage: 90, UnreadCount: 3, FromID: &tg.PeerUser{UserID: 100}},
			&tg.ForumTopicDeleted{ID: 13},
			&tg.ForumTopic{ID: 14, Peer: &tg.PeerChannel{ChannelID: 800}, Title: "Related work", Closed: true, TopMessage: 80, FromID: &tg.PeerUser{UserID: 101}},
		},
		Messages: []tg.MessageClass{
			text(90, &tg.PeerChannel{ChannelID: 800}, 100, 1700000900, "v2 is out"),
			text(80, &tg.PeerChannel{ChannelID: 800}, 101, 1700000800, "see paper"),
		},
		Users: allUsers,
		Chats: allChats,
	})
	type topicsOut struct {
		Topics     []readtools.Topic `json:"topics"`
		Total      int               `json:"total"`
		NextCursor string            `json:"next_cursor"`
	}
	var out topicsOut
	env.Call("list_topics", map[string]any{"chat": forumID, "query": "rel", "limit": 2}).Decode(&out)
	if len(out.Topics) != 2 || out.Total != 5 {
		t.Fatalf("got %d topics, total %d", len(out.Topics), out.Total)
	}
	first := out.Topics[0]
	if first.ID != 12 || first.Title != "Releases" || !first.Pinned || first.UnreadCount != 3 || first.Creator.Name != "Alice Doe" ||
		first.Created != "2023-07-22T04:26:40Z" || first.LastMessage.Text != "v2 is out" || first.LastMessage.Sender != "Alice Doe" {
		t.Errorf("topic = %+v (%+v)", first, first.LastMessage)
	}
	if !out.Topics[1].Closed {
		t.Errorf("topic = %+v", out.Topics[1])
	}

	// The next page continues after the last topic and its latest message.
	env.Mock.ExpectCall(&tg.MessagesGetForumTopicsRequest{
		Peer: forumPeer, Q: "rel", OffsetDate: 1700000800, OffsetID: 80, OffsetTopic: 14, Limit: 2,
	}).ThenResult(&tg.MessagesForumTopics{Count: 5})
	var last topicsOut
	env.Call("list_topics", map[string]any{"chat": forumID, "query": "rel", "limit": 2, "cursor": out.NextCursor}).Decode(&last)
	if len(last.Topics) != 0 || last.NextCursor != "" {
		t.Errorf("last page = %+v, cursor %q", last.Topics, last.NextCursor)
	}

	// The error is recorded in the audit log, where names of chats do not
	// belong: it identifies the chat by ID only.
	msg := env.Call("list_topics", map[string]any{"chat": superID}).RequireError("not a forum", "-1000000000900")
	entries := env.Audit.Recent(1)
	if strings.Contains(msg, "Chatter") || len(entries) != 1 || strings.Contains(entries[0].Error, "Chatter") {
		t.Errorf("the chat title is in the error or in the audit log: %s", msg)
	}
}

// The paging of list_topics, checked against the documentation of
// messages.getForumTopics: "the number of returned topics is chosen by the
// server and can be smaller than the specified limit", and of
// messages.forumTopics: with order_by_create_date "pagination by offset_date
// should use forumTopic.date".
func TestListTopicsPaging(t *testing.T) {
	type topicsOut struct {
		Topics     []readtools.Topic `json:"topics"`
		NextCursor string            `json:"next_cursor"`
	}
	topic := func(id, created, top int) *tg.ForumTopic {
		return &tg.ForumTopic{ID: id, Peer: &tg.PeerChannel{ChannelID: 800}, Title: "t", Date: created, TopMessage: top, FromID: &tg.PeerUser{UserID: 100}}
	}
	forumMsg := func(id, date int) *tg.Message { return text(id, &tg.PeerChannel{ChannelID: 800}, 100, date, "m") }

	t.Run("a short page is not the end", func(t *testing.T) {
		env := newEnv(t)
		env.Mock.ExpectCall(&tg.MessagesGetForumTopicsRequest{Peer: forumPeer, Limit: 30}).ThenResult(&tg.MessagesForumTopics{
			Count:    40,
			Topics:   []tg.ForumTopicClass{topic(12, 1690000000, 90), topic(14, 1690000100, 80)},
			Messages: []tg.MessageClass{forumMsg(90, 1700000900), forumMsg(80, 1700000800)},
			Users:    allUsers, Chats: allChats,
		})
		var out topicsOut
		env.Call("list_topics", map[string]any{"chat": forumID}).Decode(&out)
		if len(out.Topics) != 2 || out.NextCursor == "" {
			t.Fatalf("%d topics, cursor %q: 38 topics would be hidden", len(out.Topics), out.NextCursor)
		}
		// The same page again must not be followed for ever.
		env.Mock.ExpectCall(&tg.MessagesGetForumTopicsRequest{
			Peer: forumPeer, OffsetDate: 1700000800, OffsetID: 80, OffsetTopic: 14, Limit: 30,
		}).ThenResult(&tg.MessagesForumTopics{
			Count:    40,
			Topics:   []tg.ForumTopicClass{topic(14, 1690000100, 80)},
			Messages: []tg.MessageClass{forumMsg(80, 1700000800)},
			Users:    allUsers, Chats: allChats,
		})
		var again topicsOut
		env.Call("list_topics", map[string]any{"chat": forumID, "cursor": out.NextCursor}).Decode(&again)
		if again.NextCursor != "" {
			t.Error("a cursor that does not move was returned")
		}
	})

	t.Run("a deleted topic does not count towards the total", func(t *testing.T) {
		env := newEnv(t)
		env.Mock.ExpectCall(&tg.MessagesGetForumTopicsRequest{Peer: forumPeer, Limit: 30}).ThenResult(&tg.MessagesForumTopics{
			Count:    2,
			Topics:   []tg.ForumTopicClass{topic(12, 1690000000, 90), &tg.ForumTopicDeleted{ID: 13}},
			Messages: []tg.MessageClass{forumMsg(90, 1700000900)},
			Users:    allUsers, Chats: allChats,
		})
		var out topicsOut
		env.Call("list_topics", map[string]any{"chat": forumID}).Decode(&out)
		if len(out.Topics) != 1 || out.NextCursor == "" {
			t.Errorf("%d topics, cursor %q: the second topic would be hidden", len(out.Topics), out.NextCursor)
		}
	})

	t.Run("every counted topic ends the list", func(t *testing.T) {
		env := newEnv(t)
		env.Mock.ExpectCall(&tg.MessagesGetForumTopicsRequest{Peer: forumPeer, Limit: 30}).ThenResult(&tg.MessagesForumTopics{
			Count:    2,
			Topics:   []tg.ForumTopicClass{topic(12, 1690000000, 90), topic(14, 1690000100, 80)},
			Messages: []tg.MessageClass{forumMsg(90, 1700000900), forumMsg(80, 1700000800)},
			Users:    allUsers, Chats: allChats,
		})
		var out topicsOut
		env.Call("list_topics", map[string]any{"chat": forumID}).Decode(&out)
		if len(out.Topics) != 2 || out.NextCursor != "" {
			t.Errorf("%d topics, cursor %q", len(out.Topics), out.NextCursor)
		}
	})

	t.Run("the creation date is the offset when the list is ordered by it or the message is missing", func(t *testing.T) {
		for name, res := range map[string]*tg.MessagesForumTopics{
			"ordered by creation": {
				OrderByCreateDate: true, Count: 40,
				Topics:   []tg.ForumTopicClass{topic(14, 1690000100, 80)},
				Messages: []tg.MessageClass{forumMsg(80, 1700000800)},
				Users:    allUsers, Chats: allChats,
			},
			// A zero offset_date would start from the top again.
			"latest message missing": {
				Count:  40,
				Topics: []tg.ForumTopicClass{topic(14, 1690000100, 80)},
				Users:  allUsers, Chats: allChats,
			},
		} {
			t.Run(name, func(t *testing.T) {
				env := newEnv(t)
				env.Mock.ExpectCall(&tg.MessagesGetForumTopicsRequest{Peer: forumPeer, Limit: 30}).ThenResult(res)
				var out topicsOut
				env.Call("list_topics", map[string]any{"chat": forumID}).Decode(&out)
				env.Mock.ExpectCall(&tg.MessagesGetForumTopicsRequest{
					Peer: forumPeer, OffsetDate: 1690000100, OffsetID: 80, OffsetTopic: 14, Limit: 30,
				}).ThenResult(&tg.MessagesForumTopics{Count: 40})
				env.Call("list_topics", map[string]any{"chat": forumID, "cursor": out.NextCursor}).RequireOK()
			})
		}
	})
}
