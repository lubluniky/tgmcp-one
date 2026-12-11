package readtools

import (
	"context"
	"strings"

	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

func registerSearchTools(r *toolkit.Registry) {
	toolkit.Register(r, readSpec("search_messages", "Search messages",
		`Search message texts. With "chat" it searches inside that chat and can filter by sender ("from"), by kind of content ("filter") and by forum topic; without "chat" it searches all chats of the account at once ("chat_type" narrows it to private chats, groups or channels). "query" is matched by whole words, case-insensitively; it may be empty when "filter" or "from" is given (e.g. all photos of a chat, everything a person wrote). "since" and "until" limit the date range. Results are newest first; each message of a global search names its chat. More results exist as long as a "next_cursor" is returned, even when a page holds fewer messages than "limit". Use it instead of reading a whole history with get_messages; then use get_messages with "around_id" to see a hit in context.`),
		searchMessages)

	toolkit.Register(r, readSpec("get_pinned_messages", "Get pinned messages",
		`List the pinned messages of a chat, newest first. The most recently pinned message is also given by get_chat as "pinned_message_id".`),
		getPinnedMessages)
}

// messageFilters maps the values of the "filter" argument to Telegram's
// search filters.
var messageFilters = map[string]func() tg.MessagesFilterClass{
	"photo":       func() tg.MessagesFilterClass { return &tg.InputMessagesFilterPhotos{} },
	"video":       func() tg.MessagesFilterClass { return &tg.InputMessagesFilterVideo{} },
	"photo_video": func() tg.MessagesFilterClass { return &tg.InputMessagesFilterPhotoVideo{} },
	"document":    func() tg.MessagesFilterClass { return &tg.InputMessagesFilterDocument{} },
	"link":        func() tg.MessagesFilterClass { return &tg.InputMessagesFilterURL{} },
	"gif":         func() tg.MessagesFilterClass { return &tg.InputMessagesFilterGif{} },
	"voice":       func() tg.MessagesFilterClass { return &tg.InputMessagesFilterVoice{} },
	"audio":       func() tg.MessagesFilterClass { return &tg.InputMessagesFilterMusic{} },
	"video_note":  func() tg.MessagesFilterClass { return &tg.InputMessagesFilterRoundVideo{} },
	"location":    func() tg.MessagesFilterClass { return &tg.InputMessagesFilterGeo{} },
	"contact":     func() tg.MessagesFilterClass { return &tg.InputMessagesFilterContacts{} },
	"poll":        func() tg.MessagesFilterClass { return &tg.InputMessagesFilterPoll{} },
	"mention":     func() tg.MessagesFilterClass { return &tg.InputMessagesFilterMyMentions{} },
	"pinned":      func() tg.MessagesFilterClass { return &tg.InputMessagesFilterPinned{} },
	"call":        func() tg.MessagesFilterClass { return &tg.InputMessagesFilterPhoneCalls{} },
}

// globalFilters are the filters Telegram supports in a search over all
// chats.
var globalFilters = map[string]bool{
	"photo": true, "video": true, "photo_video": true, "document": true, "link": true,
	"gif": true, "voice": true, "audio": true, "video_note": true,
}

func messageFilter(name string) (tg.MessagesFilterClass, string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return &tg.InputMessagesFilterEmpty{}, "", nil
	}
	build, ok := messageFilters[name]
	if !ok {
		return nil, "", toolkit.UserError("filter %q is unknown: use one of photo, video, photo_video, document, link, gif, voice, audio, video_note, location, contact, poll, mention, pinned, call", name)
	}
	return build(), name, nil
}

type searchMessagesIn struct {
	toolkit.AccountArg
	Query    string `json:"query,omitempty" jsonschema:"Words to look for. May be empty inside a chat when 'filter' or 'from' is given."`
	Chat     string `json:"chat,omitempty" jsonschema:"Chat to search in, as a string: a chat ID from another tool (e.g. '-1001234567890'), '@username', a t.me link, a contact's phone number, or 'me'. Omit to search all chats."`
	From     string `json:"from,omitempty" jsonschema:"Only messages sent by this user or chat (same formats as 'chat'; 'me' for the account itself). Needs 'chat'."`
	Filter   string `json:"filter,omitempty" jsonschema:"Only messages with this kind of content: photo, video, photo_video, document, link, gif, voice, audio, video_note, location, contact, poll, mention (messages that mention the account), pinned, call. Without 'chat' only the media kinds up to video_note work."`
	TopicID  int    `json:"topic_id,omitempty" jsonschema:"In a forum, search only this topic (a topic ID from list_topics). Needs 'chat'."`
	ChatType string `json:"chat_type,omitempty" jsonschema:"When searching all chats, only chats of this type: 'private', 'group' or 'channel'."`
	Since    string `json:"since,omitempty" jsonschema:"Only messages sent at or after this time: RFC 3339 (e.g. '2025-03-01T12:00:00Z') or a date ('2025-03-01', UTC)."`
	Until    string `json:"until,omitempty" jsonschema:"Only messages sent before this time: RFC 3339 or a date (UTC)."`
	Limit    int    `json:"limit,omitempty" jsonschema:"Maximum number of messages to return: 1-100, default 20."`
	Cursor   string `json:"cursor,omitempty" jsonschema:"The next_cursor of the previous call, to get the following page. Keep the other arguments the same."`
}

