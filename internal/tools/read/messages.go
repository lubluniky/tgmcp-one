package readtools

import (
	"context"
	"slices"
	"sort"

	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

func registerMessageTools(r *toolkit.Registry) {
	toolkit.Register(r, readSpec("get_messages", "Read chat history",
		`Read the messages of one chat. Without position arguments it returns the latest messages. Messages are always returned oldest first (in reading order), each with ID, date, sender, text as Markdown (an article-like "rich" post is rendered as text too, with its media named in place), media description, reply/forward info, reactions and buttons.
Position (use at most one): "before_id" reads the messages older than a message; "after_id" reads the ones newer than it (e.g. the "last_read_message_id" of list_chats to read what is unread); "around_id" reads a message with its surroundings; "from_start": true reads from the very first message. "since" and "until" limit the result to a date range; with only "since" reading starts at that date and goes forward. "topic_id" restricts a forum to one topic.
"next_cursor" continues in the direction of the call: towards older messages by default, towards newer ones for "after_id", "since" and "from_start". The history ends only when no "next_cursor" is returned: a page can hold fewer messages than "limit", or none, and still have one. To find messages by words, sender or media type use search_messages instead of paging through the history.`),
		getMessages)

	toolkit.Register(r, readSpec("get_message", "Get messages by ID",
		`Get specific messages of a chat by their IDs (up to 50), in full. Use it to look at a message referenced by another one ("reply_to", a pinned message, a link) or to refresh a message (new reactions, edited text, current buttons). With "reply_chain" it also returns the messages each one replies to, following the chain upwards for that many steps, so a reply can be understood in context. IDs that do not exist in the chat are listed in "missing_ids".`),
		getMessage)

	toolkit.Register(r, readSpec("get_thread", "Read replies or comments",
		`Read the replies to one message: the comments under a channel post, or a reply thread in a supergroup. Pass the chat and the ID of the message that starts the thread (for comments: the channel and the post ID; the comments themselves live in the channel's discussion group and carry its chat ID). Paging works exactly as in get_messages: latest replies by default, oldest first inside the page, "from_start": true to read from the first reply. For a forum topic use get_messages with "topic_id" instead.`),
		getThread)

	toolkit.Register(r, readSpec("get_message_link", "Get message link",
		`Get the t.me link of a message in a channel or supergroup, to show it to the user or to reference the message elsewhere. Links to messages of private chats and basic groups do not exist. The link of a private channel or group only works for its members.`),
		getMessageLink)

	toolkit.Register(r, readSpec("list_scheduled_messages", "List scheduled messages",
		`List the messages the account has scheduled for later sending in a chat, soonest first. Their "date" is when they will be sent. Scheduled messages have their own IDs, valid only for tools that deal with scheduled messages.`),
		listScheduledMessages)
}

// historyArgs are the paging arguments shared by get_messages and get_thread.
type historyArgs struct {
	Limit     int    `json:"limit,omitempty" jsonschema:"Maximum number of messages to return: 1-100, default 30."`
	BeforeID  int    `json:"before_id,omitempty" jsonschema:"Return messages older than the message with this ID."`
	AfterID   int    `json:"after_id,omitempty" jsonschema:"Return messages newer than the message with this ID, continuing forward in time."`
	AroundID  int    `json:"around_id,omitempty" jsonschema:"Return the message with this ID together with the messages just before and after it."`
	FromStart bool   `json:"from_start,omitempty" jsonschema:"Start from the oldest message and continue forward in time."`
	Since     string `json:"since,omitempty" jsonschema:"Only messages sent at or after this time: RFC 3339 (e.g. '2025-03-01T12:00:00Z') or a date ('2025-03-01', UTC)."`
	Until     string `json:"until,omitempty" jsonschema:"Only messages sent before this time: RFC 3339 or a date (UTC)."`
	Cursor    string `json:"cursor,omitempty" jsonschema:"The next_cursor of the previous call, to continue in the same direction. Keep the other arguments the same."`
}

// historyCursor is the paging state of a history: read on before or after a
// message ID.
type historyCursor struct {
	Before int `json:"b,omitempty"`
	After  int `json:"a,omitempty"`
}

// window is a resolved request for a slice of a history. Telegram addresses
// a history as a list sorted from newest to oldest: position 0 is the first
// message older than the offset (by ID or by date), negative positions are
// the messages at or after it, and a request returns limit messages starting
// at position addOffset.
type window struct {
	offsetID, offsetDate int
	addOffset, limit     int
	// forward: the caller reads towards newer messages.
	forward bool
	// afterID, when reading forward from a message, is that message's ID:
	// only newer messages belong to the result.
	afterID int
	// around: a window on both sides of a message; it has no direction.
	// aroundID is that message.
	around   bool
	aroundID int
	// since and until clip the result by date (Unix time, 0 for none).
	since, until int
}

func (a historyArgs) window() (window, error) {
	w := window{limit: toolkit.Limit(a.Limit, defaultPage, maxPage)}
	since, err := toolkit.ParseTime("since", a.Since)
	if err != nil {
		return w, err
	}
	until, err := toolkit.ParseTime("until", a.Until)
	if err != nil {
		return w, err
	}
	if !since.IsZero() {
		w.since = int(since.Unix())
	}
	if !until.IsZero() {
		w.until = int(until.Unix())
	}
	if w.since != 0 && w.until != 0 && w.since >= w.until {
		return w, toolkit.UserError("\"since\" must be earlier than \"until\"")
	}
	positions := 0
	for _, set := range []bool{a.BeforeID != 0, a.AfterID != 0, a.AroundID != 0, a.FromStart} {
		if set {
			positions++
		}
	}
	if positions > 1 {
		return w, toolkit.UserError("use at most one of \"before_id\", \"after_id\", \"around_id\" and \"from_start\"")
	}
	if a.BeforeID < 0 || a.AfterID < 0 || a.AroundID < 0 {
		return w, toolkit.UserError("message IDs are positive numbers")
	}

	if a.Cursor != "" {
		var cur historyCursor
		if err := toolkit.DecodeCursor(a.Cursor, &cur); err != nil {
			return w, err
		}
		switch {
		case cur.After != 0:
			w.forwardFrom(cur.After)
		case cur.Before != 0:
			w.offsetID = cur.Before
		default:
			return w, toolkit.UserError("cursor is invalid: pass the \"next_cursor\" value returned by the previous call of this tool unchanged")
		}
		return w, nil
	}
	switch {
	case a.BeforeID != 0:
		w.offsetID = a.BeforeID
	case a.AfterID != 0:
		w.forwardFrom(a.AfterID)
	case a.FromStart && w.since == 0:
		w.forwardFrom(0)
	case a.AroundID != 0:
		// Position 0 is the message itself; half of the window is newer.
		w.offsetID, w.addOffset, w.around, w.aroundID = a.AroundID+1, -(w.limit / 2), true, a.AroundID
	case w.since != 0:
		// Start at the date and read forward.
		w.offsetDate, w.addOffset, w.forward = offsetBefore(w.since), -w.limit, true
	case w.until != 0:
		w.offsetDate = offsetBefore(w.until)
	}
	return w, nil
}

// offsetBefore returns the offset date that splits a history right before
// the given time.
//
// Telegram puts a message sent exactly at the offset date on the older side
// (seen on the real server: the offset behaves as "date <= offset"). So with
// the time itself a message sent at "since" would be left out, although the
// range includes it, and one sent at "until" would be fetched only to be
// dropped, leaving the page a message short. The second before the time
// splits where the arguments promise: "since" inclusive, "until" exclusive.
func offsetBefore(date int) int {
	return max(date-1, 1)
}

// forwardFrom positions the window on the messages right after the one with
// the given ID.
func (w *window) forwardFrom(id int) {
	w.offsetID, w.addOffset, w.forward, w.afterID = id+1, -w.limit, true, id
}

// MessagesResult is a page of messages of one chat.
type MessagesResult struct {
	// Chat is the chat the messages were read from.
	Chat *toolkit.Chat `json:"chat"`
	// Messages are in reading order: oldest first.
	Messages []*toolkit.Message `json:"messages"`
	// Total is the number of messages in the chat, topic or thread, when
	// Telegram tells it.
	Total      int    `json:"total,omitempty"`
	NextCursor string `json:"next_cursor,omitempty"`
	// Note tells when the page was cut short.
	Note string `json:"note,omitempty"`
}

// historyFetcher requests one window of a history.
type historyFetcher func(ctx context.Context, w window) (tg.MessagesMessagesClass, error)

// readHistory fetches a window and builds the page.
func readHistory(ctx context.Context, acc core.Account, peer peers.Peer, w window, fetch historyFetcher) (MessagesResult, error) {
	res, err := fetch(ctx, w)
	if err != nil {
		return MessagesResult{}, err
	}
	page := unpackMessages(res)
	out := MessagesResult{Chat: toolkit.RenderPeer(peer), Total: page.total}

	// Telegram returns newest first. A page shorter than the limit does not
	// mean that the history ends (see messagePage.hasMore); what ends it is
	// told by the page itself.
	//
	// Reading forward asks for the window right after a message or a date.
	// When fewer newer messages exist than the window holds, the answer may
	// reach back to messages at or before that point: they are not part of
	// the result, and seeing one means the newest message was reached.
	//
	// Messages outside of the date range are dropped. Those on the far side
	// of the range end the reading; those on the near side (a position
	// argument that lies before "since" when reading forward, or after
	// "until" when reading backwards) are only skipped, and the cursor moves
	// on past them.
	raw := page.messages
	first := w.offsetID == 0 && w.offsetDate == 0
	more := page.hasMore(first && !w.forward)
	var newest, oldest int
	clipped := raw[:0:0]
	for _, m := range raw {
		id, date := messageID(m), messageDate(m)
		newest = max(newest, id)
		if oldest == 0 || id < oldest {
			oldest = id
		}
		switch {
		case w.forward && w.afterID != 0 && id <= w.afterID:
			more = false
		case w.since != 0 && date != 0 && date < w.since:
			// Reading backwards, or forward from this very date: nothing
			// further is in the range.
			if !w.forward || w.offsetDate != 0 {
				more = false
			}
		case w.until != 0 && date != 0 && date >= w.until:
			if w.forward {
				more = false
			}
		default:
			clipped = append(clipped, m)
		}
	}
	// Message IDs start at 1: a page read backwards whose newest message has
	// an ID within the limit leaves nothing older to ask for.
	if !w.forward && !w.around && newest <= w.limit {
		more = false
	}
	msgs := toolkit.RenderMessages(ctx, acc, clipped, page.entities)
	slices.Reverse(msgs)

	// Keep the page within the text budget, dropping from the far end of the
	// reading direction so that the cursor continues without a gap. A window
	// around a message keeps that message and shrinks on both sides.
	cut := false
	switch {
	case w.around:
		if from, to := fitAround(msgs, w.aroundID); to-from < len(msgs) {
			msgs, cut = msgs[from:to], true
		}
	case w.forward:
		if keep := fitBudget(msgs); keep < len(msgs) {
			msgs, cut = msgs[:keep], true
		}
	default:
		slices.Reverse(msgs)
		if keep := fitBudget(msgs); keep < len(msgs) {
			msgs, cut = msgs[:keep], true
		}
		slices.Reverse(msgs)
	}
	out.Messages = msgs

	switch {
	case w.around:
		if cut {
			out.Note = "The window was cut short because the messages are long; use \"before_id\" or \"after_id\" with the first or last message ID to see more."
		}
	case cut:
		out.Note = "The page was cut short because the messages are long; continue with next_cursor."
		if w.forward {
			out.NextCursor = toolkit.EncodeCursor(historyCursor{After: msgs[len(msgs)-1].ID})
		} else {
			out.NextCursor = toolkit.EncodeCursor(historyCursor{Before: msgs[0].ID})
		}
	case !more:
	case w.forward:
		out.NextCursor = toolkit.EncodeCursor(historyCursor{After: newest})
	case w.offsetID != 0 && oldest >= w.offsetID:
		// The page does not lie before its offset: stop instead of repeating it.
	default:
		out.NextCursor = toolkit.EncodeCursor(historyCursor{Before: oldest})
	}
	if out.NextCursor != "" && len(msgs) == 0 {
		out.Note = "No message of this page is in the requested date range; the range has not been reached yet, continue with next_cursor."
	}
	return out, nil
}

type getMessagesIn struct {
	toolkit.AccountArg
	Chat    string `json:"chat" jsonschema:"Chat to read, as a string: a chat ID from another tool (e.g. '-1001234567890'), '@username', a t.me link, a contact's phone number, or 'me' for Saved Messages."`
	TopicID int    `json:"topic_id,omitempty" jsonschema:"In a forum, read only this topic: a topic ID from list_topics."`
	historyArgs
}

func getMessages(ctx context.Context, c *toolkit.Call, in getMessagesIn) (MessagesResult, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return MessagesResult{}, err
	}
	peer, err := c.Peer(ctx, acc, in.Chat)
	if err != nil {
		return MessagesResult{}, err
	}
	w, err := in.window()
	if err != nil {
		return MessagesResult{}, err
	}
	if in.TopicID != 0 {
		return readHistory(ctx, acc, peer, w, repliesFetcher(acc, peer, in.TopicID))
	}
	return readHistory(ctx, acc, peer, w, chatFetcher(acc, peer))
}

