package readtools_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

type messagesOut struct {
	Chat       toolkit.Chat       `json:"chat"`
	Messages   []*toolkit.Message `json:"messages"`
	Total      int                `json:"total"`
	NextCursor string             `json:"next_cursor"`
	Note       string             `json:"note"`
}

var superPeerID = &tg.PeerChannel{ChannelID: 900}

// history builds the answer to a history request: messages of the supergroup
// with the given IDs (as Telegram returns them: newest first), sent one
// minute apart starting at 2023-11-14T22:13:20Z for ID 1.
func history(total int, msgIDs ...int) *tg.MessagesChannelMessages {
	res := &tg.MessagesChannelMessages{Count: total, Chats: allChats, Users: allUsers}
	for _, id := range msgIDs {
		res.Messages = append(res.Messages, text(id, superPeerID, 100, 1700000000+60*(id-1), "message "+string(rune('0'+id%10))))
	}
	return res
}

func TestGetMessagesLatest(t *testing.T) {
	env := newEnv(t)
	env.Mock.ExpectCall(&tg.MessagesGetHistoryRequest{Peer: superPeer, Limit: 3}).ThenResult(history(50, 9, 8, 7))

	var out messagesOut
	env.Call("get_messages", map[string]any{"chat": superID, "limit": 3}).Decode(&out)
	// Telegram answers newest first; the tool returns reading order.
	if got := ids(out.Messages); !slices.Equal(got, []int{7, 8, 9}) {
		t.Errorf("messages = %v, want oldest first", got)
	}
	if out.Chat.ID != -1000000000900 || out.Chat.Title != "Chatter" || out.Total != 50 {
		t.Errorf("chat %+v, total %d", out.Chat, out.Total)
	}
	m := out.Messages[0]
	if m.ChatID != -1000000000900 || m.Sender == nil || m.Sender.Name != "Alice Doe" || m.Date != "2023-11-14T22:19:20Z" || m.Text != "message 7" {
		t.Errorf("message = %+v", m)
	}
	if out.NextCursor == "" {
		t.Fatal("a full page has no next_cursor")
	}

	// The cursor continues towards older messages: before the oldest one.
	env.Mock.ExpectCall(&tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 7, Limit: 3}).ThenResult(history(50, 6, 5))
	var older messagesOut
	env.Call("get_messages", map[string]any{"chat": superID, "limit": 3, "cursor": out.NextCursor}).Decode(&older)
	if got := ids(older.Messages); !slices.Equal(got, []int{5, 6}) {
		t.Errorf("older page = %v", got)
	}
	// A page shorter than the limit is not the end of the history: Telegram
	// may return fewer messages than requested. The reading goes on until a
	// page comes back empty.
	if older.NextCursor == "" {
		t.Fatal("a short page has no next_cursor: older messages would be hidden")
	}
	env.Mock.ExpectCall(&tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 5, Limit: 3}).ThenResult(history(50))
	var end messagesOut
	env.Call("get_messages", map[string]any{"chat": superID, "limit": 3, "cursor": older.NextCursor}).Decode(&end)
	if len(end.Messages) != 0 || end.NextCursor != "" {
		t.Errorf("the empty page = %v, cursor %q", ids(end.Messages), end.NextCursor)
	}
}

// What ends a history read backwards without one more request: the complete
// list, a first page that holds every message Telegram counted, and a page
// that reaches the first message IDs.
func TestGetMessagesEndOfHistory(t *testing.T) {
	for name, answer := range map[string]tg.MessagesMessagesClass{
		"complete list": &tg.MessagesMessages{Chats: allChats, Users: allUsers, Messages: []tg.MessageClass{
			text(9, superPeerID, 100, 1700000480, "b"), text(8, superPeerID, 100, 1700000420, "a"),
		}},
		"all counted messages": history(2, 9, 8),
		"the first IDs":        history(50, 2, 1),
	} {
		t.Run(name, func(t *testing.T) {
			env := newEnv(t)
			env.Mock.ExpectCall(&tg.MessagesGetHistoryRequest{Peer: superPeer, Limit: 3}).ThenResult(answer)
			var out messagesOut
			env.Call("get_messages", map[string]any{"chat": superID, "limit": 3}).Decode(&out)
			if len(out.Messages) != 2 || out.NextCursor != "" {
				t.Errorf("messages %v, cursor %q", ids(out.Messages), out.NextCursor)
			}
		})
	}
	// An inexact count proves nothing.
	env := newEnv(t)
	inexact := history(2, 9, 8)
	inexact.Inexact = true
	env.Mock.ExpectCall(&tg.MessagesGetHistoryRequest{Peer: superPeer, Limit: 3}).ThenResult(inexact)
	var out messagesOut
	env.Call("get_messages", map[string]any{"chat": superID, "limit": 3}).Decode(&out)
	if out.NextCursor == "" {
		t.Error("an inexact count ended the history")
	}
}

