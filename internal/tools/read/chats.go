package readtools

import (
	"context"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

func registerChatTools(r *toolkit.Registry) {
	toolkit.Register(r, readSpec("list_chats", "List chats",
		`List the chats of an account the way the Telegram chat list shows them: pinned chats first, then by latest activity. Use it to see what is new ("unread_only": true), to browse recent conversations, or to list chats of one type or folder. With "folder", the chats added to the folder explicitly come first (the ones pinned in it, then by latest activity), followed by the chats its rules take in. To find a chat by its name, search_chats is faster and more reliable. Returns for each chat: the chat (ID, type, title, @username, the account's role and whether it can post), unread counters, pinned/muted/archived flags, the ID of the last read message and a preview of the latest message. Results are paged: pass "next_cursor" back as "cursor" for more. A page may hold fewer chats than "limit" (with a filter even none) and still have a next_cursor: the list ends when no next_cursor is returned.`),
		listChats)

	toolkit.Register(r, readSpec("get_chat", "Get chat info",
		`Get everything about one chat: description, member count, the account's role, admin rights and restrictions, what regular members may not do, pinned message, linked discussion group or channel, slow mode, allowed reactions, invite link, and for a user or bot the profile (bio, last seen, bot commands). Use it before acting in a chat to check that the action is allowed, or to answer questions about a chat. For a person, get_user additionally lists the chats you share.`),
		getChat)

	toolkit.Register(r, readSpec("search_chats", "Search chats",
		`Find chats, users, bots and channels by name or @username. "chats" holds matches among the account's own chats and contacts — look there first; "global_chats" holds public chats and users found in Telegram's global directory that the account has no relation with. Use it to turn a name the user said into a chat ID. It searches titles and usernames only; to search message texts use search_messages.`),
		searchChats)

	toolkit.Register(r, readSpec("list_folders", "List chat folders",
		`List the chat folders (tabs of the chat list) of an account: ID, title, which kinds of chats each folder includes and excludes, and the chats added to it explicitly. Pass a folder ID as "folder" to list_chats to list its chats.`),
		listFolders)

	toolkit.Register(r, readSpec("list_topics", "List forum topics",
		`List the topics of a forum (a supergroup with "forum": true), pinned topics first, then the most recently active: topic ID, title, whether it is closed or pinned, unread counters and the date of the latest message. Pass a topic ID as "topic_id" to get_messages or search_messages to read one topic. Optionally filter by title with "query". Telegram chooses the page size: more topics exist as long as a "next_cursor" is returned, even when a page holds fewer topics than "limit".`),
		listTopics)
}

// Dialog is an entry of the chat list.
type Dialog struct {
	Chat *toolkit.Chat `json:"chat"`
	// UnreadCount is the number of unread incoming messages.
	UnreadCount int `json:"unread_count,omitempty"`
	// UnreadMentions counts unread messages that mention the account.
	UnreadMentions  int `json:"unread_mentions,omitempty"`
	UnreadReactions int `json:"unread_reactions,omitempty"`
	// MarkedUnread: the user marked the chat as unread by hand.
	MarkedUnread bool `json:"marked_unread,omitempty"`
	Pinned       bool `json:"pinned,omitempty"`
	Muted        bool `json:"muted,omitempty"`
	Archived     bool `json:"archived,omitempty"`
	// LastReadMessageID is the newest incoming message that was read: pass it
	// as "after_id" to get_messages to read exactly the unread ones.
	LastReadMessageID int `json:"last_read_message_id,omitempty"`
	// LastMessage previews the latest message of the chat.
	LastMessage *MessagePreview `json:"last_message,omitempty"`
	// Draft is the unsent text the user left in the input field.
	Draft string `json:"draft,omitempty"`
}

// MessagePreview is a one-line summary of a message.
type MessagePreview struct {
	ID   int    `json:"id"`
	Date string `json:"date"`
	// Sender is the name of the sender, empty in private chats for incoming
	// messages (it is the chat itself).
	Sender string `json:"sender,omitempty"`
	Out    bool   `json:"out,omitempty"`
	// Text is the beginning of the text, or the action of a service message.
	Text string `json:"text,omitempty"`
	// Media is the type of the attachment, see the media types of messages.
	Media string `json:"media,omitempty"`
}

// maxPreviewText caps the text of a MessagePreview.
const maxPreviewText = 200

func previewOf(m *toolkit.Message, private bool) *MessagePreview {
	if m == nil {
		return nil
	}
	p := &MessagePreview{ID: m.ID, Date: m.Date, Out: m.Out}
	p.Text, _ = toolkit.Truncate(strings.Join(strings.Fields(m.Text), " "), maxPreviewText)
	if m.Action != "" {
		p.Text = m.Action
	}
	if m.Media != nil {
		p.Media = m.Media.Type
	}
	if m.Sender != nil && !m.Out && !private {
		p.Sender = m.Sender.Name
	}
	return p
}

type listChatsIn struct {
	toolkit.AccountArg
	Limit      int    `json:"limit,omitempty" jsonschema:"Maximum number of chats to return: 1-100, default 30."`
	Cursor     string `json:"cursor,omitempty" jsonschema:"The next_cursor of the previous call, to get the following page. Keep the other arguments the same."`
	Type       string `json:"type,omitempty" jsonschema:"Only chats of this type: 'private' (users and bots), 'user', 'bot', 'group' (basic groups and supergroups) or 'channel'."`
	UnreadOnly bool   `json:"unread_only,omitempty" jsonschema:"Only chats with unread messages or marked as unread."`
	Archived   bool   `json:"archived,omitempty" jsonschema:"List the archive instead of the main chat list."`
	Folder     int    `json:"folder,omitempty" jsonschema:"Only chats of this chat folder: a folder ID from list_folders."`
}

type listChatsOut struct {
	Chats []Dialog `json:"chats"`
	// Total is the number of chats in the list before filtering, when
	// Telegram tells it.
	Total      int    `json:"total,omitempty"`
	NextCursor string `json:"next_cursor,omitempty"`
}

// dialogCursor is the paging state of list_chats: a position in the chat
// list, or among the chats a folder names explicitly.
type dialogCursor struct {
	// Phase tells which part of a chat folder the listing is in: the chats
	// the folder names explicitly (phaseExplicit), then the chat list its
	// rules are applied to (phaseScan). It is empty without a folder.
	Phase string `json:"f,omitempty"`
	// Skip is the number of entries to skip at the start of the answer the
	// position asks for. Without a date offset it counts from the top of the
	// list: that is how the pinned chats are paged, which Telegram cannot
	// page by date. With one it counts the chats after the offset that were
	// returned already, because none of them could serve as the offset.
	//
	// Among the explicit chats of a folder it is the number of chats pinned
	// in the folder that were passed.
	Skip int `json:"s,omitempty"`
	// Date, ID and the peer are the date offset: the chat the answer starts
	// after. Among the explicit chats of a folder they are the last chat
	// that was returned.
	Date     int    `json:"d,omitempty"`
	ID       int    `json:"i,omitempty"`
	PeerKind string `json:"k,omitempty"`
	PeerID   int64  `json:"p,omitempty"`
	PeerHash int64  `json:"h,omitempty"`
}

const (
	phaseExplicit = "x"
	phaseScan     = "s"
)

const (
	// dialogFetch is how many chats one request asks for when the result is
	// filtered on the client, and the most Telegram answers with.
	dialogFetch = 100
	// dialogMaxRequests bounds the getDialogs requests of one list_chats call.
	dialogMaxRequests = 3
	// dialogLookahead is how many chats at the end of an answer are left to
	// the next request, unless the answer is known to end the list. The
	// place of a chat in the list is only believed when the chats after it
	// agree with it (see trustedAnchor), so the last chats of an answer
	// cannot be the position a page ends at.
	dialogLookahead = 5
	// peerDialogsBatch is the most chats one getPeerDialogs request names.
	peerDialogsBatch = 100
)

func errInvalidDialogCursor() error {
	return toolkit.UserError("cursor is invalid: pass the \"next_cursor\" value returned by the previous call of this tool unchanged, or omit it to start from the beginning")
}

// valid checks a cursor that came from the caller: it may have been tampered
// with, or belong to a call with other arguments.
func (c dialogCursor) valid(folder, archived bool) bool {
	switch c.Phase {
	case "":
		if folder {
			return false
		}
	case phaseExplicit, phaseScan:
		if !folder {
			return false
		}
	default:
		return false
	}
	if c.Skip < 0 || c.Date < 0 || c.ID < 0 {
		return false
	}
	switch c.PeerKind {
	case "":
		if c.Date != 0 || c.ID != 0 || c.PeerID != 0 || c.PeerHash != 0 {
			return false
		}
	case "u", "g", "c":
		if c.PeerID <= 0 {
			return false
		}
	default:
		return false
	}
	if c.Phase == phaseExplicit {
		return true
	}
	if c.hasOffset() {
		// A date offset is the position of a chat with a date.
		return c.Date > 0 && c.Skip < dialogFetch
	}
	// From the top of the archive the skip also counts the pinned chats,
	// which are fetched apart: scan checks it once their number is known.
	return archived || c.Skip < dialogFetch
}

// hasOffset reports whether the cursor is a date offset (as opposed to a
// count from the top of the list, or the start).
func (c dialogCursor) hasOffset() bool { return c.PeerKind != "" }

// chatID returns the chat the cursor names, 0 for none.
func (c dialogCursor) chatID() int64 {
	switch c.PeerKind {
	case "u":
		return toolkit.UserChatID(c.PeerID)
	case "g":
		return toolkit.GroupChatID(c.PeerID)
	case "c":
		return toolkit.ChannelChatID(c.PeerID)
	}
	return 0
}

// sameOffset reports whether two cursors name the same date offset.
func (c dialogCursor) sameOffset(other dialogCursor) bool {
	return c.Date == other.Date && c.ID == other.ID && c.PeerKind == other.PeerKind && c.PeerID == other.PeerID
}

func (c dialogCursor) inputPeer() tg.InputPeerClass {
	switch c.PeerKind {
	case "u":
		return &tg.InputPeerUser{UserID: c.PeerID, AccessHash: c.PeerHash}
	case "g":
		return &tg.InputPeerChat{ChatID: c.PeerID}
	case "c":
		return &tg.InputPeerChannel{ChannelID: c.PeerID, AccessHash: c.PeerHash}
	}
	return &tg.InputPeerEmpty{}
}

// at returns the cursor of the same phase whose date offset is the dialog,
// false if the dialog cannot be one. Telegram uses the offset peer only to
// order results, so a peer that did not come along is given without access
// hash.
func (c dialogCursor) at(d *tg.Dialog, order dialogOrder, ents tg.Entities) (dialogCursor, bool) {
	cur := dialogCursor{Phase: c.Phase, Date: order.date, ID: order.id}
	switch p := d.Peer.(type) {
	case *tg.PeerUser:
		cur.PeerKind, cur.PeerID = "u", p.UserID
		if u := ents.Users[p.UserID]; u != nil {
			cur.PeerHash = u.AccessHash
		}
	case *tg.PeerChat:
		cur.PeerKind, cur.PeerID = "g", p.ChatID
	case *tg.PeerChannel:
		cur.PeerKind, cur.PeerID = "c", p.ChannelID
		if ch := ents.Channels[p.ChannelID]; ch != nil {
			cur.PeerHash = ch.AccessHash
		}
	default:
		return dialogCursor{}, false
	}
	return cur, cur.PeerID > 0
}

// chatListing is one call of list_chats.
type chatListing struct {
	acc    core.Account
	in     listChatsIn
	keep   func(*toolkit.Chat) bool
	folder *folderMatcher
	limit  int
	now    int
	out    listChatsOut
	// seen guards against a chat that Telegram returns twice in one call.
	seen map[int64]bool
}

func listChats(ctx context.Context, c *toolkit.Call, in listChatsIn) (listChatsOut, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return listChatsOut{}, err
	}
	keep, err := chatTypeFilter(in.Type)
	if err != nil {
		return listChatsOut{}, err
	}
	var cur dialogCursor
	if in.Cursor != "" {
		if err := toolkit.DecodeCursor(in.Cursor, &cur); err != nil {
			return listChatsOut{}, err
		}
		if !cur.valid(in.Folder != 0, in.Archived) {
			return listChatsOut{}, errInvalidDialogCursor()
		}
	}
	l := &chatListing{
		acc:   acc,
		in:    in,
		keep:  keep,
		limit: toolkit.Limit(in.Limit, defaultPage, maxPage),
		now:   int(time.Now().Unix()),
		out:   listChatsOut{Chats: []Dialog{}},
		seen:  map[int64]bool{},
	}
	if in.Folder != 0 {
		if l.folder, err = loadFolder(ctx, acc, in.Folder); err != nil {
			return listChatsOut{}, err
		}
	}
	// A folder lists the chats it names first. They are asked for directly:
	// in the chat list they may lie thousands of chats deep.
	if l.folder != nil && cur.Phase != phaseScan {
		next, more, err := l.explicit(ctx, cur)
		switch {
		case err != nil:
			return listChatsOut{}, err
		case more:
			l.out.NextCursor = toolkit.EncodeCursor(next)
			return l.out, nil
		case !l.folder.byKind():
			// Nothing but the named chats belongs to the folder.
			return l.out, nil
		}
		cur = dialogCursor{Phase: phaseScan}
		if len(l.out.Chats) >= l.limit {
			l.out.NextCursor = toolkit.EncodeCursor(cur)
			return l.out, nil
		}
	}
	if err := l.scan(ctx, cur); err != nil {
		return listChatsOut{}, err
	}
	return l.out, nil
}

