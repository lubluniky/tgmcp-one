package readtools

import (
	"context"

	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// Folder describes a chat folder.
type Folder struct {
	// ID is the folder ID to pass as "folder" to list_chats; 0 is the
	// built-in "All chats".
	ID    int    `json:"id"`
	Title string `json:"title"`
	// Kind is "all" (the built-in list of all chats), "custom" (a folder
	// defined by rules) or "shared" (a folder shared by a link: only the
	// listed chats).
	Kind  string `json:"kind"`
	Emoji string `json:"emoji,omitempty"`
	// Includes lists the kinds of chats the folder takes in by rule:
	// "contacts", "non_contacts", "groups", "channels", "bots".
	Includes []string `json:"includes,omitempty"`
	// Excludes lists what the folder leaves out: "muted", "read", "archived".
	Excludes []string `json:"excludes,omitempty"`
	// ChatIDs are the chats added to the folder explicitly (pinned ones
	// first), capped; ChatCount is how many there are.
	ChatIDs   []int64 `json:"chat_ids,omitempty"`
	ChatCount int     `json:"chat_count,omitempty"`
	// ExcludedChatIDs are the chats removed from the folder explicitly,
	// capped.
	ExcludedChatIDs []int64 `json:"excluded_chat_ids,omitempty"`
}

// maxFolderChats caps the chat IDs listed per folder.
const maxFolderChats = 100

type listFoldersIn struct {
	toolkit.AccountArg
}

type listFoldersOut struct {
	Folders []Folder `json:"folders"`
}

func listFolders(ctx context.Context, c *toolkit.Call, in listFoldersIn) (listFoldersOut, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return listFoldersOut{}, err
	}
	res, err := acc.API().MessagesGetDialogFilters(ctx)
	if err != nil {
		return listFoldersOut{}, err
	}
	self := accountSelfID(acc)
	out := listFoldersOut{Folders: make([]Folder, 0, len(res.Filters))}
	for _, f := range res.Filters {
		switch v := f.(type) {
		case *tg.DialogFilterDefault:
			out.Folders = append(out.Folders, Folder{ID: 0, Title: "All chats", Kind: "all"})
		case *tg.DialogFilter:
			folder := Folder{ID: v.ID, Title: v.Title.Text, Kind: "custom", Emoji: v.Emoticon}
			for _, rule := range []struct {
				on   bool
				name string
			}{
				{v.Contacts, "contacts"}, {v.NonContacts, "non_contacts"}, {v.Groups, "groups"},
				{v.Broadcasts, "channels"}, {v.Bots, "bots"},
			} {
				if rule.on {
					folder.Includes = append(folder.Includes, rule.name)
				}
			}
			for _, rule := range []struct {
				on   bool
				name string
			}{{v.ExcludeMuted, "muted"}, {v.ExcludeRead, "read"}, {v.ExcludeArchived, "archived"}} {
				if rule.on {
					folder.Excludes = append(folder.Excludes, rule.name)
				}
			}
			included := peerIDs(append(append([]tg.InputPeerClass{}, v.PinnedPeers...), v.IncludePeers...), self)
			folder.ChatCount = len(included)
			folder.ChatIDs = capIDs(included)
			folder.ExcludedChatIDs = capIDs(peerIDs(v.ExcludePeers, self))
			out.Folders = append(out.Folders, folder)
		case *tg.DialogFilterChatlist:
			included := peerIDs(append(append([]tg.InputPeerClass{}, v.PinnedPeers...), v.IncludePeers...), self)
			out.Folders = append(out.Folders, Folder{
				ID: v.ID, Title: v.Title.Text, Kind: "shared", Emoji: v.Emoticon,
				ChatIDs: capIDs(included), ChatCount: len(included),
			})
		}
	}
	return out, nil
}

func capIDs(ids []int64) []int64 {
	if len(ids) > maxFolderChats {
		return ids[:maxFolderChats]
	}
	return ids
}