// A position argument combined with a date range: messages between the
// position and the range are skipped, not taken for the end of the history.
func TestGetMessagesPositionOutsideDateRange(t *testing.T) {
	// Message 11 is sent at 22:23:20, message 30 at 22:42:20.
	t.Run("after_id before since", func(t *testing.T) {
		env := newEnv(t)
		args := map[string]any{"chat": superID, "after_id": 10, "since": "2023-11-14T22:41:20Z", "limit": 3}
		env.Mock.ExpectCall(&tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 11, AddOffset: -3, Limit: 3}).
			ThenResult(history(100, 13, 12, 11))
		var out messagesOut
		env.Call("get_messages", args).Decode(&out)
		if len(out.Messages) != 0 || out.NextCursor == "" || !strings.Contains(out.Note, "next_cursor") {
			t.Fatalf("messages %v, cursor %q, note %q: the range was not reached, the reading must go on", ids(out.Messages), out.NextCursor, out.Note)
		}
		// The cursor continues after the newest message that was skipped.
		env.Mock.ExpectCall(&tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 14, AddOffset: -3, Limit: 3}).
			ThenResult(history(100, 30, 29, 28))
		args["cursor"] = out.NextCursor
		var next messagesOut
		env.Call("get_messages", args).Decode(&next)
		if got := ids(next.Messages); !slices.Equal(got, []int{29, 30}) {
			t.Errorf("messages = %v, want the ones in the range", got)
		}
	})
	t.Run("from_start with since starts at the date", func(t *testing.T) {
		env := newEnv(t)
		env.Mock.ExpectCall(&tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetDate: 1700000599, AddOffset: -2, Limit: 2}).
			ThenResult(history(100, 12, 11))
		var out messagesOut
		env.Call("get_messages", map[string]any{"chat": superID, "from_start": true, "since": "2023-11-14T22:23:20Z", "limit": 2}).Decode(&out)
		if got := ids(out.Messages); !slices.Equal(got, []int{11, 12}) {
			t.Errorf("messages = %v", got)
		}
	})
	t.Run("before_id after until", func(t *testing.T) {
		env := newEnv(t)
		args := map[string]any{"chat": superID, "before_id": 40, "until": "2023-11-14T22:23:20Z", "limit": 3}
		env.Mock.ExpectCall(&tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 40, Limit: 3}).
			ThenResult(history(100, 39, 38, 37))
		var out messagesOut
		env.Call("get_messages", args).Decode(&out)
		if len(out.Messages) != 0 || out.NextCursor == "" {
			t.Fatalf("messages %v, cursor %q: the range was not reached, the reading must go on", ids(out.Messages), out.NextCursor)
		}
		env.Mock.ExpectCall(&tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 37, Limit: 3}).
			ThenResult(history(100, 11, 10, 9))
		args["cursor"] = out.NextCursor
		var next messagesOut
		env.Call("get_messages", args).Decode(&next)
		if got := ids(next.Messages); !slices.Equal(got, []int{9, 10}) {
			t.Errorf("messages = %v, want the ones before until", got)
		}
	})
}

// A page that does not lie before its offset would be read again and again.
func TestGetMessagesStopsWhenThePageDoesNotAdvance(t *testing.T) {
	env := newEnv(t)
	env.Mock.ExpectCall(&tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 20, Limit: 2}).ThenResult(history(100, 21, 20))
	var out messagesOut
	env.Call("get_messages", map[string]any{"chat": superID, "before_id": 20, "limit": 2}).Decode(&out)
	if out.NextCursor != "" {
		t.Error("a cursor that does not move was returned")
	}
}

// The text budget shrinks a window around a message on both sides: the
// message that was asked for stays.
func TestGetMessagesAroundKeepsTheMessage(t *testing.T) {
	env := newEnv(t)
	long := strings.Repeat("я", 25000)
	res := &tg.MessagesChannelMessages{Count: 100, Chats: allChats, Users: allUsers}
	for _, id := range []int{23, 22, 21, 20, 19, 18, 17} {
		res.Messages = append(res.Messages, text(id, superPeerID, 100, 1700000000+id, long))
	}
	env.Mock.ExpectCall(&tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 21, AddOffset: -3, Limit: 7}).ThenResult(res)
	var out messagesOut
	env.Call("get_messages", map[string]any{"chat": superID, "around_id": 20, "limit": 7}).Decode(&out)
	if got := ids(out.Messages); !slices.Equal(got, []int{20, 21}) {
		t.Errorf("messages = %v, want the message itself and what fits next to it", got)
	}
	if !strings.Contains(out.Note, "cut short") || out.NextCursor != "" {
		t.Errorf("note %q, cursor %q", out.Note, out.NextCursor)
	}
}