// accepts applies the "type" and "unread_only" arguments.
func (l *chatListing) accepts(entry Dialog) bool {
	if l.keep != nil && !l.keep(entry.Chat) {
		return false
	}
	return !l.in.UnreadOnly || entry.UnreadCount != 0 || entry.MarkedUnread
}

// dialogBatch is the content of one or more answers that describe dialogs.
type dialogBatch struct {
	dialogs  []tg.DialogClass
	messages []tg.MessageClass
	users    []tg.UserClass
	chats    []tg.ChatClass
}

// dialogView is what rendering the dialogs of a batch needs.
type dialogView struct {
	ents      tg.Entities
	forbidden map[int64]*toolkit.Chat
	previews  map[messageKey]*toolkit.Message
	// top maps the latest messages that came along to their dates.
	top map[messageKey]int
}

func (l *chatListing) view(ctx context.Context, b dialogBatch) dialogView {
	v := dialogView{
		ents:      toolkit.EntitiesFrom(b.users, b.chats),
		forbidden: forbiddenChats(b.chats),
		previews:  map[messageKey]*toolkit.Message{},
		top:       indexTopMessages(b.messages),
	}
	for _, m := range toolkit.RenderMessages(ctx, l.acc, b.messages, v.ents) {
		v.previews[messageKey{chat: m.ChatID, id: m.ID}] = m
	}
	return v
}