// SearchResult is a page of found messages.
type SearchResult struct {
	// Chat is the chat that was searched; absent for a search of all chats.
	Chat *toolkit.Chat `json:"chat,omitempty"`
	// Messages are the hits, newest first.
	Messages []*toolkit.Message `json:"messages"`
	// Total is the number of messages that match, when Telegram tells it.
	Total      int    `json:"total,omitempty"`
	NextCursor string `json:"next_cursor,omitempty"`
	// Note tells when the page was cut short.
	Note string `json:"note,omitempty"`
}

// searchCursor is the paging state of a search: inside a chat the ID of the
// last hit, across chats additionally Telegram's "rate" and the chat of the
// last hit.
type searchCursor struct {
	ID       int    `json:"i"`
	Rate     int    `json:"r,omitempty"`
	PeerKind string `json:"k,omitempty"`
	PeerID   int64  `json:"p,omitempty"`
	PeerHash int64  `json:"h,omitempty"`
}

const defaultSearchPage = 20

func searchMessages(ctx context.Context, c *toolkit.Call, in searchMessagesIn) (SearchResult, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return SearchResult{}, err
	}
	filter, filterName, err := messageFilter(in.Filter)
	if err != nil {
		return SearchResult{}, err
	}
	since, err := toolkit.ParseTime("since", in.Since)
	if err != nil {
		return SearchResult{}, err
	}
	until, err := toolkit.ParseTime("until", in.Until)
	if err != nil {
		return SearchResult{}, err
	}
	var minDate, maxDate int
	if !since.IsZero() {
		minDate = int(since.Unix())
	}
	if !until.IsZero() {
		maxDate = int(until.Unix())
	}
	var cur searchCursor
	if in.Cursor != "" {
		if err := toolkit.DecodeCursor(in.Cursor, &cur); err != nil {
			return SearchResult{}, err
		}
	}
	limit := toolkit.Limit(in.Limit, defaultSearchPage, maxPage)
	query := strings.TrimSpace(in.Query)

	if strings.TrimSpace(in.Chat) == "" {
		switch {
		case in.From != "" || in.TopicID != 0:
			return SearchResult{}, toolkit.UserError("\"from\" and \"topic_id\" work only inside a chat: pass \"chat\" as well")
		case filterName != "" && !globalFilters[filterName]:
			return SearchResult{}, toolkit.UserError("filter %q works only inside a chat: pass \"chat\" as well", filterName)
		case query == "" && filterName == "":
			return SearchResult{}, toolkit.UserError("query is required to search all chats: pass words to look for, or a \"chat\" to list its messages by filter")
		}
		req := &tg.MessagesSearchGlobalRequest{
			Q:          query,
			Filter:     filter,
			MinDate:    minDate,
			MaxDate:    maxDate,
			OffsetRate: cur.Rate,
			OffsetPeer: cur.inputPeer(),
			OffsetID:   cur.ID,
			Limit:      limit,
		}
		switch strings.ToLower(strings.TrimSpace(in.ChatType)) {
		case "":
		case "private", "user", "users":
			req.UsersOnly = true
		case "group", "groups":
			req.GroupsOnly = true
		case "channel", "channels":
			req.BroadcastsOnly = true
		default:
			return SearchResult{}, toolkit.UserError("chat_type %q is unknown: use private, group or channel", in.ChatType)
		}
		res, err := acc.API().MessagesSearchGlobal(ctx, req)
		if err != nil {
			return SearchResult{}, err
		}
		return searchPage(ctx, acc, nil, res, cur, true), nil
	}

	if in.ChatType != "" {
		return SearchResult{}, toolkit.UserError("\"chat_type\" applies only to a search of all chats: omit it or omit \"chat\"")
	}
	peer, err := c.Peer(ctx, acc, in.Chat)
	if err != nil {
		return SearchResult{}, err
	}
	req := &tg.MessagesSearchRequest{
		Peer:     peer.InputPeer(),
		Q:        query,
		Filter:   filter,
		MinDate:  minDate,
		MaxDate:  maxDate,
		OffsetID: cur.ID,
		Limit:    limit,
	}
	if in.From != "" {
		from, err := acc.ResolvePeer(ctx, in.From)
		if err != nil {
			return SearchResult{}, err
		}
		req.SetFromID(from.InputPeer())
	}
	if in.TopicID != 0 {
		req.SetTopMsgID(in.TopicID)
	}
	if query == "" && filterName == "" && in.From == "" {
		return SearchResult{}, toolkit.UserError("nothing to search for: pass \"query\", \"filter\" or \"from\"; to simply read the chat use get_messages")
	}
	res, err := acc.API().MessagesSearch(ctx, req)
	if err != nil {
		return SearchResult{}, err
	}
	return searchPage(ctx, acc, peer, res, cur, false), nil
}