func TestGetMessagesPositions(t *testing.T) {
	tests := []struct {
		name string
		args map[string]any
		want *tg.MessagesGetHistoryRequest
		// answer is what Telegram returns; wantIDs what the tool shows.
		answer  []int
		wantIDs []int
		// wantNext is the request the returned cursor leads to, nil for no
		// cursor.
		wantNext *tg.MessagesGetHistoryRequest
	}{
		{
			name:     "before_id reads older messages",
			args:     map[string]any{"before_id": 20, "limit": 2},
			want:     &tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 20, Limit: 2},
			answer:   []int{19, 18},
			wantIDs:  []int{18, 19},
			wantNext: &tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 18, Limit: 2},
		},
		{
			// Position 0 of the window is the first message older than
			// offset_id, so offset_id 21 with add_offset -2 addresses the two
			// messages right after message 20.
			name:     "after_id reads newer messages",
			args:     map[string]any{"after_id": 20, "limit": 2},
			want:     &tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 21, AddOffset: -2, Limit: 2},
			answer:   []int{22, 21},
			wantIDs:  []int{21, 22},
			wantNext: &tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 23, AddOffset: -2, Limit: 2},
		},
		{
			// A short page is not the end: one more request, which comes back
			// empty, tells that nothing is newer.
			name:     "after_id at the end of the chat",
			args:     map[string]any{"after_id": 20, "limit": 5},
			want:     &tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 21, AddOffset: -5, Limit: 5},
			answer:   []int{21},
			wantIDs:  []int{21},
			wantNext: &tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 22, AddOffset: -5, Limit: 5},
		},
		{
			// With fewer newer messages than the window holds, Telegram may
			// answer with a window that reaches back to the message itself
			// and beyond. Those are not new: they are dropped, and the
			// reading ends instead of going around in circles.
			name:    "after_id ignores messages at or before it",
			args:    map[string]any{"after_id": 20, "limit": 3},
			want:    &tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 21, AddOffset: -3, Limit: 3},
			answer:  []int{21, 20, 19},
			wantIDs: []int{21},
		},
		{
			name:    "after_id with nothing new",
			args:    map[string]any{"after_id": 20, "limit": 3},
			want:    &tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 21, AddOffset: -3, Limit: 3},
			answer:  []int{20, 19, 18},
			wantIDs: []int{},
		},
		{
			// The same for a date: messages 9 and 10 are older than "since".
			name:    "since ignores messages before the date",
			args:    map[string]any{"since": "2023-11-14T22:23:20Z", "limit": 3},
			want:    &tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetDate: 1700000599, AddOffset: -3, Limit: 3},
			answer:  []int{11, 10, 9},
			wantIDs: []int{11},
		},
		{
			name:     "from_start reads the first messages",
			args:     map[string]any{"from_start": true, "limit": 2},
			want:     &tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 1, AddOffset: -2, Limit: 2},
			answer:   []int{2, 1},
			wantIDs:  []int{1, 2},
			wantNext: &tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 3, AddOffset: -2, Limit: 2},
		},
		{
			// The message itself is position 0 when offset_id is one above
			// it; half of the window lies on the newer side.
			name:    "around_id reads both sides and has no direction",
			args:    map[string]any{"around_id": 20, "limit": 4},
			want:    &tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 21, AddOffset: -2, Limit: 4},
			answer:  []int{22, 21, 20, 19},
			wantIDs: []int{19, 20, 21, 22},
		},
		{
			// 2023-11-14T22:23:20Z is the date of message 11.
			name:     "since reads forward from a date",
			args:     map[string]any{"since": "2023-11-14T22:23:20Z", "limit": 2},
			want:     &tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetDate: 1700000599, AddOffset: -2, Limit: 2},
			answer:   []int{12, 11},
			wantIDs:  []int{11, 12},
			wantNext: &tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 13, AddOffset: -2, Limit: 2},
		},
		{
			name:     "until reads backwards from a date",
			args:     map[string]any{"until": "2023-11-14T22:23:20Z", "limit": 2},
			want:     &tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetDate: 1700000599, Limit: 2},
			answer:   []int{10, 9},
			wantIDs:  []int{9, 10},
			wantNext: &tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 9, Limit: 2},
		},
		{
			// Messages 13 and 14 are past "until": they are dropped and the
			// forward reading ends.
			name: "a date range ends the reading at until",
			args: map[string]any{"since": "2023-11-14T22:23:20Z", "until": "2023-11-14T22:25:20Z", "limit": 4},
			want: &tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetDate: 1700000599, AddOffset: -4, Limit: 4},
			// IDs 11..14, dates 22:23:20 .. 22:26:20.
			answer:  []int{14, 13, 12, 11},
			wantIDs: []int{11, 12},
		},
		{
			// Reading backwards with "since": older messages are dropped and
			// the reading ends.
			name:    "since stops backward reading",
			args:    map[string]any{"before_id": 14, "since": "2023-11-14T22:24:20Z", "limit": 3},
			want:    &tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 14, Limit: 3},
			answer:  []int{13, 12, 11},
			wantIDs: []int{12, 13},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newEnv(t)
			env.Mock.ExpectCall(tt.want).ThenResult(history(100, tt.answer...))
			tt.args["chat"] = superID
			var out messagesOut
			env.Call("get_messages", tt.args).Decode(&out)
			if got := ids(out.Messages); !slices.Equal(got, tt.wantIDs) {
				t.Errorf("messages = %v, want %v", got, tt.wantIDs)
			}
			if tt.wantNext == nil {
				if out.NextCursor != "" {
					t.Error("unexpected next_cursor")
				}
				return
			}
			if out.NextCursor == "" {
				t.Fatal("no next_cursor")
			}
			env.Mock.ExpectCall(tt.wantNext).ThenResult(history(100))
			tt.args["cursor"] = out.NextCursor
			var end messagesOut
			env.Call("get_messages", tt.args).Decode(&end)
			if len(end.Messages) != 0 || end.NextCursor != "" {
				t.Errorf("an empty page: messages %v, cursor %q", ids(end.Messages), end.NextCursor)
			}
		})
	}
}