// explicit lists the chats the folder names explicitly, from the position of
// the cursor: the chats pinned in the folder in its order, then the others by
// latest activity, newest first. It reports the position after the last chat
// it returned and whether more of them follow it.
//
// Every call asks for all the chats that are left (they must be sorted), a
// hundred per request: a folder holds a few hundred chats at most.
func (l *chatListing) explicit(ctx context.Context, cur dialogCursor) (next dialogCursor, more bool, err error) {
	f := l.folder
	next = cur
	passed := min(cur.Skip, len(f.pinned))
	ask := append(append([]tg.InputPeerClass{}, f.pinned[passed:]...), f.others...)
	if len(ask) == 0 {
		return next, false, nil
	}
	var batch dialogBatch
	for len(ask) > 0 {
		n := min(len(ask), peerDialogsBatch)
		peers := make([]tg.InputDialogPeerClass, n)
		for i, p := range ask[:n] {
			peers[i] = &tg.InputDialogPeer{Peer: p}
		}
		res, err := l.acc.API().MessagesGetPeerDialogs(ctx, peers)
		if err != nil {
			return next, false, err
		}
		batch.dialogs = append(batch.dialogs, res.Dialogs...)
		batch.messages = append(batch.messages, res.Messages...)
		batch.users = append(batch.users, res.Users...)
		batch.chats = append(batch.chats, res.Chats...)
		ask = ask[n:]
	}
	view := l.view(ctx, batch)
	// A chat Telegram does not describe was deleted: the folder still names
	// it, the chat list does not hold it.
	found := make(map[int64]*tg.Dialog, len(batch.dialogs))
	for _, entry := range batch.dialogs {
		if d, ok := entry.(*tg.Dialog); ok {
			if id := toolkit.PeerID(d.Peer); found[id] == nil {
				found[id] = d
			}
		}
	}
	self := accountSelfID(l.acc)

	type explicitChat struct {
		d     *tg.Dialog
		id    int64
		order dialogOrder
		// pinned is the number of pinned chats of the folder up to this one,
		// 0 for a chat that is not pinned in it.
		pinned int
	}
	var chats []explicitChat
	for i := passed; i < len(f.pinned); i++ {
		id := inputPeerID(f.pinned[i], self)
		if d := found[id]; d != nil {
			chats = append(chats, explicitChat{d: d, id: id, pinned: i + 1})
		}
	}
	// The others are ordered as the chat list orders them. The order is the
	// tool's own, so the cursor is simply the last chat that was returned.
	after := func(a, b explicitChat) bool {
		if a.order.date != b.order.date {
			return a.order.date < b.order.date
		}
		if a.order.id != b.order.id {
			return a.order.id < b.order.id
		}
		return a.id < b.id
	}
	last := explicitChat{id: cur.chatID(), order: dialogOrder{date: cur.Date, id: cur.ID}}
	first := len(chats)
	for _, p := range f.others {
		id := inputPeerID(p, self)
		d := found[id]
		if d == nil {
			continue
		}
		chat := explicitChat{d: d, id: id, order: orderOf(d, view.top, view.ents)}
		if cur.hasOffset() && !after(chat, last) {
			continue
		}
		chats = append(chats, chat)
	}
	sort.SliceStable(chats[first:], func(i, j int) bool { return after(chats[first+j], chats[first+i]) })

	for _, chat := range chats {
		entry := renderDialog(chat.d, view.ents, view.forbidden, view.previews, l.now)
		// The arguments of the tool apply to these chats as to any other.
		// The rules of the folder do not: a chat named explicitly belongs to
		// it whatever they exclude.
		if !l.accepts(entry) || (l.in.Archived && chat.d.FolderID != 1) || l.seen[entry.Chat.ID] {
			continue
		}
		if len(l.out.Chats) >= l.limit {
			return next, true, nil
		}
		l.seen[entry.Chat.ID] = true
		l.out.Chats = append(l.out.Chats, entry)
		if chat.pinned != 0 {
			next = dialogCursor{Phase: phaseExplicit, Skip: chat.pinned}
		} else if at, ok := (dialogCursor{Phase: phaseExplicit}).at(chat.d, chat.order, view.ents); ok {
			next = at
			next.Skip = len(f.pinned)
		}
	}
	return next, false, nil
}

