package readtools_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
	readtools "github.com/lubluniky/tgmcp-one/internal/tools/read"
)

type updatesOut struct {
	Updates    []readtools.Update `json:"updates"`
	NextCursor string             `json:"next_cursor"`
	HasMore    bool               `json:"has_more"`
	Note       string             `json:"note"`
}

type waitOut struct {
	Messages   []*toolkit.Message `json:"messages"`
	TimedOut   bool               `json:"timed_out"`
	NextCursor string             `json:"next_cursor"`
	Note       string             `json:"note"`
}

var eventEntities = toolkit.EntitiesFrom(allUsers, allChats)

// newMessage builds a "new message" event.
func newMessage(m *tg.Message) core.Event {
	return core.Event{Kind: core.EventNewMessage, Message: m, Entities: eventEntities}
}

func TestGetUpdates(t *testing.T) {
	env := newEnv(t)
	feed := env.Account.Feed()

	// Nothing happened yet: an empty list and a cursor to come back with.
	var empty updatesOut
	env.Call("get_updates", nil).Decode(&empty)
	if len(empty.Updates) != 0 || empty.NextCursor == "" {
		t.Fatalf("updates = %+v, cursor %q", empty.Updates, empty.NextCursor)
	}

	feed.Push(newMessage(text(1, &tg.PeerUser{UserID: 100}, 0, 1700000000, "hi")))
	feed.Push(newMessage(text(5, superPeerID, 101, 1700000001, "in the group")))
	edited := text(1, &tg.PeerUser{UserID: 100}, 0, 1700000000, "hi!")
	edited.EditDate = 1700000050
	feed.Push(core.Event{Kind: core.EventEditedMessage, Message: edited, Entities: eventEntities})
	feed.Push(core.Event{Kind: core.EventDeletedMessage, DeletedIDs: []int{5, 6}, ChannelID: 900})
	feed.Push(core.Event{Kind: core.EventDeletedMessage, DeletedIDs: []int{1}})

	var out updatesOut
	env.Call("get_updates", map[string]any{"cursor": empty.NextCursor}).Decode(&out)
	if len(out.Updates) != 5 || out.HasMore {
		t.Fatalf("got %d updates (has_more %v), want 5", len(out.Updates), out.HasMore)
	}
	first := out.Updates[0]
	if first.Kind != "new_message" || first.Message.Text != "hi" || first.Message.Chat == nil || first.Message.Chat.Name != "Alice Doe" || first.Time == "" {
		t.Errorf("first update = %+v (%+v)", first, first.Message)
	}
	if u := out.Updates[2]; u.Kind != "edited_message" || u.Message.Text != "hi!" || u.Message.EditDate == "" {
		t.Errorf("edit = %+v", u)
	}
	if u := out.Updates[3]; u.Kind != "deleted_messages" || !slices.Equal(u.DeletedMessageIDs, []int{5, 6}) || u.ChatID != -1000000000900 {
		t.Errorf("deletion in a supergroup = %+v", u)
	}
	if u := out.Updates[4]; u.ChatID != 0 || !slices.Equal(u.DeletedMessageIDs, []int{1}) {
		t.Errorf("deletion in a private chat = %+v", u)
	}

	// Nothing new after the returned cursor.
	var again updatesOut
	env.Call("get_updates", map[string]any{"cursor": out.NextCursor}).Decode(&again)
	if len(again.Updates) != 0 || again.NextCursor != out.NextCursor {
		t.Errorf("repeated call returned %d updates, cursor changed: %v", len(again.Updates), again.NextCursor != out.NextCursor)
	}

	t.Run("pages by limit", func(t *testing.T) {
		var page updatesOut
		env.Call("get_updates", map[string]any{"cursor": empty.NextCursor, "limit": 2}).Decode(&page)
		if len(page.Updates) != 2 || !page.HasMore {
			t.Fatalf("page = %d updates, has_more %v", len(page.Updates), page.HasMore)
		}
		var rest updatesOut
		env.Call("get_updates", map[string]any{"cursor": page.NextCursor, "limit": 10}).Decode(&rest)
		if len(rest.Updates) != 3 || rest.HasMore || rest.Updates[0].Kind != "edited_message" {
			t.Errorf("rest = %+v", rest.Updates)
		}
	})

	t.Run("filter by chat", func(t *testing.T) {
		var page updatesOut
		env.Call("get_updates", map[string]any{"cursor": empty.NextCursor, "chat": superID}).Decode(&page)
		// The message and the deletion in the supergroup; the deletion
		// without a chat cannot be attributed and is left out.
		if len(page.Updates) != 2 || page.Updates[0].Message.ID != 5 || page.Updates[1].Kind != "deleted_messages" {
			t.Errorf("updates of the chat = %+v", page.Updates)
		}
	})

	t.Run("without a cursor the most recent events are returned", func(t *testing.T) {
		var page updatesOut
		env.Call("get_updates", map[string]any{"limit": 2}).Decode(&page)
		if len(page.Updates) != 2 || page.Updates[0].Kind != "deleted_messages" || page.Updates[1].ChatID != 0 {
			t.Errorf("recent updates = %+v", page.Updates)
		}
		if page.NextCursor != out.NextCursor {
			t.Error("the cursor does not point at the end of the feed")
		}
	})

	t.Run("cursor of another account or a previous run", func(t *testing.T) {
		other, _ := env.AddAccount(core.AccountInfo{ID: "work", UserID: 2})
		other.Feed().Push(newMessage(text(9, &tg.PeerUser{UserID: 100}, 0, 1700000000, "elsewhere")))
		var page updatesOut
		env.Call("get_updates", map[string]any{"account": "work", "cursor": out.NextCursor}).Decode(&page)
		if !strings.Contains(page.Note, "restarted") || len(page.Updates) != 1 || page.Updates[0].Message.ID != 9 {
			t.Errorf("note %q, updates %+v", page.Note, page.Updates)
		}
		env.Call("get_updates", map[string]any{"cursor": "zzz"}).RequireError("next_cursor")
	})
}

