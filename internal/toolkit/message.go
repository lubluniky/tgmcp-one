package toolkit

import (
	"context"
	"strconv"
	"time"

	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

// maxQuoteText caps the quoted part of a reply.
const maxQuoteText = 300

// Message is the LLM-facing description of a message.
type Message struct {
	// ID is the message ID, unique inside its chat (inside the account for
	// private chats and basic groups).
	ID     int   `json:"id"`
	ChatID int64 `json:"chat_id"`
	// Chat names the chat. It is set only by tools whose results span several
	// chats (global search, updates); elsewhere the chat is known.
	Chat *PeerRef `json:"chat,omitempty"`
	// Date is when the message was sent, RFC 3339 in UTC. For a scheduled
	// message it is when it will be sent.
	Date string `json:"date"`
	// Sender is who sent the message: a user, or the chat itself for channel
	// posts and anonymous group administrators.
	Sender *PeerRef `json:"sender,omitempty"`
	// Out is true for messages sent by the account itself.
	Out bool `json:"out,omitempty"`

	// Text is the text or the caption, with formatting as Markdown (see
	// FormatText). For a rich message it is the whole post rendered as
	// Markdown, after the ordinary text if there is one.
	Text string `json:"text,omitempty"`
	// Rich: the text was rendered from a rich message (an article-like post);
	// media inside it is described in place.
	Rich bool `json:"rich,omitempty"`
	// RichPartial: Telegram sent only the first part of the rich message, so
	// the text is the beginning of a longer post.
	RichPartial bool `json:"rich_partial,omitempty"`
	// Action describes a service message ("added Bob", "pinned message 42");
	// such messages have no text.
	Action string `json:"action,omitempty"`
	// Media describes the attachment.
	Media *Media `json:"media,omitempty"`

	// ReplyTo is the message this one replies to.
	ReplyTo *Reply `json:"reply_to,omitempty"`
	// TopicID is the forum topic the message belongs to (1 is "General").
	TopicID int `json:"topic_id,omitempty"`
	// ThreadID is the ID of the message that starts the reply thread or the
	// comment thread this message belongs to, outside of forums. It is set
	// for replies to replies; a direct reply to the first message of a thread
	// has only ReplyTo.
	ThreadID int `json:"thread_id,omitempty"`
	// Forward tells where a forwarded message comes from.
	Forward *Forward `json:"forward,omitempty"`
	// ViaBot is the inline bot the message was sent through.
	ViaBot *PeerRef `json:"via_bot,omitempty"`

	// EditDate is when the message was last edited.
	EditDate string `json:"edit_date,omitempty"`
	// Views and Forwards are the counters of channel posts.
	Views    int `json:"views,omitempty"`
	Forwards int `json:"forwards,omitempty"`
	// ReplyCount is the number of replies in the thread of this message, or
	// of comments under a channel post.
	ReplyCount int `json:"reply_count,omitempty"`
	// CommentsChatID is the discussion group that holds the comments of a
	// channel post (see get_thread).
	CommentsChatID int64 `json:"comments_chat_id,omitempty"`
	// Signature is the author name shown on a channel post.
	Signature string `json:"signature,omitempty"`

	Pinned bool `json:"pinned,omitempty"`
	// Mentioned: the message mentions the account or replies to it.
	Mentioned bool `json:"mentioned,omitempty"`
	// Silent: the message was sent without a notification.
	Silent bool `json:"silent,omitempty"`
	// Protected: the message cannot be forwarded or saved.
	Protected bool `json:"protected,omitempty"`
	// AlbumID groups the messages of one album (several photos or files sent
	// together): they share the same value.
	AlbumID string `json:"album_id,omitempty"`

	// Reactions summarizes the reactions, most used first as Telegram sends
	// them.
	Reactions []Reaction `json:"reactions,omitempty"`
	// Buttons are the buttons under the message (inline keyboard) or the
	// custom keyboard a bot sent with it.
	Buttons []Button `json:"buttons,omitempty"`
}

// Reply tells what a message replies to.
type Reply struct {
	// MessageID is the ID of the replied-to message.
	MessageID int `json:"message_id,omitempty"`
	// ChatID is set when the replied-to message is in another chat.
	ChatID int64 `json:"chat_id,omitempty"`
	// Quote is the part of the message that was quoted, capped in length.
	Quote string `json:"quote,omitempty"`
	// StoryID is set when the message replies to a story of the user
	// StoryChatID.
	StoryID     int   `json:"story_id,omitempty"`
	StoryChatID int64 `json:"story_chat_id,omitempty"`
}

// Forward tells where a forwarded message comes from.
type Forward struct {
	// From is the original sender or channel. It is nil when the sender hides
	// their account; then FromName is all there is.
	From     *PeerRef `json:"from,omitempty"`
	FromName string   `json:"from_name,omitempty"`
	// Date is when the original message was sent.
	Date string `json:"date,omitempty"`
	// MessageID is the ID of the original post, for forwards from a channel.
	MessageID int `json:"message_id,omitempty"`
	// Signature is the author name of the original channel post.
	Signature string `json:"signature,omitempty"`
}

// Reaction is one kind of reaction on a message.
type Reaction struct {
	// Emoji is the emoji; "custom:<id>" for a custom emoji and "paid" for a
	// paid (star) reaction.
	Emoji string `json:"emoji"`
	Count int    `json:"count"`
	// Chosen: the account itself reacted with it.
	Chosen bool `json:"chosen,omitempty"`
}

// Button is a button of a message.
type Button struct {
	// Index is the position of the button counting all buttons of the message
	// row by row, left to right, from 0. Tools that press a button take it.
	Index int `json:"index"`
	// Row is the row of the button, from 0.
	Row  int    `json:"row"`
	Text string `json:"text"`
	// Kind tells what the button does: "callback" (asks the bot), "url",
	// "web_app", "login_url", "switch_inline", "game", "buy", "user_profile",
	// "copy" (copies Value), "keyboard" (a custom keyboard button: pressing it
	// sends its text as a message), "request" (asks to share a phone number,
	// location, poll, user or chat), or "other".
	Kind string `json:"kind"`
	// URL is the address of a "url", "web_app" or "login_url" button.
	URL string `json:"url,omitempty"`
	// Value is the text of a "copy" button or the query of a "switch_inline"
	// button.
	Value string `json:"value,omitempty"`
}

// FormatTime renders a Unix timestamp from Telegram as RFC 3339 in UTC.
func FormatTime(unix int) string {
	if unix == 0 {
		return ""
	}
	return time.Unix(int64(unix), 0).UTC().Format(time.RFC3339)
}

// renderer holds what is needed to describe the messages of one response.
type renderer struct {
	ents tg.Entities
	self *tg.User
}

func newRenderer(acc core.Account, ents tg.Entities) *renderer {
	r := &renderer{ents: ents}
	if acc != nil {
		r.self = acc.Self()
	}
	return r
}

// RenderMessage describes a message. ents are the users and chats that came
// with the message (see EntitiesFrom); acc tells who "self" is. Peers that
// are in neither are described by their ID only: rendering never makes
// requests to Telegram. It returns nil for an empty message.
func RenderMessage(_ context.Context, acc core.Account, m tg.MessageClass, ents tg.Entities) *Message {
	return newRenderer(acc, ents).message(m)
}

// RenderMessages describes messages, skipping empty ones and keeping the
// order.
func RenderMessages(_ context.Context, acc core.Account, ms []tg.MessageClass, ents tg.Entities) []*Message {
	r := newRenderer(acc, ents)
	out := make([]*Message, 0, len(ms))
	for _, m := range ms {
		if rendered := r.message(m); rendered != nil {
			out = append(out, rendered)
		}
	}
	return out
}

// SentMessages describes the messages contained in the Updates returned by a
// request that sends, edits or forwards messages, in the order Telegram
// returned them.
//
// Telegram answers a plain text message to a user or basic group with
// tg.UpdateShortSentMessage, which carries neither the chat nor the text:
// the result is then empty, and the caller describes the message from its
// own arguments and the ID and date of that update.
func SentMessages(_ context.Context, acc core.Account, upd tg.UpdatesClass) []*Message {
	var (
		updates []tg.UpdateClass
		ents    tg.Entities
	)
	switch u := upd.(type) {
	case *tg.Updates:
		updates, ents = u.Updates, EntitiesFrom(u.Users, u.Chats)
	case *tg.UpdatesCombined:
		updates, ents = u.Updates, EntitiesFrom(u.Users, u.Chats)
	case *tg.UpdateShort:
		updates = []tg.UpdateClass{u.Update}
	case *tg.UpdateShortMessage:
		return compact(newRenderer(acc, ents).message(&tg.Message{
			Out: u.Out, Mentioned: u.Mentioned, Silent: u.Silent, ID: u.ID,
			PeerID: &tg.PeerUser{UserID: u.UserID}, Date: u.Date, Message: u.Message,
			Entities: u.Entities, FwdFrom: u.FwdFrom, ViaBotID: u.ViaBotID, ReplyTo: u.ReplyTo,
		}))
	case *tg.UpdateShortChatMessage:
		return compact(newRenderer(acc, ents).message(&tg.Message{
			Out: u.Out, Mentioned: u.Mentioned, Silent: u.Silent, ID: u.ID,
			FromID: &tg.PeerUser{UserID: u.FromID}, PeerID: &tg.PeerChat{ChatID: u.ChatID},
			Date: u.Date, Message: u.Message, Entities: u.Entities, FwdFrom: u.FwdFrom,
			ViaBotID: u.ViaBotID, ReplyTo: u.ReplyTo,
		}))
	}
	r := newRenderer(acc, ents)
	var out []*Message
	for _, update := range updates {
		var m tg.MessageClass
		switch v := update.(type) {
		case *tg.UpdateNewMessage:
			m = v.Message
		case *tg.UpdateNewChannelMessage:
			m = v.Message
		case *tg.UpdateNewScheduledMessage:
			m = v.Message
		case *tg.UpdateEditMessage:
			m = v.Message
		case *tg.UpdateEditChannelMessage:
			m = v.Message
		}
		if rendered := r.message(m); rendered != nil {
			out = append(out, rendered)
		}
	}
	return out
}

func compact(m *Message) []*Message {
	if m == nil {
		return nil
	}
	return []*Message{m}
}

func (r *renderer) message(m tg.MessageClass) *Message {
	switch msg := m.(type) {
	case *tg.Message:
		if msg == nil {
			return nil
		}
		return r.regular(msg)
	case *tg.MessageService:
		if msg == nil {
			return nil
		}
		out := &Message{
			ID:        msg.ID,
			ChatID:    PeerID(msg.PeerID),
			Date:      FormatTime(msg.Date),
			Sender:    r.sender(msg.FromID, msg.PeerID, msg.Out, msg.Post),
			Out:       msg.Out,
			Action:    r.actionText(msg),
			Mentioned: msg.Mentioned,
			Reactions: renderReactions(msg.Reactions),
		}
		// The reply header of a service message points at its subject (the
		// pinned message, the topic); only the topic is worth keeping.
		_, out.TopicID, _ = r.reply(msg.ReplyTo)
		return out
	}
	return nil
}

func (r *renderer) regular(msg *tg.Message) *Message {
	out := &Message{
		ID:        msg.ID,
		ChatID:    PeerID(msg.PeerID),
		Date:      FormatTime(msg.Date),
		Sender:    r.sender(msg.FromID, msg.PeerID, msg.Out, msg.Post),
		Out:       msg.Out,
		Text:      FormatText(msg.Message, msg.Entities),
		Media:     RenderMedia(msg.Media),
		Views:     msg.Views,
		Forwards:  msg.Forwards,
		Signature: msg.PostAuthor,
		Pinned:    msg.Pinned,
		Mentioned: msg.Mentioned,
		Silent:    msg.Silent,
		Protected: msg.Noforwards,
		Reactions: renderReactions(msg.Reactions),
		Buttons:   renderButtons(msg.ReplyMarkup),
	}
	// An article-like post carries its content in a rich message, usually
	// with no ordinary text at all. The field is read without asking the
	// flag: an absent rich message has no blocks and renders as nothing.
	if rich := renderRichMessage(&msg.RichMessage, maxRichText); rich != "" {
		out.Text = joinBlocks(out.Text, rich)
		out.Rich = true
		out.RichPartial = msg.RichMessage.Part
	}
	// An "edit" that only changed reactions or the keyboard is hidden by the
	// apps, too.
	if !msg.EditHide {
		out.EditDate = FormatTime(msg.EditDate)
	}
	if msg.GroupedID != 0 {
		out.AlbumID = strconv.FormatInt(msg.GroupedID, 10)
	}
	out.ReplyTo, out.TopicID, out.ThreadID = r.reply(msg.ReplyTo)
	out.Forward = r.forward(msg.FwdFrom)
	if msg.ViaBotID != 0 {
		out.ViaBot = RenderPeerRef(&tg.PeerUser{UserID: msg.ViaBotID}, r.ents, r.self)
	}
	out.ReplyCount = msg.Replies.Replies
	if msg.Replies.Comments && msg.Replies.ChannelID != 0 {
		out.CommentsChatID = ChannelChatID(msg.Replies.ChannelID)
	}
	return out
}

// sender tells who sent a message. Telegram omits the sender where it follows
// from the chat: in private chats, in channel posts and for anonymous group
// administrators.
func (r *renderer) sender(from, peer tg.PeerClass, out, post bool) *PeerRef {
	if from != nil {
		return RenderPeerRef(from, r.ents, r.self)
	}
	if _, private := peer.(*tg.PeerUser); private {
		if out && r.self != nil {
			return RenderPeerRef(&tg.PeerUser{UserID: r.self.ID}, r.ents, r.self)
		}
		if out {
			// Sent by the account, whose user is unknown here: Out says it.
			return nil
		}
	}
	return RenderPeerRef(peer, r.ents, r.self)
}

// reply splits a reply header into what the message replies to, its forum
// topic and its reply thread.
func (r *renderer) reply(h tg.MessageReplyHeaderClass) (reply *Reply, topicID, threadID int) {
	switch v := h.(type) {
	case *tg.MessageReplyStoryHeader:
		return &Reply{StoryID: v.StoryID, StoryChatID: PeerID(v.Peer)}, 0, 0
	case *tg.MessageReplyHeader:
		top := v.ReplyToTopID
		if v.ForumTopic {
			// In a forum, a message that is not a reply still "replies" to the
			// message that created its topic.
			topicID = top
			if topicID == 0 {
				topicID = v.ReplyToMsgID
			}
		} else {
			threadID = top
		}
		quote, _ := Truncate(FormatText(v.QuoteText, v.QuoteEntities), maxQuoteText)
		reply = &Reply{MessageID: v.ReplyToMsgID, ChatID: PeerID(v.ReplyToPeerID), Quote: quote}
		if v.ForumTopic && top == 0 {
			// Not a reply to a message, just a message in the topic.
			reply.MessageID = 0
		}
		if *reply == (Reply{}) {
			reply = nil
		}
		return reply, topicID, threadID
	}
	return nil, 0, 0
}

func (r *renderer) forward(h tg.MessageFwdHeader) *Forward {
	fwd := &Forward{
		From:      RenderPeerRef(h.FromID, r.ents, r.self),
		FromName:  h.FromName,
		Date:      FormatTime(h.Date),
		MessageID: h.ChannelPost,
		Signature: h.PostAuthor,
	}
	if *fwd == (Forward{}) {
		return nil
	}
	return fwd
}

func renderReactions(reactions tg.MessageReactions) []Reaction {
	if len(reactions.Results) == 0 {
		return nil
	}
	out := make([]Reaction, 0, len(reactions.Results))
	for _, res := range reactions.Results {
		_, chosen := res.GetChosenOrder()
		reaction := Reaction{Count: res.Count, Chosen: chosen || res.ChosenOrder != 0}
		switch v := res.Reaction.(type) {
		case *tg.ReactionEmoji:
			reaction.Emoji = v.Emoticon
		case *tg.ReactionCustomEmoji:
			reaction.Emoji = "custom:" + strconv.FormatInt(v.DocumentID, 10)
		case *tg.ReactionPaid:
			reaction.Emoji = "paid"
		default:
			continue
		}
		out = append(out, reaction)
	}
	return out
}

func renderButtons(markup tg.ReplyMarkupClass) []Button {
	var out []Button
	switch v := markup.(type) {
	case *tg.ReplyInlineMarkup:
		for row, buttons := range v.Rows {
			for _, b := range buttons.Buttons {
				button := Button{Index: len(out), Row: row, Text: b.Text}
				button.Kind, button.URL, button.Value = inlineButtonKind(b.Type)
				out = append(out, button)
			}
		}
	case *tg.ReplyKeyboardMarkup:
		for row, buttons := range v.Rows {
			for _, b := range buttons.Buttons {
				kind := "request"
				if _, plain := b.Type.(*tg.ButtonTypeDefault); plain || b.Type == nil {
					kind = "keyboard"
				}
				out = append(out, Button{Index: len(out), Row: row, Text: b.Text, Kind: kind})
			}
		}
	}
	return out
}

func inlineButtonKind(t tg.InlineButtonTypeClass) (kind, url, value string) {
	switch v := t.(type) {
	case *tg.InlineButtonTypeCallback:
		return "callback", "", ""
	case *tg.InlineButtonTypeURL:
		return "url", v.URL, ""
	case *tg.InlineButtonTypeURLAuth:
		return "login_url", v.URL, ""
	case *tg.InlineButtonTypeWebView:
		return "web_app", v.URL, ""
	case *tg.InlineButtonTypeSwitchInline:
		return "switch_inline", "", v.Query
	case *tg.InlineButtonTypeGame:
		return "game", "", ""
	case *tg.InlineButtonTypeBuy:
		return "buy", "", ""
	case *tg.InlineButtonTypeUserProfile:
		return "user_profile", "tg://user?id=" + strconv.FormatInt(v.UserID, 10), ""
	case *tg.InlineButtonTypeCopy:
		return "copy", "", v.CopyText
	}
	return "other", "", ""
}