// scan lists the chats of the chat list from the position of the cursor,
// applying the filters of the call.
func (l *chatListing) scan(ctx context.Context, cur dialogCursor) error {
	filtered := l.keep != nil || l.in.UnreadOnly || l.folder != nil
	var (
		// archivePinned are the pinned chats of the archive, fetched once.
		archivePinned *dialogBatch
		// prev describes the previous answer of this call, when it held
		// fewer chats than were asked for.
		prev struct {
			short  bool
			last   int64
			offset dialogCursor
		}
	)
	for request := 0; request < dialogMaxRequests; request++ {
		fromTop := !cur.hasOffset()
		var batch dialogBatch
		if l.in.Archived && fromTop {
			if archivePinned == nil {
				pinned, err := l.pinnedArchive(ctx)
				if err != nil {
					return err
				}
				archivePinned = pinned
			}
			// Copies: the batch grows below.
			batch.dialogs = slices.Clone(archivePinned.dialogs)
			batch.messages = slices.Clone(archivePinned.messages)
			batch.users = slices.Clone(archivePinned.users)
			batch.chats = slices.Clone(archivePinned.chats)
		}
		pinnedApart := len(batch.dialogs)
		// maxSkip bounds a count from the start of the answer.
		maxSkip := dialogFetch
		if fromTop {
			maxSkip += pinnedApart
		}
		if cur.Skip >= maxSkip {
			return errInvalidDialogCursor()
		}

		// Without filters the request asks for the chats of the page and the
		// lookahead. After a short answer it asks for as many as possible:
		// see the end of the list below.
		fetch := dialogFetch
		if !filtered && !prev.short {
			fetch = min(max(cur.Skip+l.limit-len(l.out.Chats)+dialogLookahead-pinnedApart, 1), dialogFetch)
		}
		req := &tg.MessagesGetDialogsRequest{OffsetPeer: &tg.InputPeerEmpty{}, Limit: fetch}
		// The peer folder is named: 0 is the main list, 1 the archive. A chat
		// folder, however, takes its chats from both (unless its rules leave
		// the archive out), and without a peer folder Telegram lists both.
		switch {
		case l.in.Archived:
			req.SetFolderID(1)
			// Asked for the archive with pinned chats, Telegram puts the
			// pinned chats of the main list in front. So, like TDLib, the
			// archive is always asked for without pinned chats and its own
			// are fetched apart (pinnedArchive).
			req.ExcludePinned = true
		case l.folder == nil:
			req.SetFolderID(0)
		}
		if !fromTop {
			req.OffsetDate, req.OffsetID, req.OffsetPeer = cur.Date, cur.ID, cur.inputPeer()
			// Pinned chats come with the top of the list only.
			req.ExcludePinned = true
		}
		res, err := l.acc.API().MessagesGetDialogs(ctx, req)
		if err != nil {
			return err
		}
		page, ok := res.AsModified()
		if !ok {
			return nil
		}
		answer := page.GetDialogs()

		// end: nothing follows this answer. An answer shorter than asked for
		// is not the end (Telegram may return fewer chats than requested);
		// only the complete list, a first slice that holds every chat
		// Telegram counted, or an empty answer to a request for a full batch
		// is. An empty answer to a request for a few chats is not: the chats
		// Telegram leaves out of an answer may have been all it looked at.
		_, end := res.(*tg.MessagesDialogs)
		if slice, ok := res.(*tg.MessagesDialogsSlice); ok {
			l.out.Total = slice.Count
			// Only chats are compared with the count, and only the chats of
			// this answer, not the pinned chats that were fetched apart:
			// whether the count includes the archive entry of the main list
			// or pinned chats that were excluded is not known, and erring
			// this way costs a request, not a chat.
			chats := 0
			for _, d := range answer {
				if _, ok := d.(*tg.Dialog); ok {
					chats++
				}
			}
			end = fromTop && slice.Count > 0 && chats >= slice.Count
		}
		short := len(answer) < fetch
		var lastPeer int64
		if len(answer) > 0 {
			lastPeer = dialogChatID(answer[len(answer)-1])
		}
		switch {
		case len(answer) == 0 && fetch == dialogFetch:
			end = true
		case short && prev.short && fetch == dialogFetch && lastPeer != 0 && lastPeer == prev.last && !fromTop && !cur.sameOffset(prev.offset):
			// Two answers in a row were short and end with the same chat,
			// although this one starts further down the list and asked for
			// as many chats as Telegram gives: its window reaches beyond that
			// of the previous one and found nothing there. Without this the
			// last chats of a list would be read one request each.
			end = true
		}

		if l.in.Archived {
			// A defence: only chats of the archive, none of them twice.
			apart := make(map[int64]bool, pinnedApart)
			for _, d := range batch.dialogs {
				apart[dialogChatID(d)] = true
			}
			kept := make([]tg.DialogClass, 0, len(answer))
			for _, entry := range answer {
				if d, ok := entry.(*tg.Dialog); ok && d.FolderID == 1 && !apart[toolkit.PeerID(d.Peer)] {
					kept = append(kept, d)
				}
			}
			answer = kept
		}
		batch.dialogs = append(batch.dialogs, answer...)
		batch.messages = append(batch.messages, page.GetMessages()...)
		batch.users = append(batch.users, page.GetUsers()...)
		batch.chats = append(batch.chats, page.GetChats()...)
		dialogs := batch.dialogs
		// floor is a date the chat right before the first dialog is surely
		// not older than (see trustedAnchor).
		floor := 0
		switch {
		case fromTop:
			// Nothing precedes the top of the list.
			floor = math.MaxInt
		case len(dialogs) > 0 && dialogChatID(dialogs[0]) == cur.chatID():
			// The chat the answer was to start after is never part of it. It
			// comes again when its offset was dated too high: when the tool
			// took a draft or the date of joining for what orders the chat
			// and Telegram does not. Then nothing is known of its true place.
			dialogs = dialogs[1:]
		default:
			// Every chat Telegram did not answer with stands at or before
			// the offset.
			floor = cur.Date
		}
		view := l.view(ctx, batch)
		orders := dialogOrders(dialogs, view.top, view.ents)

		if len(dialogs) <= cur.Skip {
			// Nothing new. That is the end of the list, unless Telegram
			// answered with fewer chats than there are.
			switch {
			case end:
				return nil
			case fetch < dialogFetch:
				// Ask again for a full batch.
				prev.short, prev.last, prev.offset = true, lastPeer, cur
				continue
			}
			// Telegram answers with no more chats than these whatever is
			// asked: one request from the last of them tells.
			next, ok := lastAnchor(cur, dialogs, orders, len(dialogs)-1, view.ents)
			if !ok || next.Skip != 0 || next.sameOffset(cur) {
				return nil
			}
			prev.short, prev.last, prev.offset = short, lastPeer, cur
			cur = next
			continue
		}

		// Take chats until the page is full. The last chats of an answer
		// that may not be the end are left to the next request, but for one:
		// every request must get somewhere. last is the index of the last
		// chat that was looked at.
		stop := len(dialogs)
		if !end {
			stop = max(stop-dialogLookahead, cur.Skip+1)
		}
		last := cur.Skip - 1
		for i := cur.Skip; i < stop && len(l.out.Chats) < l.limit; i++ {
			last = i
			d, ok := dialogs[i].(*tg.Dialog)
			if !ok {
				// The archive entry of the main list, or a community.
				continue
			}
			entry := renderDialog(d, view.ents, view.forbidden, view.previews, l.now)
			if l.seen[entry.Chat.ID] {
				continue
			}
			l.seen[entry.Chat.ID] = true
			if !l.accepts(entry) {
				continue
			}
			if l.folder != nil && !l.folder.matches(d, entry) {
				continue
			}
			l.out.Chats = append(l.out.Chats, entry)
		}
		if last < cur.Skip || (end && last >= len(dialogs)-1) {
			return nil
		}
		next, ok := nextDialogCursor(cur, dialogs, orders, last, maxSkip, floor, view.ents)
		if !ok || next == cur {
			// The position cannot be expressed or does not move; stop rather
			// than repeat chats.
			return nil
		}
		prev.short, prev.last, prev.offset = short, lastPeer, cur
		cur = next
		if len(l.out.Chats) >= l.limit {
			break
		}
	}
	l.out.NextCursor = toolkit.EncodeCursor(cur)
	return nil
}