func TestGetUpdatesReportsLostEvents(t *testing.T) {
	env := newEnv(t)
	var start updatesOut
	env.Call("get_updates", nil).Decode(&start)

	// The fake feed keeps the 1000 newest events: the first 5 of these are
	// gone by the time the cursor is used.
	for i := 1; i <= 1005; i++ {
		env.Account.Feed().Push(newMessage(text(i, &tg.PeerUser{UserID: 100}, 0, 1700000000, "m")))
	}
	var out updatesOut
	env.Call("get_updates", map[string]any{"cursor": start.NextCursor, "limit": 3}).Decode(&out)
	if len(out.Updates) != 3 || out.Updates[0].Message.ID != 6 || !out.HasMore {
		t.Errorf("got %d updates starting at %d, has_more %v", len(out.Updates), out.Updates[0].Message.ID, out.HasMore)
	}
	if !strings.Contains(out.Note, "skipped") {
		t.Errorf("note = %q, want a warning about lost events", out.Note)
	}
}

func TestWaitForMessages(t *testing.T) {
	t.Run("returns when a message arrives", func(t *testing.T) {
		env := newEnv(t)
		feed := env.Account.Feed()
		go func() {
			time.Sleep(150 * time.Millisecond)
			// Events that do not count: an own message, an edit, a message
			// of another chat. Then the awaited one.
			own := text(1, &tg.PeerUser{UserID: 100}, 0, 1700000000, "my question")
			own.Out = true
			feed.Push(newMessage(own))
			feed.Push(core.Event{Kind: core.EventEditedMessage, Message: text(1, &tg.PeerUser{UserID: 100}, 0, 1700000000, "edited"), Entities: eventEntities})
			feed.Push(newMessage(text(7, superPeerID, 101, 1700000001, "noise")))
			time.Sleep(100 * time.Millisecond)
			feed.Push(newMessage(text(2, &tg.PeerUser{UserID: 100}, 0, 1700000002, "the answer")))
		}()

		start := time.Now()
		var out waitOut
		env.Call("wait_for_messages", map[string]any{"chat": "@alice", "timeout_seconds": 20}).Decode(&out)
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Errorf("returned after %v, want right after the message", elapsed)
		}
		if out.TimedOut || len(out.Messages) != 1 || out.Messages[0].Text != "the answer" || out.Messages[0].Chat.ID != 100 {
			t.Fatalf("result = %+v", out)
		}

		// The cursor continues after the returned message: nothing is
		// reported twice, and a message that arrives between two waits is
		// not lost.
		feed.Push(newMessage(text(3, &tg.PeerUser{UserID: 100}, 0, 1700000003, "one more")))
		var next waitOut
		env.Call("wait_for_messages", map[string]any{"chat": "@alice", "timeout_seconds": 20, "cursor": out.NextCursor}).Decode(&next)
		if len(next.Messages) != 1 || next.Messages[0].ID != 3 {
			t.Errorf("second wait = %+v", next.Messages)
		}
	})

	t.Run("times out", func(t *testing.T) {
		env := newEnv(t)
		env.Account.Feed().Push(newMessage(text(1, &tg.PeerUser{UserID: 100}, 0, 1700000000, "old")))
		start := time.Now()
		var out waitOut
		// Messages from before the call do not count without a cursor.
		env.Call("wait_for_messages", map[string]any{"timeout_seconds": 1}).Decode(&out)
		if elapsed := time.Since(start); elapsed < 900*time.Millisecond || elapsed > 10*time.Second {
			t.Errorf("waited %v, want about 1s", elapsed)
		}
		if !out.TimedOut || len(out.Messages) != 0 || out.NextCursor == "" {
			t.Errorf("result = %+v", out)
		}
	})

	t.Run("cursor from get_updates catches a quick reply", func(t *testing.T) {
		env := newEnv(t)
		var before updatesOut
		env.Call("get_updates", nil).Decode(&before)
		// The reply arrives before the wait starts.
		env.Account.Feed().Push(newMessage(text(4, &tg.PeerUser{UserID: 100}, 0, 1700000000, "quick")))
		var out waitOut
		env.Call("wait_for_messages", map[string]any{"cursor": before.NextCursor, "timeout_seconds": 5}).Decode(&out)
		if out.TimedOut || len(out.Messages) != 1 || out.Messages[0].Text != "quick" {
			t.Errorf("result = %+v", out)
		}
	})

	t.Run("argument errors", func(t *testing.T) {
		env := newEnv(t)
		env.Call("wait_for_messages", map[string]any{"timeout_seconds": -1}).RequireError("timeout_seconds")
		env.Call("wait_for_messages", map[string]any{"cursor": "???"}).RequireError("next_cursor")
	})
}