func TestGetMessagesArgumentErrors(t *testing.T) {
	env := newEnv(t)
	for name, tt := range map[string]struct {
		args map[string]any
		want string
	}{
		"no chat":           {map[string]any{}, "chat"},
		"two positions":     {map[string]any{"chat": superID, "before_id": 5, "after_id": 2}, "at most one"},
		"bad date":          {map[string]any{"chat": superID, "since": "last week"}, "since"},
		"inverted range":    {map[string]any{"chat": superID, "since": "2025-01-02", "until": "2025-01-01"}, "earlier"},
		"bad cursor":        {map[string]any{"chat": superID, "cursor": "abc"}, "next_cursor"},
		"foreign cursor":    {map[string]any{"chat": superID, "cursor": toolkit.EncodeCursor(map[string]int{"o": 5})}, "next_cursor"},
		"negative id":       {map[string]any{"chat": superID, "before_id": -5}, "positive"},
		"unknown argument":  {map[string]any{"chat": superID, "page": 2}, "page"},
		"limit of bad type": {map[string]any{"chat": superID, "limit": "ten"}, "limit"},
	} {
		t.Run(name, func(t *testing.T) {
			env.Call("get_messages", tt.args).RequireError(tt.want)
		})
	}
	// The limit is capped, not rejected.
	env.Mock.ExpectCall(&tg.MessagesGetHistoryRequest{Peer: superPeer, Limit: 100}).ThenResult(history(0))
	env.Call("get_messages", map[string]any{"chat": superID, "limit": 5000}).RequireOK()
}

func TestGetMessagesTopicAndThread(t *testing.T) {
	env := newEnv(t)
	// A forum topic is read as the replies to the message that created it.
	env.Mock.ExpectCall(&tg.MessagesGetRepliesRequest{Peer: forumPeer, MsgID: 12, OffsetID: 41, AddOffset: -2, Limit: 2}).
		ThenResult(&tg.MessagesChannelMessages{Count: 9, Chats: allChats, Users: allUsers, Messages: []tg.MessageClass{
			&tg.Message{ID: 43, FromID: &tg.PeerUser{UserID: 100}, PeerID: &tg.PeerChannel{ChannelID: 800}, Date: 1700000100, Message: "b",
				ReplyTo: &tg.MessageReplyHeader{ForumTopic: true, ReplyToMsgID: 12}},
			&tg.Message{ID: 42, FromID: &tg.PeerUser{UserID: 101}, PeerID: &tg.PeerChannel{ChannelID: 800}, Date: 1700000000, Message: "a",
				ReplyTo: &tg.MessageReplyHeader{ForumTopic: true, ReplyToMsgID: 41, ReplyToTopID: 12}},
		}})
	var out messagesOut
	env.Call("get_messages", map[string]any{"chat": forumID, "topic_id": 12, "after_id": 40, "limit": 2}).Decode(&out)
	if got := ids(out.Messages); !slices.Equal(got, []int{42, 43}) {
		t.Fatalf("messages = %v", got)
	}
	if out.Messages[0].TopicID != 12 || out.Messages[0].ReplyTo.MessageID != 41 || out.Messages[1].TopicID != 12 || out.Messages[1].ReplyTo != nil {
		t.Errorf("topic info: %+v / %+v", out.Messages[0], out.Messages[1])
	}

	// Comments of a channel post live in the discussion group.
	env.Mock.ExpectCall(&tg.MessagesGetRepliesRequest{Peer: newsPeer, MsgID: 30, Limit: 30}).
		ThenResult(&tg.MessagesChannelMessages{Count: 1, Chats: allChats, Users: allUsers, Messages: []tg.MessageClass{
			text(5, superPeerID, 101, 1700000000, "first!"),
		}})
	var thread messagesOut
	env.Call("get_thread", map[string]any{"chat": newsID, "message_id": 30}).Decode(&thread)
	if len(thread.Messages) != 1 || thread.Messages[0].ChatID != -1000000000900 || thread.Chat.ID != -1000000000700 {
		t.Errorf("thread = %+v in %+v", thread.Messages, thread.Chat)
	}

	env.Call("get_thread", map[string]any{"chat": "100", "message_id": 3}).RequireError("channels and supergroups")
	env.Call("get_thread", map[string]any{"chat": newsID}).RequireError("message_id")

	// A post without a thread (comments off, or not the first message of an
	// album) is answered like a missing message; the error must not say that
	// the post does not exist.
	env.Mock.ExpectCall(&tg.MessagesGetRepliesRequest{Peer: newsPeer, MsgID: 31, Limit: 30}).
		ThenRPCErr(tgErr(400, "MSG_ID_INVALID"))
	env.Call("get_thread", map[string]any{"chat": newsID, "message_id": 31}).RequireError("has no thread to read")
}

func TestGetMessagesKeepsWithinTextBudget(t *testing.T) {
	env := newEnv(t)
	long := strings.Repeat("я", 25000)
	res := &tg.MessagesChannelMessages{Count: 4, Chats: allChats, Users: allUsers}
	for _, id := range []int{9, 8, 7, 6} {
		res.Messages = append(res.Messages, text(id, superPeerID, 100, 1700000000+id, long))
	}
	env.Mock.ExpectCall(&tg.MessagesGetHistoryRequest{Peer: superPeer, Limit: 4}).ThenResult(res)

	var out messagesOut
	env.Call("get_messages", map[string]any{"chat": superID, "limit": 4}).Decode(&out)
	// Two messages of 25 000 characters fit into the budget; reading
	// backwards, the newest ones are kept and the cursor continues below.
	if got := ids(out.Messages); !slices.Equal(got, []int{8, 9}) {
		t.Fatalf("messages = %v, want the two newest", got)
	}
	if !strings.Contains(out.Note, "cut short") || out.NextCursor == "" {
		t.Errorf("note %q, cursor %q", out.Note, out.NextCursor)
	}
	env.Mock.ExpectCall(&tg.MessagesGetHistoryRequest{Peer: superPeer, OffsetID: 8, Limit: 4}).ThenResult(history(4))
	env.Call("get_messages", map[string]any{"chat": superID, "limit": 4, "cursor": out.NextCursor}).RequireOK()
}