// pinnedArchive fetches the pinned chats of the archive, which lead it.
func (l *chatListing) pinnedArchive(ctx context.Context) (*dialogBatch, error) {
	res, err := l.acc.API().MessagesGetPinnedDialogs(ctx, 1)
	if err != nil {
		return nil, err
	}
	batch := &dialogBatch{messages: res.Messages, users: res.Users, chats: res.Chats}
	seen := map[int64]bool{}
	for _, entry := range res.Dialogs {
		// Only chats of the archive, as in scan.
		d, ok := entry.(*tg.Dialog)
		if !ok || d.FolderID != 1 || seen[toolkit.PeerID(d.Peer)] {
			continue
		}
		seen[toolkit.PeerID(d.Peer)] = true
		// They are paged by count like the pinned chats of the main list.
		d.Pinned = true
		batch.dialogs = append(batch.dialogs, d)
	}
	return batch, nil
}

// dialogOrder is what the chat list orders a dialog by, as far as the answer
// tells.
type dialogOrder struct {
	// top is the date of the latest message, 0 if it did not come along.
	top int
	// date is the date the chat is ordered by, 0 if nothing dates it, and id
	// the message ID that goes with it in a paging offset.
	date, id int
	// ordered: the dialog takes part in the order by date. Pinned chats do
	// not (they are ordered by hand), nor do entries that are not chats.
	ordered bool
}

// orderOf computes the order of a dialog the way TDLib does: by the newest
// of the latest message, a draft and, for a channel or supergroup the
// account is in, the date it joined. TDLib's order is the date shifted over
// the message ID, with message ID 0 for a draft or a join date.
func orderOf(d *tg.Dialog, top map[messageKey]int, ents tg.Entities) dialogOrder {
	var o dialogOrder
	if o.top = top[messageKey{chat: toolkit.PeerID(d.Peer), id: d.TopMessage}]; o.top != 0 {
		o.date, o.id = o.top, d.TopMessage
	}
	if draft, ok := d.Draft.(*tg.DraftMessage); ok && draft.Date > o.date {
		o.date, o.id = draft.Date, 0
	}
	if p, ok := d.Peer.(*tg.PeerChannel); ok {
		if ch := ents.Channels[p.ChannelID]; ch != nil && !ch.Left && ch.Date > o.date {
			o.date, o.id = ch.Date, 0
		}
	}
	return o
}

func dialogOrders(dialogs []tg.DialogClass, top map[messageKey]int, ents tg.Entities) []dialogOrder {
	orders := make([]dialogOrder, len(dialogs))
	for i, entry := range dialogs {
		if d, ok := entry.(*tg.Dialog); ok {
			orders[i] = orderOf(d, top, ents)
			orders[i].ordered = !d.Pinned && orders[i].date != 0
		}
	}
	return orders
}

// nextDialogCursor returns the cursor that continues after dialogs[last],
// the last dialog a page took from the answer to cur.
//
// Telegram pages the chat list by a date offset, which does not work inside
// the pinned chats at the top (they are ordered by hand). So while the
// boundary is among them the cursor counts chats from the top. After them it
// is the date offset of a chat whose place in the list can be believed
// (trustedAnchor), plus the number of chats between that one and the last
// one taken: they will lead the next answer and must not be returned twice.
func nextDialogCursor(cur dialogCursor, dialogs []tg.DialogClass, orders []dialogOrder, last, maxSkip, floor int, ents tg.Entities) (dialogCursor, bool) {
	if last < 0 || last >= len(dialogs) {
		return dialogCursor{}, false
	}
	// Counting on from where this answer started is always exact, but the
	// next request then reads the chats before the boundary again, and a
	// chat that moves in between shifts the count.
	count := cur
	count.Skip = last + 1
	countable := count.Skip < maxSkip
	if !cur.hasOffset() && dialogPinned(dialogs[last]) {
		return count, countable
	}
	if i := trustedAnchor(dialogs, orders, last, floor); i >= 0 {
		if next, ok := cur.at(dialogs[i].(*tg.Dialog), orders[i], ents); ok {
			next.Skip = last - i
			return next, true
		}
	}
	if countable {
		return count, true
	}
	// Neither: the offset of the last chat with a date, as the official apps
	// do, for want of anything better.
	return lastAnchor(cur, dialogs, orders, last, ents)
}