// chatFetcher reads the history of a chat.
func chatFetcher(acc core.Account, peer peers.Peer) historyFetcher {
	return func(ctx context.Context, w window) (tg.MessagesMessagesClass, error) {
		return acc.API().MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
			Peer:       peer.InputPeer(),
			OffsetID:   w.offsetID,
			OffsetDate: w.offsetDate,
			AddOffset:  w.addOffset,
			Limit:      w.limit,
		})
	}
}

// NewMessages is a page of a chat read forward from a known position.
type NewMessages struct {
	Chat *toolkit.Chat
	// Messages are in reading order: oldest first.
	Messages []*toolkit.Message
	// UpTo is the ID to pass as afterID to read on, 0 if nothing was read.
	UpTo int
	// More tells that newer messages are waiting after UpTo.
	More bool
}

// LatestID returns the ID of the newest message of a chat, 0 if it is empty.
func LatestID(ctx context.Context, acc core.Account, peer peers.Peer) (int, error) {
	w, err := historyArgs{Limit: 1}.window()
	if err != nil {
		return 0, err
	}
	res, err := chatFetcher(acc, peer)(ctx, w)
	if err != nil {
		return 0, err
	}
	latest := 0
	for _, m := range unpackMessages(res).messages {
		latest = max(latest, messageID(m))
	}
	return latest, nil
}

