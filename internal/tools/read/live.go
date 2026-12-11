package readtools

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gotd/td/constant"
	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

const (
	defaultUpdates = 50
	maxUpdates     = 200
	// updateScan bounds how many buffered events one call looks through.
	updateScan = 1000

	defaultWait = 25 * time.Second
	// maxWait keeps wait_for_messages below the 60 second request timeout
	// many MCP clients apply to a tool call.
	maxWait = 55 * time.Second
	// maxWaitMessages caps the messages one wait returns.
	maxWaitMessages = 20
)

// processEpoch identifies this run of the daemon in update cursors. Event
// sequence numbers restart with the daemon, so a cursor from an earlier run
// must not be compared with them.
var processEpoch = time.Now().UnixNano()

func registerLiveTools(r *toolkit.Registry) {
	toolkit.Register(r, readSpec("get_updates", "Get recent updates",
		`Get what happened in the account since a point in time, without waiting: new messages, edited messages, deletions, and changes of the reactions or buttons of a message ("reactions_or_buttons_changed": its text is the same as before) that Telegram delivered while the tgmcp server was running. Call it without "cursor" to get the most recent events and a "next_cursor"; pass that cursor in the next call to get only what happened since. Optionally restrict it to one chat. Events are in the order they arrived, oldest first. "time" is when the message was sent or edited (for a deletion and for "missed_updates": when the server learned of it), so an event that Telegram delivered late, after a reconnect, has an earlier time than the events before it. An event of kind "missed_updates" means that Telegram skipped updates and they could not be fetched afterwards: messages, edits and deletions from before it may be missing in this list, for the chat in "chat_id" or, without one, for private chats and basic groups ("note" then says so too); read the chat with get_messages. The server keeps only a limited number of recent events in memory and none from before it started: to read history use get_messages, and to see which chats have unread messages use list_chats with "unread_only".`),
		getUpdates)

	wait := readSpec("wait_for_messages", "Wait for new messages",
		`Wait until a new incoming message arrives, then return it (with any others that arrived together). Use it to wait for a reply after sending a message, or to watch a chat. It returns as soon as a message arrives or when "timeout_seconds" pass (then "timed_out" is true and "messages" is empty) — call it again with the returned "next_cursor" to keep waiting without missing anything. If messages may have been missed after all, because Telegram skipped updates or the server's buffer of recent events overflowed in between, "note" says so: then check the chat with get_messages. Pass "chat" to wait for messages of one chat only. Messages sent by the account itself are ignored. To be sure not to miss a reply that comes very quickly, take a "next_cursor" from get_updates before sending and pass it here as "cursor".`)
	// A wait is not a read that can be repeated with the same result, and it
	// runs for up to maxWait.
	wait.Idempotent = false
	wait.Timeout = maxWait + 30*time.Second
	toolkit.Register(r, wait, waitForMessages)
}

// kindMinorChange is the kind of an update that changed only the reactions
// or the buttons of a message, not its content.
const kindMinorChange = "reactions_or_buttons_changed"

// Update is an event of an account.
type Update struct {
	// Kind is "new_message", "edited_message", "deleted_messages",
	// "missed_updates" or kindMinorChange.
	Kind string `json:"kind"`
	// Time is when it happened: when the message was sent or edited. Telegram
	// does not date a deletion, and "missed_updates" is something the server
	// found out: these carry the time the server learned of them. See
	// core.Event.Time.
	Time string `json:"time"`
	// Message is the new or edited message.
	Message *toolkit.Message `json:"message,omitempty"`
	// DeletedMessageIDs are the IDs of deleted messages. ChatID is their chat
	// when it is a channel or supergroup; for private chats and basic groups
	// Telegram does not tell where messages were deleted.
	//
	// For "missed_updates" ChatID is the channel or supergroup whose updates
	// are missing; without it they are those of private chats and basic
	// groups. The note of the result says it in words.
	DeletedMessageIDs []int `json:"deleted_message_ids,omitempty"`
	ChatID            int64 `json:"chat_id,omitempty"`
}

// maxSkippedChats is how many chats a note about skipped updates names.
const maxSkippedChats = 10