// trustedAnchor returns the index of the last dialog up to last whose date
// offset can be believed to be its place in the list, -1 if there is none.
//
// The date Telegram orders a chat by is not always one the answer tells: for
// a few chats (seen on channels whose latest message was months old, without
// a draft) it is newer than every date of the dialog. An offset made from
// such a chat lies too far down the list, and the next page would skip every
// chat in between. Telegram's order never goes up along the list and is
// never older than the latest message, so such a chat gives itself away when
// the latest message of a chat after it is newer than its date: only a
// dialog that no later dialog of the answer contradicts like that is
// trusted, and the last dialog of an answer, which nothing follows, is not.
// (The drafts and join dates of the later dialogs are left out of this: if
// Telegram does not order by them they would accuse every chat before.)
//
// The other way round, whether Telegram orders chats by drafts and join
// dates as TDLib does is not known. If it does not, an offset made from one
// of them lies too far up the list: the next page would start with chats
// that were returned already, and the listing could go round in circles. So
// a dialog dated by one of them is only trusted when the chat right before
// it is surely not older than that date: then the date names the place of
// the dialog whichever of the two orders it, because no other chat lies
// between the two places. What is sure of the chat before is the date of its
// latest message; floor is that date for the chat before the first dialog.
func trustedAnchor(dialogs []tg.DialogClass, orders []dialogOrder, last, floor int) int {
	n := len(orders)
	// newer[i] is the date of the newest latest message after dialog i.
	newer := make([]int, n)
	newest := 0
	for i := n - 1; i >= 0; i-- {
		newer[i] = newest
		if orders[i].ordered {
			newest = max(newest, orders[i].top)
		}
	}
	// floors[i] is the floor of the chat right before dialog i.
	floors := make([]int, n)
	for i := 0; i < n; i++ {
		floors[i] = floor
		switch {
		case dialogPinned(dialogs[i]):
			// Pinned chats stand before the list that is ordered by date.
		case orders[i].ordered:
			floor = orders[i].top
		default:
			floor = 0
		}
	}
	for i := min(last, n-2); i >= 0; i-- {
		o := orders[i]
		if !o.ordered || o.date < newer[i] {
			continue
		}
		if o.date != o.top && o.date > floors[i] {
			continue
		}
		return i
	}
	return -1
}

// lastAnchor returns the cursor whose date offset is the last dialog up to
// last that has a date, whether its place can be believed or not, searching
// backwards like the official apps. Pinned chats are passed over: they are
// ordered by hand, so the date of one says nothing about the position in the
// list.
//
// The offset is made from the latest message where there is one, not from a
// draft or a join date: an offset that lies too far down the list may skip
// chats, but one that lies too far up starts the list over, and a listing
// that never ends is worse. For the same reason an offset never lies above
// the one the answer started after.
func lastAnchor(cur dialogCursor, dialogs []tg.DialogClass, orders []dialogOrder, last int, ents tg.Entities) (dialogCursor, bool) {
	for i := min(last, len(dialogs)-1); i >= 0; i-- {
		o := orders[i]
		if !o.ordered {
			continue
		}
		d := dialogs[i].(*tg.Dialog)
		if o.top != 0 {
			o.date, o.id = o.top, d.TopMessage
		}
		if cur.hasOffset() && o.date > cur.Date {
			continue
		}
		if next, ok := cur.at(d, o, ents); ok {
			next.Skip = last - i
			return next, next.Skip < dialogFetch
		}
	}
	return dialogCursor{}, false
}

// dialogChatID returns the chat ID of an entry of the chat list, 0 for none.
func dialogChatID(d tg.DialogClass) int64 {
	switch v := d.(type) {
	case *tg.Dialog:
		return toolkit.PeerID(v.Peer)
	case *tg.DialogFolder:
		return toolkit.PeerID(v.Peer)
	}
	return 0
}

func dialogPinned(d tg.DialogClass) bool {
	switch v := d.(type) {
	case *tg.Dialog:
		return v.Pinned
	case *tg.DialogFolder:
		return v.Pinned
	}
	return false
}

// chatTypeFilter returns the predicate of the "type" argument, nil for none.
func chatTypeFilter(kind string) (func(*toolkit.Chat) bool, error) {
	var types []string
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "":
		return nil, nil
	case "private":
		types = []string{toolkit.TypeUser, toolkit.TypeBot}
	case "user", "users":
		types = []string{toolkit.TypeUser}
	case "bot", "bots":
		types = []string{toolkit.TypeBot}
	case "group", "groups", "supergroup":
		types = []string{toolkit.TypeGroup, toolkit.TypeSupergroup}
	case "channel", "channels":
		types = []string{toolkit.TypeChannel}
	default:
		return nil, toolkit.UserError("type %q is not a chat type: use private, user, bot, group or channel", kind)
	}
	return func(c *toolkit.Chat) bool {
		for _, t := range types {
			if c.Type == t {
				return true
			}
		}
		return false
	}, nil
}

// messageKey identifies a message across chats.
type messageKey struct {
	chat int64
	id   int
}

// indexTopMessages maps the messages of a dialogs response to their dates.
func indexTopMessages(msgs []tg.MessageClass) map[messageKey]int {
	dates := make(map[messageKey]int, len(msgs))
	for _, m := range msgs {
		dates[messageKey{chat: toolkit.PeerID(messagePeer(m)), id: messageID(m)}] = messageDate(m)
	}
	return dates
}

// forbiddenChats describes the groups and channels of a response that the
// account has no access to any more, by chat ID. Their dialogs stay in the
// chat list.
func forbiddenChats(chats []tg.ChatClass) map[int64]*toolkit.Chat {
	var out map[int64]*toolkit.Chat
	for _, c := range chats {
		switch c.(type) {
		case *tg.ChatForbidden, *tg.ChannelForbidden:
			if chat := toolkit.RenderChat(c); chat != nil {
				if out == nil {
					out = map[int64]*toolkit.Chat{}
				}
				out[chat.ID] = chat
			}
		}
	}
	return out
}

func renderDialog(d *tg.Dialog, ents tg.Entities, forbidden map[int64]*toolkit.Chat, previews map[messageKey]*toolkit.Message, now int) Dialog {
	chat := toolkit.RenderPeerChat(d.Peer, ents)
	if chat == nil {
		chat = forbidden[toolkit.PeerID(d.Peer)]
	}
	if chat == nil {
		chat = &toolkit.Chat{ID: toolkit.PeerID(d.Peer)}
	}
	entry := Dialog{
		Chat:              chat,
		UnreadCount:       d.UnreadCount,
		UnreadMentions:    d.UnreadMentionsCount,
		UnreadReactions:   d.UnreadReactionsCount,
		MarkedUnread:      d.UnreadMark,
		Pinned:            d.Pinned,
		Muted:             d.NotifySettings.MuteUntil > now,
		Archived:          d.FolderID == 1,
		LastReadMessageID: d.ReadInboxMaxID,
	}
	_, private := d.Peer.(*tg.PeerUser)
	entry.LastMessage = previewOf(previews[messageKey{chat: chat.ID, id: d.TopMessage}], private)
	if draft, ok := d.Draft.(*tg.DraftMessage); ok {
		entry.Draft, _ = toolkit.Truncate(draft.Message, maxPreviewText)
	}
	return entry
}