// ReadAfter reads the messages of a chat newer than the message afterID, for
// tools that keep a position in a chat themselves. With afterID 0 it reads
// from the first message of the chat. limit is bounded as in get_messages.
func ReadAfter(ctx context.Context, acc core.Account, peer peers.Peer, afterID, limit int) (NewMessages, error) {
	w, err := historyArgs{AfterID: afterID, FromStart: afterID == 0, Limit: limit}.window()
	if err != nil {
		return NewMessages{}, err
	}
	res, err := readHistory(ctx, acc, peer, w, chatFetcher(acc, peer))
	if err != nil {
		return NewMessages{}, err
	}
	out := NewMessages{Chat: res.Chat, Messages: res.Messages}
	for _, m := range res.Messages {
		out.UpTo = max(out.UpTo, m.ID)
	}
	if w.forward && res.NextCursor != "" {
		var cur historyCursor
		if err := toolkit.DecodeCursor(res.NextCursor, &cur); err != nil {
			return NewMessages{}, err
		}
		out.UpTo, out.More = cur.After, true
	}
	return out, nil
}

// repliesFetcher reads the thread that starts at a message: a forum topic,
// the comments of a channel post or a reply thread.
func repliesFetcher(acc core.Account, peer peers.Peer, rootID int) historyFetcher {
	return func(ctx context.Context, w window) (tg.MessagesMessagesClass, error) {
		return acc.API().MessagesGetReplies(ctx, &tg.MessagesGetRepliesRequest{
			Peer:       peer.InputPeer(),
			MsgID:      rootID,
			OffsetID:   w.offsetID,
			OffsetDate: w.offsetDate,
			AddOffset:  w.addOffset,
			Limit:      w.limit,
		})
	}
}