// skippedUpdates collects the events of kind core.EventGap of one call, to
// tell the model in one sentence what may be missing. After a long time
// offline there is such an event for every busy chat, so they are not
// explained one by one.
type skippedUpdates struct {
	// chats are the chat IDs of the channels and supergroups.
	chats []int64
	// common: updates of private chats and basic groups are missing.
	common bool
}

// add takes the chat of an event of kind core.EventGap, see eventChat.
func (s *skippedUpdates) add(chatID int64) {
	switch {
	case chatID == 0:
		s.common = true
	case !slices.Contains(s.chats, chatID):
		s.chats = append(s.chats, chatID)
	}
}

// note returns the sentence for the model, empty if nothing was skipped. It
// is the only way the model learns that what it got is not complete, so it
// says where the complete data is.
func (s skippedUpdates) note() string {
	if len(s.chats) == 0 && !s.common {
		return ""
	}
	var of []string
	for i, id := range s.chats {
		if i == maxSkippedChats {
			of = append(of, fmt.Sprintf("%d more chats", len(s.chats)-i))
			break
		}
		of = append(of, fmt.Sprintf("chat %d", id))
	}
	hint := "get_messages has the full history of a chat."
	if s.common {
		of = append(of, "private chats and basic groups (it does not say which)")
		hint += ` list_chats with "unread_only" shows the chats with unread messages.`
	}
	return "Telegram skipped updates of " + strings.Join(of, ", ") + " and they could not be fetched afterwards: " +
		"messages, edits and deletions may be missing here. " + hint
}

// updatesCursor is the position in the event feed of an account.
type updatesCursor struct {
	Epoch   int64  `json:"e"`
	Account string `json:"a"`
	Seq     uint64 `json:"s"`
}

// position resolves the cursor argument of the live tools against the feed.
// It returns the sequence number to read after; fresh is true when there is
// no usable cursor (none given, or one from before a restart or from another
// account, which stale reports).
func position(acc core.Account, cursor string, latest uint64) (after uint64, fresh, stale bool, err error) {
	if cursor == "" {
		return latest, true, false, nil
	}
	var cur updatesCursor
	if err := toolkit.DecodeCursor(cursor, &cur); err != nil {
		return 0, false, false, err
	}
	if cur.Epoch != processEpoch || cur.Account != acc.ID() || cur.Seq > latest {
		return latest, true, true, nil
	}
	return cur.Seq, false, false, nil
}

func encodePosition(acc core.Account, seq uint64) string {
	return toolkit.EncodeCursor(updatesCursor{Epoch: processEpoch, Account: acc.ID(), Seq: seq})
}

// latestSeq returns the sequence number of the newest buffered event.
func latestSeq(feed core.EventFeed) uint64 {
	_, latest := feed.Since(0, 1)
	return latest
}

// eventChat returns the chat ID an event belongs to, 0 if unknown.
func eventChat(e core.Event) int64 {
	if e.Kind == core.EventDeletedMessage || e.Kind == core.EventGap {
		if e.ChannelID != 0 {
			return toolkit.ChannelChatID(e.ChannelID)
		}
		return 0
	}
	return toolkit.PeerID(messagePeer(e.Message))
}

// inChat reports whether an event belongs to the results of a call that asked
// for one chat.
func inChat(e core.Event, chatID int64) bool {
	if e.Kind == core.EventGap && e.ChannelID == 0 {
		// Updates of private chats and basic groups are missing, Telegram does
		// not say of which: it can be this chat, unless it is a channel or
		// supergroup, whose updates are a sequence of their own.
		return !constant.TDLibPeerID(chatID).IsChannel()
	}
	return eventChat(e) == chatID
}

func renderUpdate(ctx context.Context, acc core.Account, e core.Event) (Update, bool) {
	u := Update{Kind: string(e.Kind), Time: e.Time.UTC().Format(time.RFC3339)}
	switch e.Kind {
	case core.EventNewMessage, core.EventEditedMessage:
		u.Message = renderEventMessage(ctx, acc, e)
		if u.Message == nil {
			return Update{}, false
		}
		// Telegram reports a change of reactions or of the buttons as an
		// edit that the apps do not show as one. On the real server one edit
		// of a message followed by three reaction changes came as four
		// edits: calling them all "edited" would tell the model that the
		// text changed four times.
		if msg, ok := e.Message.(*tg.Message); ok && e.Kind == core.EventEditedMessage && msg.EditHide {
			u.Kind = kindMinorChange
		}
	case core.EventDeletedMessage:
		u.DeletedMessageIDs = e.DeletedIDs
		u.ChatID = eventChat(e)
	case core.EventGap:
		// What it means is said once for all of them, in the note of the
		// result.
		u.ChatID = eventChat(e)
	default:
		return Update{}, false
	}
	return u, true
}