func TestGetMessage(t *testing.T) {
	type getOut struct {
		Messages   []*toolkit.Message `json:"messages"`
		RepliedTo  []*toolkit.Message `json:"replied_to"`
		MissingIDs []int              `json:"missing_ids"`
	}

	t.Run("channel with a reply chain", func(t *testing.T) {
		env := newEnv(t)
		reply := func(id, to int) *tg.Message {
			m := text(id, superPeerID, 100, 1700000000+id, "m")
			if to != 0 {
				m.ReplyTo = &tg.MessageReplyHeader{ReplyToMsgID: to}
			}
			return m
		}
		env.Mock.ExpectCall(&tg.ChannelsGetMessagesRequest{
			Channel: &tg.InputChannel{ChannelID: 900, AccessHash: 1900},
			ID:      []tg.InputMessageClass{&tg.InputMessageID{ID: 30}, &tg.InputMessageID{ID: 99}},
		}).ThenResult(&tg.MessagesChannelMessages{Chats: allChats, Users: allUsers, Messages: []tg.MessageClass{
			reply(30, 20), &tg.MessageEmpty{ID: 99},
		}})
		env.Mock.ExpectCall(&tg.ChannelsGetMessagesRequest{
			Channel: &tg.InputChannel{ChannelID: 900, AccessHash: 1900},
			ID:      []tg.InputMessageClass{&tg.InputMessageID{ID: 20}},
		}).ThenResult(&tg.MessagesChannelMessages{Chats: allChats, Users: allUsers, Messages: []tg.MessageClass{reply(20, 10)}})
		env.Mock.ExpectCall(&tg.ChannelsGetMessagesRequest{
			Channel: &tg.InputChannel{ChannelID: 900, AccessHash: 1900},
			ID:      []tg.InputMessageClass{&tg.InputMessageID{ID: 10}},
		}).ThenResult(&tg.MessagesChannelMessages{Chats: allChats, Users: allUsers, Messages: []tg.MessageClass{reply(10, 0)}})

		var out getOut
		// Duplicate and invalid IDs are dropped; the chain is followed until
		// a message that is not a reply, within the allowed steps.
		env.Call("get_message", map[string]any{"chat": superID, "message_ids": []int{30, 99, 30, -1}, "reply_chain": 5}).Decode(&out)
		if got := ids(out.Messages); !slices.Equal(got, []int{30}) {
			t.Errorf("messages = %v", got)
		}
		if got := ids(out.RepliedTo); !slices.Equal(got, []int{20, 10}) {
			t.Errorf("reply chain = %v", got)
		}
		if !slices.Equal(out.MissingIDs, []int{99}) {
			t.Errorf("missing = %v", out.MissingIDs)
		}
	})

	t.Run("private chat ignores messages of other chats", func(t *testing.T) {
		env := newEnv(t)
		// Outside of channels IDs are global to the account: message 8
		// exists, but in the chat with Bob.
		expect(t, env.Mock, func(req *tg.MessagesGetMessagesRequest) {
			if len(req.ID) != 2 {
				t.Errorf("requested %d IDs", len(req.ID))
			}
		}).ThenResult(&tg.MessagesMessages{Users: allUsers, Chats: []tg.ChatClass{}, Messages: []tg.MessageClass{
			text(7, &tg.PeerUser{UserID: 100}, 0, 1700000000, "from alice"),
			text(8, &tg.PeerUser{UserID: 101}, 0, 1700000000, "from bob"),
		}})
		var out getOut
		env.Call("get_message", map[string]any{"chat": "@alice", "message_ids": []int{7, 8}}).Decode(&out)
		if got := ids(out.Messages); !slices.Equal(got, []int{7}) || !slices.Equal(out.MissingIDs, []int{8}) {
			t.Errorf("messages = %v, missing = %v", got, out.MissingIDs)
		}
	})

	t.Run("argument errors", func(t *testing.T) {
		env := newEnv(t)
		env.Call("get_message", map[string]any{"chat": superID, "message_ids": []int{}}).RequireError("message_ids")
		env.Call("get_message", map[string]any{"chat": superID, "message_ids": []int{1}, "reply_chain": 9}).RequireError("reply_chain")
		many := make([]int, 51)
		for i := range many {
			many[i] = i + 1
		}
		env.Call("get_message", map[string]any{"chat": superID, "message_ids": many}).RequireError("at most 50")
	})
}