type getThreadIn struct {
	toolkit.AccountArg
	Chat      string `json:"chat" jsonschema:"Chat that holds the message, as a string: a chat ID from another tool (e.g. '-1001234567890'), '@username' or a t.me link. For comments this is the channel."`
	MessageID int    `json:"message_id" jsonschema:"ID of the message that starts the thread: the channel post, or the first message of a reply thread."`
	historyArgs
}

func getThread(ctx context.Context, c *toolkit.Call, in getThreadIn) (MessagesResult, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return MessagesResult{}, err
	}
	peer, err := c.Peer(ctx, acc, in.Chat)
	if err != nil {
		return MessagesResult{}, err
	}
	if in.MessageID <= 0 {
		return MessagesResult{}, toolkit.UserError("message_id is required: the ID of the post or message whose replies to read")
	}
	if _, ok := peer.(peers.Channel); !ok {
		return MessagesResult{}, toolkit.UserError("threads exist only in channels and supergroups; in this chat, follow \"reply_to\" with get_message instead")
	}
	w, err := in.window()
	if err != nil {
		return MessagesResult{}, err
	}
	out, err := readHistory(ctx, acc, peer, w, repliesFetcher(acc, peer, in.MessageID))
	if tgerr.Is(err, "MSG_ID_INVALID") {
		// Telegram answers a message without a thread like a message that
		// does not exist (seen on the real server for the second photo of an
		// album). "No such message" would send the model looking for another
		// ID of a post it has just read.
		return out, toolkit.UserError("message %d has no thread to read: nobody replied to it, comments are turned off for the post, or it is not the first message of an album (only that one carries the comments). If the ID may be wrong, check it with get_message. Do not retry with the same ID.", in.MessageID)
	}
	return out, err
}