// renderEventMessage describes the message of an event, naming its chat.
func renderEventMessage(ctx context.Context, acc core.Account, e core.Event) *toolkit.Message {
	m := toolkit.RenderMessage(ctx, acc, e.Message, e.Entities)
	if m != nil {
		m.Chat = toolkit.RenderPeerRef(messagePeer(e.Message), e.Entities, acc.Self())
	}
	return m
}

type getUpdatesIn struct {
	toolkit.AccountArg
	Cursor string `json:"cursor,omitempty" jsonschema:"The next_cursor of a previous get_updates or wait_for_messages call: return only what happened after it. Omit to get the most recent events."`
	Chat   string `json:"chat,omitempty" jsonschema:"Only events of this chat, as a string: a chat ID from another tool (e.g. '-1001234567890'), '@username', a t.me link, a contact's phone number, or 'me'."`
	Limit  int    `json:"limit,omitempty" jsonschema:"Maximum number of events to return: 1-200, default 50."`
}

type getUpdatesOut struct {
	// Updates are the events, oldest first.
	Updates []Update `json:"updates"`
	// NextCursor is the position after the returned events: pass it to the
	// next call. It is always present.
	NextCursor string `json:"next_cursor"`
	// HasMore: more events are waiting after NextCursor.
	HasMore bool `json:"has_more,omitempty"`
	// Note tells when events may have been missed.
	Note string `json:"note,omitempty"`
}

func getUpdates(ctx context.Context, c *toolkit.Call, in getUpdatesIn) (getUpdatesOut, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return getUpdatesOut{}, err
	}
	var chatID int64
	if in.Chat != "" {
		peer, err := c.Peer(ctx, acc, in.Chat)
		if err != nil {
			return getUpdatesOut{}, err
		}
		chatID = int64(peer.TDLibPeerID())
	}
	limit := toolkit.Limit(in.Limit, defaultUpdates, maxUpdates)
	feed := acc.Events()
	latest := latestSeq(feed)
	after, fresh, stale, err := position(acc, in.Cursor, latest)
	if err != nil {
		return getUpdatesOut{}, err
	}
	out := getUpdatesOut{Updates: []Update{}}
	if stale {
		out.Note = "The cursor is from before the tgmcp server restarted (or from another account), so events in between are unknown. These are the most recent events; use list_chats and get_messages to catch up."
	}
	if fresh {
		// No position yet: show the tail of the buffer.
		after = 0
		if latest > updateScan {
			after = latest - updateScan
		}
	}

	events, _ := feed.Since(after, updateScan)
	if !fresh && len(events) > 0 && events[0].Seq > after+1 {
		out.Note = "Some events after the cursor are no longer in the server's buffer and were skipped. Use list_chats and get_messages to catch up."
	}
	reached := after
	for _, e := range events {
		if !fresh && len(out.Updates) == limit {
			out.HasMore = true
			break
		}
		reached = e.Seq
		if chatID != 0 && !inChat(e, chatID) {
			continue
		}
		if u, ok := renderUpdate(ctx, acc, e); ok {
			out.Updates = append(out.Updates, u)
		}
	}
	if fresh {
		// The most recent events were asked for: keep the newest ones.
		if len(out.Updates) > limit {
			out.Updates = out.Updates[len(out.Updates)-limit:]
		}
		reached = max(reached, latest)
	} else if !out.HasMore && reached < latest {
		// The scan stopped at its bound before reaching the newest event.
		out.HasMore = true
	}
	var skipped skippedUpdates
	for _, u := range out.Updates {
		if u.Kind == string(core.EventGap) {
			skipped.add(u.ChatID)
		}
	}
	out.Note = joinNotes(out.Note, skipped.note())
	out.NextCursor = encodePosition(acc, reached)
	return out, nil
}

// joinNotes puts two notes of a result together; either may be empty.
func joinNotes(a, b string) string {
	return strings.TrimSpace(a + " " + b)
}