func TestSearchMessages(t *testing.T) {
	type searchOut struct {
		Chat       *toolkit.Chat      `json:"chat"`
		Messages   []*toolkit.Message `json:"messages"`
		Total      int                `json:"total"`
		NextCursor string             `json:"next_cursor"`
	}

	t.Run("inside a chat", func(t *testing.T) {
		env := newEnv(t)
		expect(t, env.Mock, func(req *tg.MessagesSearchRequest) {
			from, ok := req.FromID.(*tg.InputPeerUser)
			if !ok || from.UserID != 100 || from.AccessHash != 1100 {
				t.Errorf("from = %+v", req.FromID)
			}
			if _, ok := req.Filter.(*tg.InputMessagesFilterPhotos); !ok {
				t.Errorf("filter = %T", req.Filter)
			}
			if req.Q != "invoice" || req.MinDate != 1735689600 || req.MaxDate != 1738368000 || req.Limit != 2 || req.OffsetID != 0 || req.TopMsgID != 0 {
				t.Errorf("unexpected request: %+v", req)
			}
			if peer, ok := req.Peer.(*tg.InputPeerChannel); !ok || peer.ChannelID != 900 {
				t.Errorf("peer = %+v", req.Peer)
			}
		}).ThenResult(history(7, 40, 31))

		var out searchOut
		env.Call("search_messages", map[string]any{
			"chat": superID, "query": " invoice ", "from": "@alice", "filter": "photo",
			"since": "2025-01-01", "until": "2025-02-01", "limit": 2,
		}).Decode(&out)
		// Search results stay newest first.
		if got := ids(out.Messages); !slices.Equal(got, []int{40, 31}) || out.Total != 7 || out.Chat.ID != -1000000000900 {
			t.Errorf("messages = %v, total %d, chat %+v", got, out.Total, out.Chat)
		}
		if out.Messages[0].Chat != nil {
			t.Error("messages of a chat search repeat the chat")
		}

		// The next page continues below the last hit.
		expect(t, env.Mock, func(req *tg.MessagesSearchRequest) {
			if req.OffsetID != 31 || req.Limit != 2 {
				t.Errorf("unexpected paging: %+v", req)
			}
		}).ThenResult(history(7))
		var last searchOut
		env.Call("search_messages", map[string]any{
			"chat": superID, "query": "invoice", "from": "@alice", "filter": "photo",
			"since": "2025-01-01", "until": "2025-02-01", "limit": 2, "cursor": out.NextCursor,
		}).Decode(&last)
		if last.NextCursor != "" {
			t.Error("an empty page has a next_cursor")
		}
	})

	t.Run("in a forum topic", func(t *testing.T) {
		env := newEnv(t)
		expect(t, env.Mock, func(req *tg.MessagesSearchRequest) {
			if top, ok := req.GetTopMsgID(); !ok || top != 12 {
				t.Errorf("top_msg_id = %d (set: %v)", top, ok)
			}
		}).ThenResult(&tg.MessagesChannelMessages{Chats: allChats, Users: allUsers})
		env.Call("search_messages", map[string]any{"chat": forumID, "query": "bug", "topic_id": 12}).RequireOK()
	})

	t.Run("all chats", func(t *testing.T) {
		env := newEnv(t)
		expect(t, env.Mock, func(req *tg.MessagesSearchGlobalRequest) {
			if req.Q != "tickets" || req.Limit != 2 || !req.GroupsOnly || req.UsersOnly || req.BroadcastsOnly ||
				req.OffsetRate != 0 || req.OffsetID != 0 {
				t.Errorf("unexpected request: %+v", req)
			}
			if _, ok := req.OffsetPeer.(*tg.InputPeerEmpty); !ok {
				t.Errorf("offset peer = %T", req.OffsetPeer)
			}
			if _, ok := req.Filter.(*tg.InputMessagesFilterEmpty); !ok {
				t.Errorf("filter = %T", req.Filter)
			}
		}).ThenResult(&tg.MessagesMessagesSlice{Count: 9, NextRate: 555, Chats: allChats, Users: allUsers, Messages: []tg.MessageClass{
			text(77, &tg.PeerChat{ChatID: 500}, 101, 1700000500, "got the tickets"),
			text(31, superPeerID, 100, 1700000100, "tickets?"),
		}})
		var out searchOut
		env.Call("search_messages", map[string]any{"query": "tickets", "chat_type": "group", "limit": 2}).Decode(&out)
		if out.Chat != nil || out.Total != 9 || len(out.Messages) != 2 {
			t.Fatalf("result = %+v", out)
		}
		// Each hit names its chat.
		if c := out.Messages[0].Chat; c == nil || c.ID != -500 || c.Name != "Family" {
			t.Errorf("chat of the first hit = %+v", c)
		}
		if c := out.Messages[1].Chat; c == nil || c.ID != -1000000000900 || c.Type != "supergroup" {
			t.Errorf("chat of the second hit = %+v", c)
		}

		// The global search pages by rate, peer and ID of the last hit.
		expect(t, env.Mock, func(req *tg.MessagesSearchGlobalRequest) {
			peer, ok := req.OffsetPeer.(*tg.InputPeerChannel)
			if !ok || peer.ChannelID != 900 || peer.AccessHash != 1900 || req.OffsetRate != 555 || req.OffsetID != 31 {
				t.Errorf("unexpected paging: %+v (peer %+v)", req, req.OffsetPeer)
			}
		}).ThenResult(&tg.MessagesMessagesSlice{Count: 9, Chats: allChats, Users: allUsers})
		env.Call("search_messages", map[string]any{"query": "tickets", "chat_type": "group", "limit": 2, "cursor": out.NextCursor}).RequireOK()
	})

	t.Run("argument errors", func(t *testing.T) {
		env := newEnv(t)
		for name, tt := range map[string]struct {
			args map[string]any
			want string
		}{
			"nothing to search":      {map[string]any{}, "query is required"},
			"nothing in chat":        {map[string]any{"chat": superID}, "nothing to search for"},
			"unknown filter":         {map[string]any{"chat": superID, "filter": "memes"}, "unknown"},
			"chat filter globally":   {map[string]any{"query": "x", "filter": "pinned"}, "only inside a chat"},
			"from without chat":      {map[string]any{"query": "x", "from": "@alice"}, "only inside a chat"},
			"chat type with chat":    {map[string]any{"query": "x", "chat": superID, "chat_type": "group"}, "chat_type"},
			"unknown chat type":      {map[string]any{"query": "x", "chat_type": "galaxy"}, "private, group or channel"},
			"telegram refuses query": {map[string]any{"query": "x", "chat": newsID}, "QUERY_TOO_SHORT"},
		} {
			t.Run(name, func(t *testing.T) {
				if name == "telegram refuses query" {
					expect[*tg.MessagesSearchRequest](t, env.Mock, nil).ThenRPCErr(tgErr(400, "QUERY_TOO_SHORT"))
				}
				env.Call("search_messages", tt.args).RequireError(tt.want)
			})
		}
	})
}