type getMessageIn struct {
	toolkit.AccountArg
	Chat       string `json:"chat" jsonschema:"Chat that holds the messages, as a string: a chat ID from another tool (e.g. '-1001234567890'), '@username', a t.me link, a contact's phone number, or 'me'."`
	MessageIDs []int  `json:"message_ids" jsonschema:"IDs of the messages to get, 1 to 50."`
	ReplyChain int    `json:"reply_chain,omitempty" jsonschema:"Also return the messages these reply to, following replies upwards this many steps: 0-5, default 0."`
}

type getMessageOut struct {
	Chat *toolkit.Chat `json:"chat"`
	// Messages are the requested messages, in the order of message_ids.
	Messages []*toolkit.Message `json:"messages"`
	// RepliedTo holds the messages of the reply chains, nearest first. Find
	// the parent of a message by its reply_to.message_id.
	RepliedTo []*toolkit.Message `json:"replied_to,omitempty"`
	// MissingIDs are requested IDs that do not exist in the chat (wrong ID
	// or deleted message).
	MissingIDs []int `json:"missing_ids,omitempty"`
}

const (
	maxMessageIDs = 50
	maxReplyChain = 5
)

func getMessage(ctx context.Context, c *toolkit.Call, in getMessageIn) (getMessageOut, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return getMessageOut{}, err
	}
	peer, err := c.Peer(ctx, acc, in.Chat)
	if err != nil {
		return getMessageOut{}, err
	}
	ids := uniquePositive(in.MessageIDs)
	switch {
	case len(ids) == 0:
		return getMessageOut{}, toolkit.UserError("message_ids is required: pass 1 to %d positive message IDs", maxMessageIDs)
	case len(ids) > maxMessageIDs:
		return getMessageOut{}, toolkit.UserError("too many message IDs: pass at most %d per call", maxMessageIDs)
	case in.ReplyChain < 0 || in.ReplyChain > maxReplyChain:
		return getMessageOut{}, toolkit.UserError("reply_chain must be between 0 and %d", maxReplyChain)
	}

	found, err := fetchMessages(ctx, acc, peer, ids)
	if err != nil {
		return getMessageOut{}, err
	}
	out := getMessageOut{Chat: toolkit.RenderPeer(peer), Messages: make([]*toolkit.Message, 0, len(ids))}
	have := map[int]bool{}
	for _, id := range ids {
		if m := found[id]; m != nil {
			out.Messages = append(out.Messages, m)
			have[id] = true
		} else {
			out.MissingIDs = append(out.MissingIDs, id)
		}
	}

	// Follow replies upwards, one request per step.
	level := out.Messages
	for step := 0; step < in.ReplyChain; step++ {
		var parents []int
		for _, m := range level {
			// A reply into another chat cannot be followed from here.
			if m.ReplyTo == nil || m.ReplyTo.MessageID == 0 || m.ReplyTo.ChatID != 0 || have[m.ReplyTo.MessageID] {
				continue
			}
			have[m.ReplyTo.MessageID] = true
			parents = append(parents, m.ReplyTo.MessageID)
		}
		if len(parents) == 0 {
			break
		}
		found, err := fetchMessages(ctx, acc, peer, parents)
		if err != nil {
			return getMessageOut{}, err
		}
		level = level[:0:0]
		for _, id := range parents {
			if m := found[id]; m != nil {
				level = append(level, m)
			}
		}
		out.RepliedTo = append(out.RepliedTo, level...)
	}
	return out, nil
}