// wait_for_messages promises to continue "without missing anything": when
// events after its cursor were already dropped from the buffer, it must say
// so, like get_updates.
func TestWaitForMessagesReportsLostEvents(t *testing.T) {
	env := newEnv(t)
	var start updatesOut
	env.Call("get_updates", nil).Decode(&start)

	// The fake feed keeps the 1000 newest events: the first 5 of these are
	// gone by the time the cursor is used.
	for i := 1; i <= 1005; i++ {
		env.Account.Feed().Push(newMessage(text(i, &tg.PeerUser{UserID: 100}, 0, 1700000000, "m")))
	}
	var out waitOut
	env.Call("wait_for_messages", map[string]any{"cursor": start.NextCursor, "timeout_seconds": 5}).Decode(&out)
	if len(out.Messages) == 0 || out.Messages[0].ID != 6 {
		t.Fatalf("messages = %v", ids(out.Messages))
	}
	if !strings.Contains(out.Note, "missed") {
		t.Errorf("note = %q, want a warning about lost events", out.Note)
	}

	// Without a gap there is no warning.
	env.Account.Feed().Push(newMessage(text(2000, &tg.PeerUser{UserID: 100}, 0, 1700000000, "m")))
	var latest updatesOut
	env.Call("get_updates", nil).Decode(&latest)
	env.Account.Feed().Push(newMessage(text(2001, &tg.PeerUser{UserID: 100}, 0, 1700000000, "m")))
	var next waitOut
	env.Call("wait_for_messages", map[string]any{"cursor": latest.NextCursor, "timeout_seconds": 5}).Decode(&next)
	if len(next.Messages) != 1 || next.Note != "" {
		t.Errorf("messages %v, note %q", ids(next.Messages), next.Note)
	}
}