// The paging of the global search, checked against the documentation of
// messages.searchGlobal: offset_rate is "initially 0, then set to the
// next_rate parameter of messages.messagesSlice, or if that is absent, the
// date of the last returned message".
func TestSearchMessagesGlobalPaging(t *testing.T) {
	type searchOut struct {
		Messages   []*toolkit.Message `json:"messages"`
		NextCursor string             `json:"next_cursor"`
	}
	args := func(cursor string) map[string]any {
		a := map[string]any{"query": "tickets", "limit": 3}
		if cursor != "" {
			a["cursor"] = cursor
		}
		return a
	}

	t.Run("without next_rate the date of the last hit is the rate", func(t *testing.T) {
		env := newEnv(t)
		// A page shorter than the limit and without next_rate: more may follow.
		expect[*tg.MessagesSearchGlobalRequest](t, env.Mock, nil).
			ThenResult(&tg.MessagesMessagesSlice{Count: 9, Chats: allChats, Users: allUsers, Messages: []tg.MessageClass{
				text(77, &tg.PeerChat{ChatID: 500}, 101, 1700000500, "got the tickets"),
				text(31, superPeerID, 100, 1700000100, "tickets?"),
			}})
		var out searchOut
		env.Call("search_messages", args("")).Decode(&out)
		if out.NextCursor == "" {
			t.Fatal("no next_cursor: the rest of the results would be hidden")
		}
		expect(t, env.Mock, func(req *tg.MessagesSearchGlobalRequest) {
			peer, ok := req.OffsetPeer.(*tg.InputPeerChannel)
			if !ok || peer.ChannelID != 900 || peer.AccessHash != 1900 || req.OffsetRate != 1700000100 || req.OffsetID != 31 {
				t.Errorf("unexpected paging: %+v (peer %+v)", req, req.OffsetPeer)
			}
		}).ThenResult(&tg.MessagesMessagesSlice{Count: 9, Chats: allChats, Users: allUsers})
		var end searchOut
		env.Call("search_messages", args(out.NextCursor)).Decode(&end)
		if len(end.Messages) != 0 || end.NextCursor != "" {
			t.Errorf("the empty page: %d messages, cursor %q", len(end.Messages), end.NextCursor)
		}
	})

	t.Run("a chat that did not come along does not end the paging", func(t *testing.T) {
		env := newEnv(t)
		expect[*tg.MessagesSearchGlobalRequest](t, env.Mock, nil).
			ThenResult(&tg.MessagesMessagesSlice{Count: 9, NextRate: 555, Messages: []tg.MessageClass{
				text(31, &tg.PeerChannel{ChannelID: 4242}, 100, 1700000100, "tickets?"),
			}})
		var out searchOut
		env.Call("search_messages", args("")).Decode(&out)
		if out.NextCursor == "" {
			t.Fatal("no next_cursor")
		}
		expect(t, env.Mock, func(req *tg.MessagesSearchGlobalRequest) {
			peer, ok := req.OffsetPeer.(*tg.InputPeerChannel)
			if !ok || peer.ChannelID != 4242 || peer.AccessHash != 0 || req.OffsetRate != 555 || req.OffsetID != 31 {
				t.Errorf("unexpected paging: %+v (peer %+v)", req, req.OffsetPeer)
			}
		}).ThenResult(&tg.MessagesMessagesSlice{Count: 9})
		env.Call("search_messages", args(out.NextCursor)).RequireOK()
	})

	t.Run("the complete list ends the search", func(t *testing.T) {
		env := newEnv(t)
		expect[*tg.MessagesSearchGlobalRequest](t, env.Mock, nil).
			ThenResult(&tg.MessagesMessages{Chats: allChats, Users: allUsers, Messages: []tg.MessageClass{
				text(31, superPeerID, 100, 1700000100, "tickets?"),
			}})
		var out searchOut
		env.Call("search_messages", args("")).Decode(&out)
		if len(out.Messages) != 1 || out.NextCursor != "" {
			t.Errorf("%d messages, cursor %q", len(out.Messages), out.NextCursor)
		}
	})

	t.Run("the same position again ends the search", func(t *testing.T) {
		env := newEnv(t)
		answer := func() *tg.MessagesMessagesSlice {
			return &tg.MessagesMessagesSlice{Count: 9, NextRate: 555, Chats: allChats, Users: allUsers, Messages: []tg.MessageClass{
				text(31, superPeerID, 100, 1700000100, "tickets?"),
			}}
		}
		expect[*tg.MessagesSearchGlobalRequest](t, env.Mock, nil).ThenResult(answer())
		var out searchOut
		env.Call("search_messages", args("")).Decode(&out)
		expect[*tg.MessagesSearchGlobalRequest](t, env.Mock, nil).ThenResult(answer())
		var again searchOut
		env.Call("search_messages", args(out.NextCursor)).Decode(&again)
		if again.NextCursor != "" {
			t.Error("a cursor that does not move was returned")
		}
	})

	t.Run("a page cut by the text budget continues at the cut", func(t *testing.T) {
		env := newEnv(t)
		long := strings.Repeat("я", 25000)
		expect[*tg.MessagesSearchGlobalRequest](t, env.Mock, nil).
			ThenResult(&tg.MessagesMessagesSlice{Count: 9, NextRate: 555, Chats: allChats, Users: allUsers, Messages: []tg.MessageClass{
				text(77, &tg.PeerChat{ChatID: 500}, 101, 1700000500, long),
				text(50, &tg.PeerChat{ChatID: 500}, 101, 1700000400, long),
				text(31, superPeerID, 100, 1700000100, long),
			}})
		var out searchOut
		env.Call("search_messages", args("")).Decode(&out)
		if got := ids(out.Messages); !slices.Equal(got, []int{77, 50}) {
			t.Fatalf("messages = %v", got)
		}
		// next_rate belongs to message 31, which was not returned.
		expect(t, env.Mock, func(req *tg.MessagesSearchGlobalRequest) {
			peer, ok := req.OffsetPeer.(*tg.InputPeerChat)
			if !ok || peer.ChatID != 500 || req.OffsetRate != 1700000400 || req.OffsetID != 50 {
				t.Errorf("unexpected paging: %+v (peer %+v)", req, req.OffsetPeer)
			}
		}).ThenResult(&tg.MessagesMessagesSlice{Count: 9})
		env.Call("search_messages", args(out.NextCursor)).RequireOK()
	})
}