// uniquePositive returns the positive IDs without duplicates, in order.
func uniquePositive(ids []int) []int {
	seen := make(map[int]bool, len(ids))
	out := make([]int, 0, len(ids))
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// fetchMessages gets messages of a chat by ID and returns the ones that
// exist, by ID.
func fetchMessages(ctx context.Context, acc core.Account, peer peers.Peer, ids []int) (map[int]*toolkit.Message, error) {
	page, err := fetchRawMessages(ctx, acc, peer, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[int]*toolkit.Message, len(page.messages))
	for _, m := range toolkit.RenderMessages(ctx, acc, page.messages, page.entities) {
		out[m.ID] = m
	}
	return out, nil
}

// fetchRawMessages gets messages of a chat by ID. The result holds only
// messages that exist and belong to the chat.
func fetchRawMessages(ctx context.Context, acc core.Account, peer peers.Peer, ids []int) (messagePage, error) {
	input := make([]tg.InputMessageClass, len(ids))
	for i, id := range ids {
		input[i] = &tg.InputMessageID{ID: id}
	}
	var (
		res tg.MessagesMessagesClass
		err error
	)
	if channel, ok := peer.(peers.Channel); ok {
		res, err = acc.API().ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{Channel: channel.InputChannel(), ID: input})
	} else {
		res, err = acc.API().MessagesGetMessages(ctx, input)
	}
	if err != nil {
		return messagePage{}, err
	}
	page := unpackMessages(res)
	// Outside of channels message IDs are per account, not per chat: a valid
	// ID may belong to another chat, and must not be shown as part of this
	// one.
	chatID := int64(peer.TDLibPeerID())
	kept := page.messages[:0:0]
	for _, m := range page.messages {
		if _, empty := m.(*tg.MessageEmpty); !empty && m != nil && toolkit.PeerID(messagePeer(m)) == chatID {
			kept = append(kept, m)
		}
	}
	page.messages = kept
	return page, nil
}