// gap builds the event that tells that Telegram skipped updates: of a channel
// or supergroup, or with 0 of the private chats and basic groups.
func gap(channelID int64) core.Event {
	return core.Event{Kind: core.EventGap, ChannelID: channelID}
}

// Telegram can skip updates for good. The feed then holds an event in their
// place, and get_updates must say in plain words that the list is not
// complete and where the complete data is: otherwise the model takes what it
// got for everything that happened.
func TestGetUpdatesReportsSkippedUpdates(t *testing.T) {
	env := newEnv(t)
	feed := env.Account.Feed()
	var start updatesOut
	env.Call("get_updates", nil).Decode(&start)

	feed.Push(newMessage(text(1, &tg.PeerUser{UserID: 100}, 0, 1700000000, "before")))
	feed.Push(gap(900))
	feed.Push(gap(0))
	feed.Push(newMessage(text(2, &tg.PeerUser{UserID: 100}, 0, 1700000001, "after")))

	kinds := func(updates []readtools.Update) []string {
		out := make([]string, len(updates))
		for i, u := range updates {
			out[i] = u.Kind
		}
		return out
	}

	var out updatesOut
	env.Call("get_updates", map[string]any{"cursor": start.NextCursor}).Decode(&out)
	if got := kinds(out.Updates); !slices.Equal(got, []string{"new_message", "missed_updates", "missed_updates", "new_message"}) {
		t.Fatalf("kinds = %v", got)
	}
	// The events say where in the list something is missing, and for which
	// chat if Telegram tells.
	inChannel, common := out.Updates[1], out.Updates[2]
	if inChannel.ChatID != -1000000000900 || inChannel.Time == "" || inChannel.Message != nil {
		t.Errorf("skipped updates of a supergroup = %+v", inChannel)
	}
	if common.ChatID != 0 || common.Time == "" {
		t.Errorf("skipped updates of unknown chats = %+v", common)
	}
	// The note says what they mean and what to do.
	for _, want := range []string{
		"Telegram skipped", "chat -1000000000900", "private chats and basic groups", "may be missing", "get_messages", "unread_only",
	} {
		if !strings.Contains(out.Note, want) {
			t.Errorf("note %q does not say %q", out.Note, want)
		}
	}

	// With a chat filter the event shows up where it can concern the chat.
	// Updates of private chats and basic groups are one sequence, in which
	// Telegram does not name the chat; a channel or supergroup has its own.
	for chat, want := range map[string]struct {
		kinds   []string
		note    string
		notNote string
	}{
		superID:  {[]string{"missed_updates"}, "chat -1000000000900", "private chats"},
		"@alice": {[]string{"new_message", "missed_updates", "new_message"}, "private chats and basic groups", "-1000000000900"},
		"-500":   {[]string{"missed_updates"}, "private chats and basic groups", "-1000000000900"},
		newsID:   {[]string{}, "", "Telegram skipped"},
	} {
		var page updatesOut
		env.Call("get_updates", map[string]any{"cursor": start.NextCursor, "chat": chat}).Decode(&page)
		if got := kinds(page.Updates); !slices.Equal(got, want.kinds) {
			t.Errorf("chat %s: kinds = %v, want %v", chat, got, want.kinds)
		}
		if !strings.Contains(page.Note, want.note) || strings.Contains(page.Note, want.notNote) {
			t.Errorf("chat %s: note = %q", chat, page.Note)
		}
	}

	// Without skipped updates there is no note.
	feed.Push(newMessage(text(3, &tg.PeerUser{UserID: 100}, 0, 1700000002, "later")))
	var rest updatesOut
	env.Call("get_updates", map[string]any{"cursor": out.NextCursor}).Decode(&rest)
	if len(rest.Updates) != 1 || rest.Note != "" {
		t.Errorf("after the gaps: %d updates, note %q", len(rest.Updates), rest.Note)
	}

	// The tools tell the model about the event before it meets one.
	for _, tool := range env.ToolDefinitions(toolkit.Principal{TokenID: "t", Name: "reader", Access: core.AccessRead}) {
		switch tool.Name {
		case "get_updates":
			if !strings.Contains(tool.Description, `"missed_updates"`) || !strings.Contains(tool.Description, "get_messages") {
				t.Errorf("get_updates does not describe skipped updates: %q", tool.Description)
			}
		case "wait_for_messages":
			if !strings.Contains(tool.Description, "Telegram skipped updates") || !strings.Contains(tool.Description, "get_messages") {
				t.Errorf("wait_for_messages does not describe skipped updates: %q", tool.Description)
			}
		}
	}
}