// peerIDs converts the peers of a folder to chat IDs, without duplicates.
func peerIDs(input []tg.InputPeerClass, self int64) []int64 {
	seen := make(map[int64]bool, len(input))
	var ids []int64
	for _, p := range input {
		id := inputPeerID(p, self)
		if id == 0 || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids
}

// inputPeerID returns the chat ID of an input peer, 0 if it has none.
func inputPeerID(p tg.InputPeerClass, self int64) int64 {
	switch v := p.(type) {
	case *tg.InputPeerSelf:
		return toolkit.UserChatID(self)
	case *tg.InputPeerUser:
		return toolkit.UserChatID(v.UserID)
	case *tg.InputPeerChat:
		return toolkit.GroupChatID(v.ChatID)
	case *tg.InputPeerChannel:
		return toolkit.ChannelChatID(v.ChannelID)
	}
	return 0
}

// folderMatcher decides whether a chat belongs to a chat folder. Telegram
// has no request that lists the chats of a folder: like the apps, the chats
// the folder names are asked for one by one and its rules are applied to the
// chat list.
type folderMatcher struct {
	included, excluded map[int64]bool
	// rules is nil for a shared folder, which holds only its listed chats.
	rules *tg.DialogFilter
	// pinned and others are the chats the folder names explicitly, each
	// once: the ones pinned in it, in its order, and the rest. They are
	// input peers: they carry the access hashes a request needs.
	pinned, others []tg.InputPeerClass
}

// loadFolder fetches the folders of the account and returns the matcher of
// the folder with the given ID.
func loadFolder(ctx context.Context, acc core.Account, id int) (*folderMatcher, error) {
	res, err := acc.API().MessagesGetDialogFilters(ctx)
	if err != nil {
		return nil, err
	}
	self := accountSelfID(acc)
	set := func(list []tg.InputPeerClass) map[int64]bool {
		out := map[int64]bool{}
		for _, peerID := range peerIDs(list, self) {
			out[peerID] = true
		}
		return out
	}
	named := func(rules *tg.DialogFilter, pinned, include, exclude []tg.InputPeerClass) *folderMatcher {
		f := &folderMatcher{included: map[int64]bool{}, excluded: set(exclude), rules: rules}
		for i, list := range [][]tg.InputPeerClass{pinned, include} {
			for _, p := range list {
				peerID := inputPeerID(p, self)
				if peerID == 0 || f.included[peerID] {
					continue
				}
				f.included[peerID] = true
				if i == 0 {
					f.pinned = append(f.pinned, p)
				} else {
					f.others = append(f.others, p)
				}
			}
		}
		return f
	}
	for _, f := range res.Filters {
		switch v := f.(type) {
		case *tg.DialogFilter:
			if v.ID == id {
				return named(v, v.PinnedPeers, v.IncludePeers, v.ExcludePeers), nil
			}
		case *tg.DialogFilterChatlist:
			if v.ID == id {
				return named(nil, v.PinnedPeers, v.IncludePeers, nil), nil
			}
		}
	}
	return nil, toolkit.UserError("there is no chat folder with ID %d: call list_folders to see the folders and their IDs", id)
}

// byKind reports whether the folder takes in chats by rule, on top of the
// ones it names. A folder that does not is complete with its named chats.
func (f *folderMatcher) byKind() bool {
	r := f.rules
	return r != nil && (r.Contacts || r.NonContacts || r.Groups || r.Broadcasts || r.Bots)
}

// matches reports whether the rules of the folder take in a chat of the chat
// list. The chats the folder names explicitly are not its business: they are
// listed before the chat list is read, whatever the rules exclude.
func (f *folderMatcher) matches(d *tg.Dialog, entry Dialog) bool {
	chat := entry.Chat
	if f.rules == nil || f.included[chat.ID] || f.excluded[chat.ID] {
		return false
	}
	var byKind bool
	switch chat.Type {
	case toolkit.TypeBot:
		byKind = f.rules.Bots
	case toolkit.TypeUser:
		byKind = (chat.IsContact && f.rules.Contacts) || (!chat.IsContact && f.rules.NonContacts)
	case toolkit.TypeGroup, toolkit.TypeSupergroup:
		byKind = f.rules.Groups
	case toolkit.TypeChannel:
		byKind = f.rules.Broadcasts
	}
	if !byKind {
		return false
	}
	// A muted or read chat with an unread mention still shows up, as in the
	// apps.
	if f.rules.ExcludeMuted && entry.Muted && d.UnreadMentionsCount == 0 {
		return false
	}
	if f.rules.ExcludeRead && d.UnreadCount == 0 && !d.UnreadMark && d.UnreadMentionsCount == 0 {
		return false
	}
	if f.rules.ExcludeArchived && d.FolderID == 1 {
		return false
	}
	return true
}

// Topic describes a forum topic.
type Topic struct {
	// ID is the topic ID to pass as "topic_id"; 1 is the "General" topic.
	ID     int    `json:"id"`
	Title  string `json:"title"`
	Closed bool   `json:"closed,omitempty"`
	Pinned bool   `json:"pinned,omitempty"`
	// Hidden: the "General" topic was hidden by the administrators.
	Hidden          bool `json:"hidden,omitempty"`
	UnreadCount     int  `json:"unread_count,omitempty"`
	UnreadMentions  int  `json:"unread_mentions,omitempty"`
	UnreadReactions int  `json:"unread_reactions,omitempty"`
	// Creator is who created the topic.
	Creator *toolkit.PeerRef `json:"creator,omitempty"`
	// Created is when the topic was created.
	Created string `json:"created,omitempty"`
	// LastMessage previews the latest message of the topic.
	LastMessage *MessagePreview `json:"last_message,omitempty"`
}

type listTopicsIn struct {
	toolkit.AccountArg
	Chat   string `json:"chat" jsonschema:"The forum, as a string: a chat ID from another tool (e.g. '-1001234567890'), '@username' or a t.me link."`
	Query  string `json:"query,omitempty" jsonschema:"Only topics whose title contains this text."`
	Limit  int    `json:"limit,omitempty" jsonschema:"Maximum number of topics to return: 1-100, default 30."`
	Cursor string `json:"cursor,omitempty" jsonschema:"The next_cursor of the previous call, to get the following page. Keep the other arguments the same."`
}

type listTopicsOut struct {
	Topics []Topic `json:"topics"`
	// Total is the number of topics that match.
	Total      int    `json:"total,omitempty"`
	NextCursor string `json:"next_cursor,omitempty"`
}

// topicCursor is the paging state of list_topics.
type topicCursor struct {
	// Date, ID and Topic locate the last topic of the previous page: the
	// date and ID of its latest message, and its own ID.
	Date  int `json:"d,omitempty"`
	ID    int `json:"i,omitempty"`
	Topic int `json:"t,omitempty"`
	// Skip is the number of topics to skip from the top of the list. It is
	// used while the page boundary is among the pinned topics, which are not
	// ordered by date.
	Skip int `json:"s,omitempty"`
}

// fromTop reports whether the cursor asks for the top of the list.
func (c topicCursor) fromTop() bool { return c.Date == 0 && c.ID == 0 && c.Topic == 0 }

func listTopics(ctx context.Context, c *toolkit.Call, in listTopicsIn) (listTopicsOut, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return listTopicsOut{}, err
	}
	peer, err := c.Peer(ctx, acc, in.Chat)
	if err != nil {
		return listTopicsOut{}, err
	}
	if chat := toolkit.RenderPeer(peer); chat.Type != toolkit.TypeSupergroup || !chat.Forum {
		// The message goes to the audit log as well: no chat title in it.
		return listTopicsOut{}, toolkit.UserError("chat %d is not a forum, so it has no topics: read it with get_messages without \"topic_id\"", chat.ID)
	}
	var cur topicCursor
	if in.Cursor != "" {
		if err := toolkit.DecodeCursor(in.Cursor, &cur); err != nil {
			return listTopicsOut{}, err
		}
		if cur.Skip < 0 || cur.Skip >= 2*maxPage || (cur.Skip != 0 && !cur.fromTop()) {
			return listTopicsOut{}, toolkit.UserError("cursor is invalid: pass the \"next_cursor\" value returned by the previous call of this tool unchanged, or omit it to start from the beginning")
		}
	}
	limit := toolkit.Limit(in.Limit, defaultPage, maxPage)
	// What the real server does: the top of the list is every pinned topic
	// followed by the "limit" most recent topics that are not among them, so
	// it can be longer than "limit"; a page that continues from an offset is
	// ordered by date alone and brings the pinned topics again, each at the
	// place of its latest message. So the top is cut to "limit" (the cursor
	// counts from the top until the pinned topics are behind), and later
	// pages leave the pinned topics out.
	top := cur.fromTop()
	req := &tg.MessagesGetForumTopicsRequest{
		Peer:        peer.InputPeer(),
		Q:           in.Query,
		OffsetDate:  cur.Date,
		OffsetID:    cur.ID,
		OffsetTopic: cur.Topic,
		Limit:       limit,
	}
	if top {
		req.Limit = min(cur.Skip+limit, maxPage)
	}
	res, err := acc.API().MessagesGetForumTopics(ctx, req)
	if err != nil {
		return listTopicsOut{}, err
	}
	ents := toolkit.EntitiesFrom(res.Users, res.Chats)
	previews := map[int]*toolkit.Message{}
	for _, m := range toolkit.RenderMessages(ctx, acc, res.Messages, ents) {
		previews[m.ID] = m
	}
	dates := map[int]int{}
	for _, m := range res.Messages {
		dates[messageID(m)] = messageDate(m)
	}
	// offset is the cursor that continues after a topic: the date of its
	// latest message, or its creation date when Telegram orders the list by
	// creation (or did not send the message along). A zero date would start
	// from the top again.
	offset := func(topic *tg.ForumTopic) topicCursor {
		date := dates[topic.TopMessage]
		if res.OrderByCreateDate || date == 0 {
			date = topic.Date
		}
		return topicCursor{Date: date, ID: topic.TopMessage, Topic: topic.ID}
	}
	var topics []*tg.ForumTopic
	for _, t := range res.Topics {
		if topic, ok := t.(*tg.ForumTopic); ok {
			topics = append(topics, topic)
		}
	}

	out := listTopicsOut{Topics: make([]Topic, 0, min(len(topics), limit)), Total: res.Count}
	add := func(topic *tg.ForumTopic) {
		out.Topics = append(out.Topics, Topic{
			ID:              topic.ID,
			Title:           topic.Title,
			Closed:          topic.Closed,
			Pinned:          topic.Pinned,
			Hidden:          topic.Hidden,
			UnreadCount:     topic.UnreadCount,
			UnreadMentions:  topic.UnreadMentionsCount,
			UnreadReactions: topic.UnreadReactionsCount,
			Creator:         toolkit.RenderPeerRef(topic.FromID, ents, acc.Self()),
			Created:         toolkit.FormatTime(topic.Date),
			LastMessage:     previewOf(previews[topic.TopMessage], false),
		})
	}

	// Telegram chooses the page size and may return fewer topics than asked
	// for, so a short page is not the end: the list ends with an empty page,
	// or with a top of the list that holds every topic Telegram counted.
	// Deleted topics do not count towards it.
	var next topicCursor
	more := len(res.Topics) > 0
	if top {
		start := min(cur.Skip, len(topics))
		end := min(start+limit, len(topics))
		for _, topic := range topics[start:end] {
			add(topic)
		}
		switch {
		case end > start && !topics[end-1].Pinned:
			// Past the pinned topics: from here the list is ordered by date.
			next = offset(topics[end-1])
		case end < len(topics):
			// Still among the pinned topics, which no date can page.
			next = topicCursor{Skip: end}
		default:
			// The answer was pinned topics only. The most recent of them is
			// at or above every topic that the answer left out; pinned ones
			// that come again are dropped below.
			for _, topic := range topics {
				if o := offset(topic); o.Date > next.Date {
					next = o
				}
			}
		}
		if end == len(topics) && res.Count > 0 && len(topics) >= res.Count {
			more = false
		}
	} else {
		for _, topic := range topics {
			if !topic.Pinned {
				add(topic)
			}
		}
		if len(topics) > 0 {
			next = offset(topics[len(topics)-1])
		}
	}
	if more && next != (topicCursor{}) && next != cur {
		out.NextCursor = toolkit.EncodeCursor(next)
	}
	return out, nil
}