type searchChatsIn struct {
	toolkit.AccountArg
	Query string `json:"query" jsonschema:"Part of a name, title or @username to look for, at least 2 characters."`
	Limit int    `json:"limit,omitempty" jsonschema:"Maximum number of results in each list: 1-50, default 10."`
}

type searchChatsOut struct {
	// Chats are matches among the account's own chats and contacts.
	Chats []*toolkit.Chat `json:"chats"`
	// GlobalChats are public chats and users the account has no relation
	// with.
	GlobalChats []*toolkit.Chat `json:"global_chats"`
}

func searchChats(ctx context.Context, c *toolkit.Call, in searchChatsIn) (searchChatsOut, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return searchChatsOut{}, err
	}
	query := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(in.Query), "@"))
	if len([]rune(query)) < 2 {
		return searchChatsOut{}, toolkit.UserError("query is too short: pass at least 2 characters of the name or @username to look for")
	}
	limit := toolkit.Limit(in.Limit, 10, 50)
	res, err := acc.API().ContactsSearch(ctx, &tg.ContactsSearchRequest{Q: query, Limit: limit})
	if err != nil {
		return searchChatsOut{}, err
	}
	ents := toolkit.EntitiesFrom(res.Users, res.Chats)
	render := func(found []tg.PeerClass) []*toolkit.Chat {
		chats := make([]*toolkit.Chat, 0, min(len(found), limit))
		for _, p := range found {
			if len(chats) == limit {
				break
			}
			if chat := toolkit.RenderPeerChat(p, ents); chat != nil {
				chats = append(chats, chat)
			}
		}
		return chats
	}
	return searchChatsOut{Chats: render(res.MyResults), GlobalChats: render(res.Results)}, nil
}

type getChatIn struct {
	toolkit.AccountArg
	Chat string `json:"chat" jsonschema:"Chat to describe, as a string: a chat ID from another tool (e.g. '-1001234567890'), '@username', a t.me link, a contact's phone number, or 'me'."`
}

// ChatInfo is the full description of a chat.
type ChatInfo struct {
	Chat *toolkit.Chat `json:"chat"`
	// Description is the "about" text of a group or channel.
	Description string `json:"description,omitempty"`
	// OnlineCount is the number of members online right now.
	OnlineCount int `json:"online_count,omitempty"`
	AdminCount  int `json:"admin_count,omitempty"`
	BannedCount int `json:"banned_count,omitempty"`
	// PinnedMessageID is the latest pinned message; see get_pinned_messages.
	PinnedMessageID int `json:"pinned_message_id,omitempty"`
	// LinkedChatID is the discussion group of a channel, or the channel a
	// discussion group belongs to.
	LinkedChatID int64 `json:"linked_chat_id,omitempty"`
	// SlowModeSeconds is the minimum interval between messages of a member.
	SlowModeSeconds int `json:"slow_mode_seconds,omitempty"`
	// AutoDeleteSeconds: messages delete themselves after this time.
	AutoDeleteSeconds int `json:"auto_delete_seconds,omitempty"`
	// InviteLink is the main invite link, visible to administrators.
	InviteLink string `json:"invite_link,omitempty"`
	// AdminRights lists what the account may do as an administrator.
	AdminRights []string `json:"admin_rights,omitempty"`
	// Permissions tells what is forbidden in the chat.
	Permissions *Permissions `json:"permissions,omitempty"`
	// AvailableReactions is "all", "none" or the list of allowed emoji.
	AvailableReactions []string `json:"available_reactions,omitempty"`
	// CanViewMembers: list_chat_members works in this chat.
	CanViewMembers bool `json:"can_view_members,omitempty"`
	// HasScheduledMessages: see list_scheduled_messages.
	HasScheduledMessages bool `json:"has_scheduled_messages,omitempty"`
	// MigratedFromChatID is the basic group this supergroup was upgraded from.
	MigratedFromChatID int64 `json:"migrated_from_chat_id,omitempty"`
	// User is the profile, for a user or a bot.
	User *UserProfile `json:"user,omitempty"`
}

// Permissions tells what is forbidden in a chat.
type Permissions struct {
	// MembersCannot lists what regular members may not do.
	MembersCannot []string `json:"members_cannot,omitempty"`
	// YouCannot lists what the account itself is restricted from, on top of
	// MembersCannot; YouCannotUntil is when the restriction ends (empty:
	// forever).
	YouCannot      []string `json:"you_cannot,omitempty"`
	YouCannotUntil string   `json:"you_cannot_until,omitempty"`
}

// maxAbout caps descriptions and bios.
const maxAbout = 2000

func getChat(ctx context.Context, c *toolkit.Call, in getChatIn) (ChatInfo, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return ChatInfo{}, err
	}
	peer, err := c.Peer(ctx, acc, in.Chat)
	if err != nil {
		return ChatInfo{}, err
	}
	switch input := peer.InputPeer().(type) {
	case *tg.InputPeerUser, *tg.InputPeerSelf:
		profile, user, err := loadUserProfile(ctx, acc, inputUserOf(input))
		if err != nil {
			return ChatInfo{}, err
		}
		chat := toolkit.RenderPeer(peer)
		if user != nil {
			chat = toolkit.RenderUserChat(user)
		}
		return ChatInfo{
			Chat:              chat,
			PinnedMessageID:   profile.pinnedMessageID,
			AutoDeleteSeconds: profile.autoDeleteSeconds,
			User:              profile.UserProfile,
		}, nil
	case *tg.InputPeerChat:
		res, err := acc.API().MessagesGetFullChat(ctx, input.ChatID)
		if err != nil {
			return ChatInfo{}, err
		}
		return renderChatInfo(peer.InputPeer(), res), nil
	case *tg.InputPeerChannel:
		res, err := acc.API().ChannelsGetFullChannel(ctx, &tg.InputChannel{ChannelID: input.ChannelID, AccessHash: input.AccessHash})
		if err != nil {
			return ChatInfo{}, err
		}
		return renderChatInfo(peer.InputPeer(), res), nil
	}
	return ChatInfo{Chat: toolkit.RenderPeer(peer)}, nil
}