// wait_for_messages returns only messages, so skipped updates are reported in
// its note: the awaited message may be among them.
func TestWaitForMessagesReportsSkippedUpdates(t *testing.T) {
	env := newEnv(t)
	feed := env.Account.Feed()
	var start updatesOut
	env.Call("get_updates", nil).Decode(&start)

	feed.Push(gap(900))
	feed.Push(gap(900))
	feed.Push(gap(0))
	feed.Push(newMessage(text(1, &tg.PeerUser{UserID: 100}, 0, 1700000000, "hi")))
	feed.Push(newMessage(text(2, &tg.PeerChannel{ChannelID: 700}, 0, 1700000001, "news")))

	var out waitOut
	env.Call("wait_for_messages", map[string]any{"cursor": start.NextCursor, "timeout_seconds": 5}).Decode(&out)
	if out.TimedOut || !slices.Equal(ids(out.Messages), []int{1, 2}) {
		t.Fatalf("messages = %v, timed out %v", ids(out.Messages), out.TimedOut)
	}
	for _, want := range []string{"Telegram skipped", "chat -1000000000900", "private chats and basic groups", "get_messages"} {
		if !strings.Contains(out.Note, want) {
			t.Errorf("note %q does not say %q", out.Note, want)
		}
	}
	if strings.Count(out.Note, "-1000000000900") != 1 {
		t.Errorf("note names a chat more than once: %q", out.Note)
	}

	// A wait for one chat is told only what can concern that chat.
	var ofNews waitOut
	env.Call("wait_for_messages", map[string]any{"cursor": start.NextCursor, "chat": newsID, "timeout_seconds": 5}).Decode(&ofNews)
	if !slices.Equal(ids(ofNews.Messages), []int{2}) || ofNews.Note != "" {
		t.Errorf("channel: messages %v, note %q", ids(ofNews.Messages), ofNews.Note)
	}
	var ofAlice waitOut
	env.Call("wait_for_messages", map[string]any{"cursor": start.NextCursor, "chat": "@alice", "timeout_seconds": 5}).Decode(&ofAlice)
	if !slices.Equal(ids(ofAlice.Messages), []int{1}) ||
		!strings.Contains(ofAlice.Note, "private chats and basic groups") || strings.Contains(ofAlice.Note, "-1000000000900") {
		t.Errorf("private chat: messages %v, note %q", ids(ofAlice.Messages), ofAlice.Note)
	}

	// Nothing was skipped after the returned cursor: no note.
	feed.Push(newMessage(text(3, &tg.PeerUser{UserID: 100}, 0, 1700000002, "again")))
	var next waitOut
	env.Call("wait_for_messages", map[string]any{"cursor": out.NextCursor, "timeout_seconds": 5}).Decode(&next)
	if !slices.Equal(ids(next.Messages), []int{3}) || next.Note != "" {
		t.Errorf("messages %v, note %q", ids(next.Messages), next.Note)
	}

	// After a long time offline many chats are affected at once: the note
	// stays short.
	for id := int64(1); id <= 12; id++ {
		feed.Push(gap(id))
	}
	feed.Push(newMessage(text(4, &tg.PeerUser{UserID: 100}, 0, 1700000003, "and again")))
	var many waitOut
	env.Call("wait_for_messages", map[string]any{"cursor": next.NextCursor, "timeout_seconds": 5}).Decode(&many)
	if !slices.Equal(ids(many.Messages), []int{4}) ||
		!strings.Contains(many.Note, "chat -1000000000010, 2 more chats and") || strings.Contains(many.Note, "-1000000000011") {
		t.Errorf("messages %v, note %q", ids(many.Messages), many.Note)
	}

	// Skipped updates alone do not end the wait, but the model is told when
	// the wait ends, and only once.
	t.Run("without a message", func(t *testing.T) {
		env := newEnv(t)
		var start updatesOut
		env.Call("get_updates", nil).Decode(&start)
		env.Account.Feed().Push(gap(900))

		began := time.Now()
		var out waitOut
		env.Call("wait_for_messages", map[string]any{"cursor": start.NextCursor, "chat": superID, "timeout_seconds": 1}).Decode(&out)
		if elapsed := time.Since(began); elapsed < 900*time.Millisecond {
			t.Errorf("returned after %v, want the full second", elapsed)
		}
		if !out.TimedOut || len(out.Messages) != 0 || !strings.Contains(out.Note, "chat -1000000000900") {
			t.Errorf("result = %+v", out)
		}
		var again waitOut
		env.Call("wait_for_messages", map[string]any{"cursor": out.NextCursor, "chat": superID, "timeout_seconds": 1}).Decode(&again)
		if !again.TimedOut || again.Note != "" {
			t.Errorf("second wait = %+v", again)
		}
	})
}