// searchPage renders a page of search results. prev is the cursor the page
// was requested with. global marks a search over all chats: its messages
// name their chats and its cursor carries the chat of the last hit.
func searchPage(ctx context.Context, acc core.Account, peer peers.Peer, res tg.MessagesMessagesClass, prev searchCursor, global bool) SearchResult {
	page := unpackMessages(res)
	out := SearchResult{Total: page.total}
	if peer != nil {
		out.Chat = toolkit.RenderPeer(peer)
	}
	// A page shorter than the limit is not the end, see messagePage.hasMore.
	more := page.hasMore(prev == searchCursor{})
	msgs := make([]*toolkit.Message, 0, len(page.messages))
	raw := make([]tg.MessageClass, 0, len(page.messages))
	for _, m := range page.messages {
		rendered := toolkit.RenderMessage(ctx, acc, m, page.entities)
		if rendered == nil {
			continue
		}
		if global {
			rendered.Chat = toolkit.RenderPeerRef(messagePeer(m), page.entities, acc.Self())
		}
		msgs = append(msgs, rendered)
		raw = append(raw, m)
	}
	cut := false
	if keep := fitBudget(msgs); keep < len(msgs) {
		msgs, raw, more, cut = msgs[:keep], raw[:keep], true, true
		out.Note = "The page was cut short because the messages are long; continue with next_cursor."
	}
	out.Messages = msgs
	if !more || len(raw) == 0 {
		return out
	}
	last := raw[len(raw)-1]
	cur := searchCursor{ID: messageID(last)}
	if global {
		// The global search pages by "rate": the next_rate of the answer or,
		// when Telegram sends none, the date of the last message returned. A
		// page that was cut short ends at another message than the one
		// next_rate belongs to, so its date is used as well.
		cur.Rate = page.nextRate
		if cur.Rate == 0 || cut {
			cur.Rate = messageDate(last)
		}
		cur.setPeer(messagePeer(last), page.entities)
	}
	if cur == prev {
		// The same position again: stop instead of repeating the page.
		return out
	}
	out.NextCursor = toolkit.EncodeCursor(cur)
	return out
}

func (c searchCursor) inputPeer() tg.InputPeerClass {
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

// setPeer stores the chat of the last hit. Telegram uses the offset peer
// only to order results, so a chat that did not come with the answer is
// given without its access hash rather than ending the paging.
func (c *searchCursor) setPeer(peer tg.PeerClass, ents tg.Entities) {
	switch p := peer.(type) {
	case *tg.PeerUser:
		c.PeerKind, c.PeerID = "u", p.UserID
		if u := ents.Users[p.UserID]; u != nil {
			c.PeerHash = u.AccessHash
		}
	case *tg.PeerChat:
		c.PeerKind, c.PeerID = "g", p.ChatID
	case *tg.PeerChannel:
		c.PeerKind, c.PeerID = "c", p.ChannelID
		if ch := ents.Channels[p.ChannelID]; ch != nil {
			c.PeerHash = ch.AccessHash
		}
	}
}

type getPinnedIn struct {
	toolkit.AccountArg
	Chat   string `json:"chat" jsonschema:"Chat whose pinned messages to list, as a string: a chat ID from another tool (e.g. '-1001234567890'), '@username', a t.me link, a contact's phone number, or 'me'."`
	Limit  int    `json:"limit,omitempty" jsonschema:"Maximum number of messages to return: 1-100, default 20."`
	Cursor string `json:"cursor,omitempty" jsonschema:"The next_cursor of the previous call, to get the following page."`
}

func getPinnedMessages(ctx context.Context, c *toolkit.Call, in getPinnedIn) (SearchResult, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return SearchResult{}, err
	}
	peer, err := c.Peer(ctx, acc, in.Chat)
	if err != nil {
		return SearchResult{}, err
	}
	var cur searchCursor
	if in.Cursor != "" {
		if err := toolkit.DecodeCursor(in.Cursor, &cur); err != nil {
			return SearchResult{}, err
		}
	}
	limit := toolkit.Limit(in.Limit, defaultSearchPage, maxPage)
	res, err := acc.API().MessagesSearch(ctx, &tg.MessagesSearchRequest{
		Peer:     peer.InputPeer(),
		Filter:   &tg.InputMessagesFilterPinned{},
		OffsetID: cur.ID,
		Limit:    limit,
	})
	if err != nil {
		return SearchResult{}, err
	}
	return searchPage(ctx, acc, peer, res, cur, false), nil
}