func renderChatInfo(input tg.InputPeerClass, res *tg.MessagesChatFull) ChatInfo {
	ents := toolkit.EntitiesFrom(res.Users, res.Chats)
	var info ChatInfo
	switch full := res.FullChat.(type) {
	case *tg.ChatFull:
		raw := ents.Chats[full.ID]
		info.Chat = toolkit.RenderChat(raw)
		info.PinnedMessageID = full.PinnedMsgID
		info.AutoDeleteSeconds = full.TTLPeriod
		info.InviteLink = inviteLink(full.ExportedInvite)
		info.AvailableReactions = reactionNames(full.AvailableReactions)
		info.HasScheduledMessages = full.HasScheduled
		_, info.CanViewMembers = full.Participants.(*tg.ChatParticipants)
		if raw != nil {
			info.AdminRights = adminRights(raw.AdminRights)
			info.Permissions = permissions(raw.DefaultBannedRights, tg.ChatBannedRights{})
		}
	case *tg.ChannelFull:
		raw := ents.Channels[full.ID]
		info.Chat = toolkit.RenderChat(raw)
		if info.Chat != nil && full.ParticipantsCount != 0 {
			info.Chat.MemberCount = full.ParticipantsCount
		}
		info.OnlineCount = full.OnlineCount
		info.AdminCount = full.AdminsCount
		info.BannedCount = full.KickedCount
		info.PinnedMessageID = full.PinnedMsgID
		info.SlowModeSeconds = full.SlowmodeSeconds
		info.AutoDeleteSeconds = full.TTLPeriod
		info.InviteLink = inviteLink(full.ExportedInvite)
		info.AvailableReactions = reactionNames(full.AvailableReactions)
		info.CanViewMembers = full.CanViewParticipants
		info.HasScheduledMessages = full.HasScheduled
		if full.LinkedChatID != 0 {
			info.LinkedChatID = toolkit.ChannelChatID(full.LinkedChatID)
		}
		if full.MigratedFromChatID != 0 {
			info.MigratedFromChatID = toolkit.GroupChatID(full.MigratedFromChatID)
		}
		if raw != nil {
			info.AdminRights = adminRights(raw.AdminRights)
			info.Permissions = permissions(raw.DefaultBannedRights, raw.BannedRights)
		}
	}
	if info.Chat == nil {
		// Telegram did not send the chat along; identify it at least.
		info.Chat = &toolkit.Chat{}
		switch p := input.(type) {
		case *tg.InputPeerChat:
			info.Chat.ID, info.Chat.Type = toolkit.GroupChatID(p.ChatID), toolkit.TypeGroup
		case *tg.InputPeerChannel:
			info.Chat.ID, info.Chat.Type = toolkit.ChannelChatID(p.ChannelID), toolkit.TypeChannel
		}
	}
	info.Description, _ = toolkit.Truncate(res.FullChat.GetAbout(), maxAbout)
	return info
}

func inviteLink(invite tg.ExportedChatInviteClass) string {
	if exported, ok := invite.(*tg.ChatInviteExported); ok && !exported.Revoked {
		return exported.Link
	}
	return ""
}

func reactionNames(r tg.ChatReactionsClass) []string {
	switch v := r.(type) {
	case *tg.ChatReactionsAll:
		return []string{"all"}
	case *tg.ChatReactionsNone:
		return []string{"none"}
	case *tg.ChatReactionsSome:
		names := make([]string, 0, len(v.Reactions))
		for _, reaction := range v.Reactions {
			if emoji, ok := reaction.(*tg.ReactionEmoji); ok {
				names = append(names, emoji.Emoticon)
			}
		}
		return names
	}
	return nil
}

// adminRights lists the administrator rights that are granted.
func adminRights(r tg.ChatAdminRights) []string {
	var out []string
	for _, right := range []struct {
		granted bool
		name    string
	}{
		{r.ChangeInfo, "change_info"},
		{r.PostMessages, "post_messages"},
		{r.EditMessages, "edit_messages"},
		{r.DeleteMessages, "delete_messages"},
		{r.BanUsers, "ban_users"},
		{r.InviteUsers, "invite_users"},
		{r.PinMessages, "pin_messages"},
		{r.AddAdmins, "add_admins"},
		{r.ManageTopics, "manage_topics"},
		{r.ManageCall, "manage_video_chats"},
		{r.PostStories, "post_stories"},
		{r.EditStories, "edit_stories"},
		{r.DeleteStories, "delete_stories"},
		{r.Anonymous, "anonymous"},
		{r.Other, "other"},
	} {
		if right.granted {
			out = append(out, right.name)
		}
	}
	return out
}

// bannedRights lists what a set of restrictions forbids.
func bannedRights(r tg.ChatBannedRights) []string {
	var out []string
	for _, right := range []struct {
		banned bool
		name   string
	}{
		{r.ViewMessages, "view_messages"},
		{r.SendMessages, "send_messages"},
		{r.SendPlain, "send_text"},
		{r.SendMedia, "send_media"},
		{r.SendPhotos, "send_photos"},
		{r.SendVideos, "send_videos"},
		{r.SendRoundvideos, "send_video_notes"},
		{r.SendAudios, "send_audio"},
		{r.SendVoices, "send_voice"},
		{r.SendDocs, "send_files"},
		{r.SendStickers, "send_stickers"},
		{r.SendGifs, "send_gifs"},
		{r.SendPolls, "send_polls"},
		{r.SendInline, "use_inline_bots"},
		{r.EmbedLinks, "embed_links"},
		{r.InviteUsers, "invite_users"},
		{r.PinMessages, "pin_messages"},
		{r.ChangeInfo, "change_info"},
		{r.ManageTopics, "manage_topics"},
	} {
		if right.banned {
			out = append(out, right.name)
		}
	}
	return out
}

func permissions(defaults, own tg.ChatBannedRights) *Permissions {
	p := &Permissions{MembersCannot: bannedRights(defaults), YouCannot: bannedRights(own)}
	if len(p.YouCannot) > 0 {
		p.YouCannotUntil = untilTime(own.UntilDate)
	}
	if len(p.MembersCannot) == 0 && len(p.YouCannot) == 0 {
		return nil
	}
	return p
}

// untilTime renders the end of a restriction. Telegram uses a date in the
// far future (or zero) for "forever".
func untilTime(unix int) string {
	const forever = 30 * 365 * 24 * 60 * 60 // more than 30 years ahead
	if unix == 0 || int64(unix) > time.Now().Unix()+forever {
		return ""
	}
	return toolkit.FormatTime(unix)
}

// accountSelfID returns the user ID of the account, 0 if unknown.
func accountSelfID(acc core.Account) int64 {
	if self := acc.Self(); self != nil {
		return self.ID
	}
	return 0
}