// The time of an update is the time of the event, which the feed takes from
// the message: an update that Telegram delivers late must not look as if it
// had just happened.
func TestGetUpdatesShowsTheTimeOfTheEvent(t *testing.T) {
	env := newEnv(t)
	feed := env.Account.Feed()
	var start updatesOut
	env.Call("get_updates", nil).Decode(&start)

	sent := time.Unix(1700000000, 0)
	late := newMessage(text(1, &tg.PeerUser{UserID: 100}, 0, int(sent.Unix()), "sent an hour before it arrived"))
	late.Time = sent
	feed.Push(late)
	feed.Push(core.Event{Kind: core.EventDeletedMessage, DeletedIDs: []int{1}})

	var out updatesOut
	env.Call("get_updates", map[string]any{"cursor": start.NextCursor}).Decode(&out)
	if len(out.Updates) != 2 {
		t.Fatalf("got %d updates, want 2", len(out.Updates))
	}
	if u := out.Updates[0]; u.Time != "2023-11-14T22:13:20Z" || u.Time != u.Message.Date {
		t.Errorf("time of a message = %q, its date %q", u.Time, u.Message.Date)
	}
	// Telegram does not date a deletion: the time is when the server learned
	// of it.
	deleted, err := time.Parse(time.RFC3339, out.Updates[1].Time)
	if err != nil || time.Since(deleted) > time.Minute || time.Since(deleted) < -time.Minute {
		t.Errorf("time of a deletion = %q (%v)", out.Updates[1].Time, err)
	}
	for _, tool := range env.ToolDefinitions(toolkit.Principal{TokenID: "t", Name: "reader", Access: core.AccessRead}) {
		if tool.Name == "get_updates" && !strings.Contains(tool.Description, `"time" is when the message was sent or edited`) {
			t.Errorf("get_updates does not say what \"time\" is: %q", tool.Description)
		}
	}
}

// A change of reactions (or of the buttons) arrives as an edit that the apps
// hide. It must not be reported as an edit of the text.
func TestGetUpdatesNamesReactionChanges(t *testing.T) {
	env := newEnv(t)
	feed := env.Account.Feed()

	var start updatesOut
	env.Call("get_updates", nil).Decode(&start)

	edited := text(1, &tg.PeerUser{UserID: 100}, 0, 1700000000, "hi!")
	edited.EditDate = 1700000050
	feed.Push(core.Event{Kind: core.EventEditedMessage, Message: edited, Entities: eventEntities})
	reacted := text(1, &tg.PeerUser{UserID: 100}, 0, 1700000000, "hi!")
	reacted.EditDate, reacted.EditHide = 1700000060, true
	feed.Push(core.Event{Kind: core.EventEditedMessage, Message: reacted, Entities: eventEntities})

	var out updatesOut
	env.Call("get_updates", map[string]any{"cursor": start.NextCursor}).Decode(&out)
	if len(out.Updates) != 2 {
		t.Fatalf("got %d updates, want 2", len(out.Updates))
	}
	if u := out.Updates[0]; u.Kind != "edited_message" || u.Message.EditDate == "" {
		t.Errorf("edit = %+v", u)
	}
	if u := out.Updates[1]; u.Kind != "reactions_or_buttons_changed" || u.Message.EditDate != "" {
		t.Errorf("reaction change = %+v", u)
	}
}