type getMessageLinkIn struct {
	toolkit.AccountArg
	Chat      string `json:"chat" jsonschema:"The channel or supergroup, as a string: a chat ID from another tool (e.g. '-1001234567890'), '@username' or a t.me link."`
	MessageID int    `json:"message_id" jsonschema:"ID of the message to link to."`
	Thread    bool   `json:"thread,omitempty" jsonschema:"For a message inside a reply or comment thread: make the link open the thread."`
}

type getMessageLinkOut struct {
	Link string `json:"link"`
}

func getMessageLink(ctx context.Context, c *toolkit.Call, in getMessageLinkIn) (getMessageLinkOut, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return getMessageLinkOut{}, err
	}
	peer, err := c.Peer(ctx, acc, in.Chat)
	if err != nil {
		return getMessageLinkOut{}, err
	}
	channel, ok := peer.(peers.Channel)
	if !ok {
		return getMessageLinkOut{}, toolkit.UserError("only messages of channels and supergroups have links; this chat is a private chat or a basic group")
	}
	if in.MessageID <= 0 {
		return getMessageLinkOut{}, toolkit.UserError("message_id is required: the ID of the message to link to")
	}
	res, err := acc.API().ChannelsExportMessageLink(ctx, &tg.ChannelsExportMessageLinkRequest{
		Channel: channel.InputChannel(),
		ID:      in.MessageID,
		Thread:  in.Thread,
	})
	if err != nil {
		return getMessageLinkOut{}, err
	}
	return getMessageLinkOut{Link: res.Link}, nil
}

type listScheduledIn struct {
	toolkit.AccountArg
	Chat string `json:"chat" jsonschema:"Chat whose scheduled messages to list, as a string: a chat ID from another tool (e.g. '-1001234567890'), '@username', a t.me link, a contact's phone number, or 'me'."`
}

type listScheduledOut struct {
	Chat *toolkit.Chat `json:"chat"`
	// Messages are the scheduled messages, soonest first.
	Messages []*toolkit.Message `json:"messages"`
	// Total is the number of scheduled messages in the chat.
	Total int `json:"total"`
	// Note tells when not all of them are listed.
	Note string `json:"note,omitempty"`
}

func listScheduledMessages(ctx context.Context, c *toolkit.Call, in listScheduledIn) (listScheduledOut, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return listScheduledOut{}, err
	}
	peer, err := c.Peer(ctx, acc, in.Chat)
	if err != nil {
		return listScheduledOut{}, err
	}
	res, err := acc.API().MessagesGetScheduledHistory(ctx, &tg.MessagesGetScheduledHistoryRequest{Peer: peer.InputPeer()})
	if err != nil {
		return listScheduledOut{}, err
	}
	page := unpackMessages(res)
	msgs := toolkit.RenderMessages(ctx, acc, page.messages, page.entities)
	sort.SliceStable(msgs, func(i, j int) bool { return msgs[i].Date < msgs[j].Date })
	out := listScheduledOut{Chat: toolkit.RenderPeer(peer), Total: len(msgs)}
	// Telegram allows 100 scheduled messages per chat, so a cut is rare.
	if len(msgs) > maxPage {
		msgs = msgs[:maxPage]
	}
	if keep := fitBudget(msgs); keep < len(msgs) {
		msgs = msgs[:keep]
	}
	if len(msgs) < out.Total {
		out.Note = "Only the soonest scheduled messages are listed; the list was cut short."
	}
	out.Messages = msgs
	return out, nil
}