// Inside a chat a page shorter than the limit does not end the search.
func TestSearchMessagesShortPage(t *testing.T) {
	env := newEnv(t)
	expect[*tg.MessagesSearchRequest](t, env.Mock, nil).ThenResult(history(7, 40, 31))
	var out messagesOut
	env.Call("search_messages", map[string]any{"chat": superID, "query": "invoice", "limit": 5}).Decode(&out)
	if out.NextCursor == "" {
		t.Fatal("a short page has no next_cursor although 7 messages match")
	}
	expect(t, env.Mock, func(req *tg.MessagesSearchRequest) {
		if req.OffsetID != 31 {
			t.Errorf("offset_id = %d", req.OffsetID)
		}
	}).ThenResult(history(7, 20))
	var next messagesOut
	env.Call("search_messages", map[string]any{"chat": superID, "query": "invoice", "limit": 5, "cursor": out.NextCursor}).Decode(&next)
	if got := ids(next.Messages); !slices.Equal(got, []int{20}) {
		t.Errorf("messages = %v", got)
	}
}

func TestGetPinnedMessages(t *testing.T) {
	env := newEnv(t)
	expect(t, env.Mock, func(req *tg.MessagesSearchRequest) {
		if _, ok := req.Filter.(*tg.InputMessagesFilterPinned); !ok || req.Q != "" || req.Limit != 20 {
			t.Errorf("unexpected request: %+v", req)
		}
	}).ThenResult(history(2, 15, 3))
	var out messagesOut
	env.Call("get_pinned_messages", map[string]any{"chat": superID}).Decode(&out)
	if got := ids(out.Messages); !slices.Equal(got, []int{15, 3}) {
		t.Errorf("pinned = %v", got)
	}
}

func TestGetMessageLink(t *testing.T) {
	env := newEnv(t)
	env.Mock.ExpectCall(&tg.ChannelsExportMessageLinkRequest{
		Channel: &tg.InputChannel{ChannelID: 700, AccessHash: 1700}, ID: 30, Thread: true,
	}).ThenResult(&tg.ExportedMessageLink{Link: "https://t.me/news/30", HTML: "<a/>"})
	var out struct {
		Link string `json:"link"`
	}
	env.Call("get_message_link", map[string]any{"chat": "@news", "message_id": 30, "thread": true}).Decode(&out)
	if out.Link != "https://t.me/news/30" {
		t.Errorf("link = %q", out.Link)
	}
	env.Call("get_message_link", map[string]any{"chat": "-500", "message_id": 3}).RequireError("channels and supergroups")
}

func TestListScheduledMessages(t *testing.T) {
	env := newEnv(t)
	env.Mock.ExpectCall(&tg.MessagesGetScheduledHistoryRequest{Peer: alicePeer}).ThenResult(&tg.MessagesMessages{
		Users: allUsers, Chats: []tg.ChatClass{},
		Messages: []tg.MessageClass{
			&tg.Message{ID: 2, Out: true, FromScheduled: true, PeerID: &tg.PeerUser{UserID: 100}, Date: 1900000500, Message: "later"},
			&tg.Message{ID: 1, Out: true, FromScheduled: true, PeerID: &tg.PeerUser{UserID: 100}, Date: 1900000100, Message: "sooner"},
		},
	})
	var out struct {
		Messages []*toolkit.Message `json:"messages"`
		Total    int                `json:"total"`
	}
	env.Call("list_scheduled_messages", map[string]any{"chat": "100"}).Decode(&out)
	if got := ids(out.Messages); !slices.Equal(got, []int{1, 2}) || out.Total != 2 {
		t.Errorf("scheduled = %v, total %d; want soonest first", got, out.Total)
	}
}