type waitIn struct {
	toolkit.AccountArg
	Chat           string `json:"chat,omitempty" jsonschema:"Wait only for messages of this chat, as a string: a chat ID from another tool (e.g. '-1001234567890'), '@username', a t.me link, a contact's phone number, or 'me'. Omit to wait for a message in any chat."`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"How long to wait at most: 1-55 seconds, default 25."`
	Cursor         string `json:"cursor,omitempty" jsonschema:"The next_cursor of a previous wait_for_messages or get_updates call: also return messages that arrived since then. Omit to wait only for messages that arrive from now on."`
}

type waitOut struct {
	// Messages are the new incoming messages, oldest first; empty on timeout.
	Messages []*toolkit.Message `json:"messages"`
	// TimedOut: nothing arrived in time.
	TimedOut bool `json:"timed_out,omitempty"`
	// NextCursor is the position after the returned messages: pass it to the
	// next call to continue without missing anything. It is always present.
	NextCursor string `json:"next_cursor"`
	// Note tells when messages may have been missed.
	Note string `json:"note,omitempty"`
}

func waitForMessages(ctx context.Context, c *toolkit.Call, in waitIn) (waitOut, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return waitOut{}, err
	}
	var chatID int64
	if in.Chat != "" {
		peer, err := c.Peer(ctx, acc, in.Chat)
		if err != nil {
			return waitOut{}, err
		}
		chatID = int64(peer.TDLibPeerID())
	}
	timeout := defaultWait
	switch {
	case in.TimeoutSeconds < 0:
		return waitOut{}, toolkit.UserError("timeout_seconds must be between 1 and %d", int(maxWait.Seconds()))
	case in.TimeoutSeconds > 0:
		timeout = min(time.Duration(in.TimeoutSeconds)*time.Second, maxWait)
	}
	feed := acc.Events()
	after, fresh, stale, err := position(acc, in.Cursor, latestSeq(feed))
	if err != nil {
		return waitOut{}, err
	}
	out := waitOut{Messages: []*toolkit.Message{}}
	if stale {
		out.Note = "The cursor is from before the tgmcp server restarted (or from another account): messages that arrived in between are not included. Check the chat with get_messages."
	}
	// checkGap: the first look at the feed tells whether events right after
	// the cursor were already dropped from the buffer.
	checkGap := !fresh
	// skipped are the updates Telegram did not deliver. They do not end the
	// wait, like the other reasons for a note: the awaited message can still
	// come.
	var skipped skippedUpdates

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		// Look at everything that arrived; the feed wakes up for any event,
		// so keep waiting until a matching message shows up.
		events, latest := feed.Since(after, updateScan)
		if checkGap && len(events) > 0 && events[0].Seq > after+1 {
			out.Note = "Some events after the cursor are no longer in the server's buffer, so messages may have been missed. Check the chat with get_messages."
		}
		checkGap = false
		for _, e := range events {
			after = e.Seq
			if chatID != 0 && !inChat(e, chatID) {
				continue
			}
			if e.Kind == core.EventGap {
				skipped.add(eventChat(e))
				continue
			}
			if !isIncoming(e) {
				continue
			}
			if m := renderEventMessage(ctx, acc, e); m != nil {
				out.Messages = append(out.Messages, m)
			}
			if len(out.Messages) == maxWaitMessages {
				break
			}
		}
		if len(out.Messages) > 0 {
			break
		}
		if after < latest && len(events) > 0 {
			// More is buffered than one scan covers.
			continue
		}
		if _, err := feed.Wait(waitCtx, after); err != nil {
			if ctx.Err() != nil {
				// The call itself was canceled or hit its own limit.
				return waitOut{}, ctx.Err()
			}
			if waitCtx.Err() != nil {
				out.TimedOut = true
				break
			}
			// The account stopped while waiting.
			return waitOut{}, err
		}
	}
	out.Note = joinNotes(out.Note, skipped.note())
	out.NextCursor = encodePosition(acc, after)
	return out, nil
}

// isIncoming reports whether an event is a new message from someone else.
func isIncoming(e core.Event) bool {
	if e.Kind != core.EventNewMessage {
		return false
	}
	switch m := e.Message.(type) {
	case *tg.Message:
		return !m.Out
	case *tg.MessageService:
		return !m.Out
	}
	return false
}
