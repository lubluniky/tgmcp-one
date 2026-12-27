package writetools

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

func registerMessageTools(r *toolkit.Registry) {
	toolkit.Register(r, toolkit.Spec{
		Name:  "send_message",
		Title: "Send message",
		Description: "Send a text message to a chat from the Telegram account. Use it to write to a person, a group or a channel, " +
			"to reply to a message, to post in a forum topic, or to schedule a message for later. " +
			"The text is Markdown by default (**bold**, *italic*, `code`, ```code block```, [link](https://…), ~~strike~~, ||spoiler||, > quote); " +
			"lists and headings are not Telegram formatting and arrive as typed, with the indentation of nested list items kept; " +
			"a tab becomes four spaces in every format; pass format \"plain\" to send the text without formatting, with every other character as written. " +
			"Every call sends a new message: never repeat a call that succeeded. " +
			"Returns the sent message with its ID. To send a photo or a file use send_file, or send_album for 2 to 10 files together.",
		Class: core.ClassWrite,
	}, sendMessage)

	toolkit.Register(r, toolkit.Spec{
		Name:  "edit_message",
		Title: "Edit message",
		Description: "Replace the text (or the caption, for a media message) of a message sent by this account. " +
			"The whole text is replaced, so pass the complete new text. Other people see the message as edited. " +
			"Only own messages can be edited (in channels: posts the account may edit). Returns the edited message.",
		Class:      core.ClassWrite,
		Idempotent: true,
	}, editMessage)

	toolkit.Register(r, toolkit.Spec{
		Name:  "forward_messages",
		Title: "Forward messages",
		Description: "Forward one or several messages (up to 100) from one chat to another, keeping media. " +
			"By default the messages show \"Forwarded from\" with the original author; pass hide_author to send copies without it. " +
			"Every call forwards again: never repeat a call that succeeded. Returns the new messages in the target chat.",
		Class: core.ClassWrite,
	}, forwardMessages)

	toolkit.Register(r, toolkit.Spec{
		Name:  "mark_read",
		Title: "Mark chat as read",
		Description: "Mark the messages of a chat as read, like opening the chat in an app: the unread counter is cleared " +
			"and the other side sees the read receipt. Optionally also clears the unread mentions and the unread reactions of the chat. " +
			"Use it after reading a chat on behalf of the user, only if the user wants the chat to be marked as read.",
		Class:      core.ClassWrite,
		Idempotent: true,
	}, markRead)

	toolkit.Register(r, toolkit.Spec{
		Name:  "send_reaction",
		Title: "Set or remove reaction",
		Description: "React to a message with an emoji, or remove the reaction of this account. " +
			"The reaction replaces the previous reaction of the account on that message. " +
			"Not every emoji is allowed: chats restrict the set, and Telegram answers REACTION_INVALID for an emoji that is not a reaction.",
		Class:      core.ClassWrite,
		Idempotent: true,
	}, sendReaction)

	toolkit.Register(r, toolkit.Spec{
		Name:  "pin_message",
		Title: "Pin message",
		Description: "Pin a message in a chat. In groups and channels the account needs the right to pin messages. " +
			"By default nobody is notified; pass notify to send the \"pinned a message\" notification to the members.",
		Class:      core.ClassWrite,
		Idempotent: true,
	}, pinMessage)

	toolkit.Register(r, toolkit.Spec{
		Name:  "unpin_message",
		Title: "Unpin message",
		Description: "Unpin one pinned message of a chat, or all pinned messages at once (all=true). " +
			"The messages themselves are not deleted. Unpinning all of them cannot be undone, so all=true needs an access token " +
			"with full access and is refused with write access; one message can be unpinned with write access.",
		Class:      core.ClassWrite,
		Idempotent: true,
	}, unpinMessage)

	toolkit.Register(r, toolkit.Spec{
		Name:  "save_draft",
		Title: "Save draft",
		Description: "Save a draft in a chat without sending anything: the text appears in the input field of the chat in every app of the user, " +
			"ready to be reviewed and sent by a human. Use it when the user wants to approve a message before it is sent. " +
			"An empty text clears the draft. The draft replaces the previous draft of the chat.",
		Class:      core.ClassWrite,
		Idempotent: true,
	}, saveDraft)

	toolkit.Register(r, toolkit.Spec{
		Name:  "delete_messages",
		Title: "Delete messages",
		Description: "Delete messages of a chat by ID (up to 100 per call). IRREVERSIBLE: deleted messages cannot be restored. " +
			"for_everyone=true removes them for all participants; for_everyone=false removes them only from this account " +
			"(possible in private chats and basic groups only — in channels and supergroups a deletion is always for everyone). " +
			"Deleting messages of other people for everyone needs admin rights in groups. " +
			"Returns how many messages were deleted and the IDs that were not found in the chat.",
		Class: core.ClassDestructive,
	}, deleteMessages)

	toolkit.Register(r, toolkit.Spec{
		Name:  "delete_scheduled_messages",
		Title: "Delete scheduled messages",
		Description: "Cancel scheduled messages of a chat before they are sent, by their scheduled message IDs " +
			"(the IDs returned by send_message with schedule_at, or by list_scheduled_messages). " +
			"IRREVERSIBLE: the scheduled messages are removed and will not be sent.",
		Class:      core.ClassDestructive,
		Idempotent: true,
	}, deleteScheduledMessages)
}

type sendMessageIn struct {
	toolkit.AccountArg
	Chat          string `json:"chat" jsonschema:"Chat to send to: a chat ID from list_chats, an @username, a t.me link, a phone number of a contact, or \"me\" for Saved Messages."`
	Text          string `json:"text" jsonschema:"Text of the message, at most 4096 characters after formatting."`
	Format        string `json:"format,omitempty" jsonschema:"How to interpret the text: \"markdown\" (default; lists and headings stay as typed, indentation included), \"html\" (Telegram HTML: b, i, u, s, code, pre, a, blockquote, tg-spoiler), \"plain\" (no formatting) or \"rich\" (a rich message: GitHub-flavoured Markdown that Telegram itself lays out, with # headings, nested and task lists, pipe tables, fenced code with a language, $math$, > quotes, --- dividers and <details> blocks; for long structured answers, up to 32768 characters). A tab becomes four spaces in every format."`
	ReplyTo       int    `json:"reply_to,omitempty" jsonschema:"ID of a message of this chat to reply to."`
	TopicID       int    `json:"topic_id,omitempty" jsonschema:"ID of the forum topic (or of the comment thread) to post in. Omit for the general topic or for chats without topics."`
	Silent        bool   `json:"silent,omitempty" jsonschema:"Send without a notification sound for the recipients."`
	NoLinkPreview bool   `json:"no_link_preview,omitempty" jsonschema:"Do not attach a preview of the first link in the text."`
	ScheduleAt    string `json:"schedule_at,omitempty" jsonschema:"Send later, at this time in RFC 3339 format, e.g. 2030-01-31T18:00:00+03:00 (a time without a zone is UTC). At most 365 days ahead. Omit to send now."`
}

func sendMessage(ctx context.Context, c *toolkit.Call, in sendMessageIn) (messageResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return messageResult{}, err
	}
	var (
		text     string
		entities []tg.MessageEntityClass
		rich     tg.InputRichMessageClass
	)
	if strings.EqualFold(strings.TrimSpace(in.Format), formatRich) {
		rich, err = richMessage(in.Text)
	} else {
		text, entities, err = messageText(ctx, acc, in.Text, in.Format)
	}
	if err != nil {
		return messageResult{}, err
	}
	reply, err := replyTo(in.ReplyTo, in.TopicID)
	if err != nil {
		return messageResult{}, err
	}
	schedule, err := scheduleDate(in.ScheduleAt)
	if err != nil {
		return messageResult{}, err
	}
	id, err := randomID()
	if err != nil {
		return messageResult{}, err
	}
	req := &tg.MessagesSendMessageRequest{
		Peer:         peer.InputPeer(),
		Message:      text,
		Entities:     entities,
		RandomID:     id,
		ReplyTo:      reply,
		Silent:       in.Silent,
		NoWebpage:    in.NoLinkPreview,
		ScheduleDate: schedule,
	}
	if rich != nil {
		req.SetRichMessage(rich)
	}
	upd, err := acc.API().MessagesSendMessage(ctx, req)
	if rich != nil && tgerr.Is(err, "RICH_MESSAGE_UNSUPPORTED") {
		// Telegram answers this to an account that may not send rich
		// messages.
		return messageResult{}, toolkit.UserError("this account cannot send rich messages (Telegram allows them only for some accounts, such as Premium ones). Nothing was sent: send the text again with format \"markdown\", written without tables and # headings.")
	}
	if err != nil {
		return messageResult{}, unconfirmed(err)
	}
	return messageResult{Message: renderSent(ctx, acc, peer, upd, text, entities, in.ReplyTo), Scheduled: wasScheduled(schedule, upd)}, nil
}

type editMessageIn struct {
	toolkit.AccountArg
	Chat          string `json:"chat" jsonschema:"Chat of the message: a chat ID from list_chats, an @username, a t.me link, a phone number of a contact, or \"me\"."`
	MessageID     int    `json:"message_id" jsonschema:"ID of the message to edit."`
	Text          string `json:"text" jsonschema:"The complete new text (or caption), at most 4096 characters for a text message and 1024 for a caption (up to 4096 for Telegram Premium accounts)."`
	Format        string `json:"format,omitempty" jsonschema:"How to interpret the text, as in send_message: \"markdown\" (default; lists and headings stay as typed, indentation included), \"html\" or \"plain\" (no formatting). A tab becomes four spaces in every format."`
	NoLinkPreview bool   `json:"no_link_preview,omitempty" jsonschema:"Do not attach a preview of the first link in the text."`
}

func editMessage(ctx context.Context, c *toolkit.Call, in editMessageIn) (messageResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return messageResult{}, err
	}
	if err := validateMessageID("message_id", in.MessageID); err != nil {
		return messageResult{}, err
	}
	text, entities, err := messageText(ctx, acc, in.Text, in.Format)
	if err != nil {
		return messageResult{}, err
	}
	upd, err := acc.API().MessagesEditMessage(ctx, &tg.MessagesEditMessageRequest{
		Peer:      peer.InputPeer(),
		ID:        in.MessageID,
		Message:   text,
		Entities:  entities,
		NoWebpage: in.NoLinkPreview,
	})
	switch {
	case tgerr.Is(err, "MESSAGE_NOT_MODIFIED"):
		return messageResult{}, toolkit.UserError("message %d already has exactly this text: nothing to edit.", in.MessageID)
	case tgerr.Is(err, "MESSAGE_AUTHOR_REQUIRED", "MESSAGE_EDIT_TIME_EXPIRED"):
		return messageResult{}, toolkit.UserError("message %d cannot be edited: only own messages can be edited, "+
			"and in some chats only for a limited time after sending (Telegram: %s).", in.MessageID, tgerrType(err))
	case err != nil:
		return messageResult{}, err
	}
	return messageResult{Message: renderSent(ctx, acc, peer, upd, text, entities, 0)}, nil
}

// tgerrType returns the type of a Telegram RPC error, e.g. "CHAT_ADMIN_REQUIRED".
func tgerrType(err error) string {
	if rpc, ok := tgerr.As(err); ok {
		return rpc.Type
	}
	return "unknown error"
}

type forwardMessagesIn struct {
	toolkit.AccountArg
	FromChat     string `json:"from_chat" jsonschema:"Chat the messages are in: a chat ID, an @username, a t.me link, a phone number of a contact, or \"me\"."`
	ToChat       string `json:"to_chat" jsonschema:"Chat to forward to, in the same formats; \"me\" forwards to Saved Messages."`
	MessageIDs   []int  `json:"message_ids" jsonschema:"IDs of the messages of from_chat to forward, 1 to 100. They are forwarded in ascending order of ID."`
	HideAuthor   bool   `json:"hide_author,omitempty" jsonschema:"Send copies without the \"Forwarded from\" header, as if the account wrote them."`
	HideCaptions bool   `json:"hide_captions,omitempty" jsonschema:"Drop the captions of media messages. Only with hide_author."`
	TopicID      int    `json:"topic_id,omitempty" jsonschema:"ID of the forum topic of to_chat to forward into."`
	Silent       bool   `json:"silent,omitempty" jsonschema:"Forward without a notification sound for the recipients."`
	ScheduleAt   string `json:"schedule_at,omitempty" jsonschema:"Forward later, at this time in RFC 3339 format (a time without a zone is UTC). Omit to forward now."`
}

type messagesResult struct {
	// Messages are the new messages, in the order Telegram returned them.
	Messages []*toolkit.Message `json:"messages"`
	// Scheduled is true if the messages were scheduled instead of sent now.
	Scheduled bool `json:"scheduled,omitempty"`
}

func forwardMessages(ctx context.Context, c *toolkit.Call, in forwardMessagesIn) (messagesResult, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return messagesResult{}, err
	}
	if in.FromChat == "" {
		return messagesResult{}, toolkit.UserError("from_chat is required: the chat the messages are in.")
	}
	if in.ToChat == "" {
		return messagesResult{}, toolkit.UserError("to_chat is required: the chat to forward to.")
	}
	ids, err := validateMessageIDs(in.MessageIDs)
	if err != nil {
		return messagesResult{}, err
	}
	if in.HideCaptions && !in.HideAuthor {
		return messagesResult{}, toolkit.UserError("hide_captions works only together with hide_author.")
	}
	if in.TopicID < 0 {
		return messagesResult{}, toolkit.UserError("topic_id must be a positive ID of a forum topic.")
	}
	schedule, err := scheduleDate(in.ScheduleAt)
	if err != nil {
		return messagesResult{}, err
	}
	from, err := c.Peer(ctx, acc, in.FromChat)
	if err != nil {
		return messagesResult{}, err
	}
	// Resolved last: the target chat is what the audit log records.
	to, err := c.Peer(ctx, acc, in.ToChat)
	if err != nil {
		return messagesResult{}, err
	}
	randomIDs := make([]int64, len(ids))
	for i := range randomIDs {
		if randomIDs[i], err = randomID(); err != nil {
			return messagesResult{}, err
		}
	}
	upd, err := acc.API().MessagesForwardMessages(ctx, &tg.MessagesForwardMessagesRequest{
		FromPeer:          from.InputPeer(),
		ToPeer:            to.InputPeer(),
		ID:                ids,
		RandomID:          randomIDs,
		DropAuthor:        in.HideAuthor,
		DropMediaCaptions: in.HideCaptions,
		Silent:            in.Silent,
		TopMsgID:          threadID(in.TopicID),
		ScheduleDate:      schedule,
	})
	if err != nil {
		return messagesResult{}, unconfirmed(err)
	}
	msgs := toolkit.SentMessages(ctx, acc, upd)
	if msgs == nil {
		msgs = []*toolkit.Message{}
	}
	return messagesResult{Messages: msgs, Scheduled: wasScheduled(schedule, upd)}, nil
}

type markReadIn struct {
	toolkit.AccountArg
	Chat      string `json:"chat" jsonschema:"Chat to mark as read: a chat ID from list_chats, an @username, a t.me link, a phone number of a contact, or \"me\"."`
	MaxID     int    `json:"max_id,omitempty" jsonschema:"Mark as read only the messages up to and including this message ID. Omit to mark the whole chat as read."`
	Mentions  bool   `json:"mentions,omitempty" jsonschema:"Also mark all unread mentions of the account in this chat as read."`
	Reactions bool   `json:"reactions,omitempty" jsonschema:"Also mark all unread reactions to the messages of the account in this chat as read."`
}

func markRead(ctx context.Context, c *toolkit.Call, in markReadIn) (chatResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return chatResult{}, err
	}
	if in.MaxID < 0 {
		return chatResult{}, toolkit.UserError("max_id must be a positive message ID, or omitted to mark the whole chat as read.")
	}
	api := acc.API()
	if channel, ok := peer.(peers.Channel); ok {
		_, err = api.ChannelsReadHistory(ctx, &tg.ChannelsReadHistoryRequest{Channel: channel.InputChannel(), MaxID: in.MaxID})
	} else {
		_, err = api.MessagesReadHistory(ctx, &tg.MessagesReadHistoryRequest{Peer: peer.InputPeer(), MaxID: in.MaxID})
	}
	if err != nil {
		return chatResult{}, err
	}
	status := "messages marked as read"
	if in.Mentions {
		if err := readAll(ctx, func(ctx context.Context) (*tg.MessagesAffectedHistory, error) {
			return api.MessagesReadMentions(ctx, &tg.MessagesReadMentionsRequest{Peer: peer.InputPeer()})
		}); err != nil {
			return chatResult{}, fmt.Errorf("messages were marked as read, but marking mentions failed: %w", toolkit.TranslateError(err))
		}
		status += ", mentions cleared"
	}
	if in.Reactions {
		if err := readAll(ctx, func(ctx context.Context) (*tg.MessagesAffectedHistory, error) {
			return api.MessagesReadReactions(ctx, &tg.MessagesReadReactionsRequest{Peer: peer.InputPeer()})
		}); err != nil {
			return chatResult{}, fmt.Errorf("messages were marked as read, but marking reactions failed: %w", toolkit.TranslateError(err))
		}
		status += ", reactions cleared"
	}
	return chatResult{Chat: toolkit.RenderPeer(peer), Status: status}, nil
}

// readAll repeats a request that Telegram performs in batches until it
// reports that nothing is left (AffectedHistory.Offset is 0), at most
// maxHistoryRounds times. The requests are idempotent.
func readAll(ctx context.Context, do func(ctx context.Context) (*tg.MessagesAffectedHistory, error)) error {
	for range maxHistoryRounds {
		res, err := do(ctx)
		if err != nil {
			return err
		}
		if res.Offset <= 0 {
			return nil
		}
	}
	return toolkit.UserError("the operation is not finished after %d batches: call the tool again to continue.", maxHistoryRounds)
}

type sendReactionIn struct {
	toolkit.AccountArg
	Chat          string `json:"chat" jsonschema:"Chat of the message: a chat ID from list_chats, an @username, a t.me link, a phone number of a contact, or \"me\"."`
	MessageID     int    `json:"message_id" jsonschema:"ID of the message to react to."`
	Emoji         string `json:"emoji,omitempty" jsonschema:"The reaction: one emoji, e.g. 👍 or ❤. Pass exactly one of emoji, custom_emoji_id or remove."`
	CustomEmojiID string `json:"custom_emoji_id,omitempty" jsonschema:"ID of a custom emoji (decimal number as a string) to react with, where the chat allows it."`
	Remove        bool   `json:"remove,omitempty" jsonschema:"Remove the reaction of the account from the message instead of setting one."`
	Big           bool   `json:"big,omitempty" jsonschema:"Play the big reaction animation."`
}

func sendReaction(ctx context.Context, c *toolkit.Call, in sendReactionIn) (chatResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return chatResult{}, err
	}
	if err := validateMessageID("message_id", in.MessageID); err != nil {
		return chatResult{}, err
	}
	given := 0
	for _, set := range []bool{in.Emoji != "", in.CustomEmojiID != "", in.Remove} {
		if set {
			given++
		}
	}
	if given != 1 {
		return chatResult{}, toolkit.UserError("pass exactly one of emoji (to react), custom_emoji_id (to react with a custom emoji) or remove=true (to remove the reaction).")
	}
	req := &tg.MessagesSendReactionRequest{Peer: peer.InputPeer(), MsgID: in.MessageID, Big: in.Big}
	status := "reaction removed"
	switch {
	case in.Emoji != "":
		if textLength(in.Emoji) > 16 {
			return chatResult{}, toolkit.UserError("emoji must be a single emoji, e.g. 👍.")
		}
		req.Reaction = []tg.ReactionClass{&tg.ReactionEmoji{Emoticon: in.Emoji}}
		req.AddToRecent = true
		status = "reaction set"
	case in.CustomEmojiID != "":
		id, err := strconv.ParseInt(in.CustomEmojiID, 10, 64)
		if err != nil {
			return chatResult{}, toolkit.UserError("custom_emoji_id must be a decimal number, the document ID of a custom emoji.")
		}
		req.Reaction = []tg.ReactionClass{&tg.ReactionCustomEmoji{DocumentID: id}}
		req.AddToRecent = true
		status = "reaction set"
	}
	if _, err := acc.API().MessagesSendReaction(ctx, req); err != nil {
		if tgerr.Is(err, "REACTION_INVALID") {
			return chatResult{}, toolkit.UserError("this reaction is not allowed in the chat (REACTION_INVALID): use one of the standard reaction emoji, such as 👍 ❤ 🔥 🎉 😁 😢 👎.")
		}
		return chatResult{}, err
	}
	return chatResult{Chat: toolkit.RenderPeer(peer), Status: status}, nil
}

type pinMessageIn struct {
	toolkit.AccountArg
	Chat      string `json:"chat" jsonschema:"Chat of the message: a chat ID from list_chats, an @username, a t.me link, a phone number of a contact, or \"me\"."`
	MessageID int    `json:"message_id" jsonschema:"ID of the message to pin."`
	Notify    bool   `json:"notify,omitempty" jsonschema:"Notify the members of the chat about the pinned message. Off by default."`
	OnlyForMe bool   `json:"only_for_me,omitempty" jsonschema:"In a private chat: pin only on the side of this account, not for the other person."`
}

func pinMessage(ctx context.Context, c *toolkit.Call, in pinMessageIn) (chatResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return chatResult{}, err
	}
	if err := validateMessageID("message_id", in.MessageID); err != nil {
		return chatResult{}, err
	}
	if _, isUser := peer.(peers.User); in.OnlyForMe && !isUser {
		return chatResult{}, toolkit.UserError("only_for_me is possible in private chats only: this chat is a %s.", chatKind(peer))
	}
	if _, err := acc.API().MessagesUpdatePinnedMessage(ctx, &tg.MessagesUpdatePinnedMessageRequest{
		Peer:      peer.InputPeer(),
		ID:        in.MessageID,
		Silent:    !in.Notify,
		PmOneside: in.OnlyForMe,
	}); err != nil {
		return chatResult{}, err
	}
	return chatResult{Chat: toolkit.RenderPeer(peer), Status: fmt.Sprintf("message %d pinned", in.MessageID)}, nil
}

type unpinMessageIn struct {
	toolkit.AccountArg
	Chat      string `json:"chat" jsonschema:"Chat of the message: a chat ID from list_chats, an @username, a t.me link, a phone number of a contact, or \"me\"."`
	MessageID int    `json:"message_id,omitempty" jsonschema:"ID of the pinned message to unpin. Pass either message_id or all."`
	All       bool   `json:"all,omitempty" jsonschema:"Unpin every pinned message of the chat. This cannot be undone and needs full access: with write access the call is refused."`
}

func unpinMessage(ctx context.Context, c *toolkit.Call, in unpinMessageIn) (chatResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return chatResult{}, err
	}
	if in.All == (in.MessageID != 0) {
		return chatResult{}, toolkit.UserError("pass either message_id (to unpin one message) or all=true (to unpin every pinned message), not both.")
	}
	if in.All {
		// One unpinned message can be pinned again; which messages were pinned
		// is lost once all of them are unpinned.
		if !hasFullAccess(c) {
			return chatResult{}, toolkit.UserError("unpin_message with all=true needs full access, because unpinning every message at once cannot be undone; "+
				"this access token has %s access. Nothing was unpinned. Tell the user: they can unpin all messages in a Telegram app, "+
				"or give this client an access token with full access. One message can still be unpinned with message_id.", c.Principal.Access)
		}
		if err := readAll(ctx, func(ctx context.Context) (*tg.MessagesAffectedHistory, error) {
			return acc.API().MessagesUnpinAllMessages(ctx, &tg.MessagesUnpinAllMessagesRequest{Peer: peer.InputPeer()})
		}); err != nil {
			return chatResult{}, err
		}
		return chatResult{Chat: toolkit.RenderPeer(peer), Status: "all messages unpinned"}, nil
	}
	if err := validateMessageID("message_id", in.MessageID); err != nil {
		return chatResult{}, err
	}
	if _, err := acc.API().MessagesUpdatePinnedMessage(ctx, &tg.MessagesUpdatePinnedMessageRequest{
		Peer:  peer.InputPeer(),
		ID:    in.MessageID,
		Unpin: true,
	}); err != nil {
		return chatResult{}, err
	}
	return chatResult{Chat: toolkit.RenderPeer(peer), Status: fmt.Sprintf("message %d unpinned", in.MessageID)}, nil
}

type saveDraftIn struct {
	toolkit.AccountArg
	Chat          string `json:"chat" jsonschema:"Chat to put the draft in: a chat ID from list_chats, an @username, a t.me link, a phone number of a contact, or \"me\"."`
	Text          string `json:"text" jsonschema:"Text of the draft, at most 4096 characters after formatting. An empty string clears the draft."`
	Format        string `json:"format,omitempty" jsonschema:"How to interpret the text, as in send_message: \"markdown\" (default; lists and headings stay as typed, indentation included), \"html\" or \"plain\" (no formatting). A tab becomes four spaces in every format."`
	ReplyTo       int    `json:"reply_to,omitempty" jsonschema:"ID of a message of this chat the draft replies to."`
	NoLinkPreview bool   `json:"no_link_preview,omitempty" jsonschema:"Do not attach a preview of the first link in the text."`
}

func saveDraft(ctx context.Context, c *toolkit.Call, in saveDraftIn) (chatResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return chatResult{}, err
	}
	text, entities, err := optionalText(ctx, acc, "text", in.Text, in.Format, maxTextLength)
	if err != nil {
		return chatResult{}, err
	}
	reply, err := replyTo(in.ReplyTo, 0)
	if err != nil {
		return chatResult{}, err
	}
	req := &tg.MessagesSaveDraftRequest{
		Peer:      peer.InputPeer(),
		Message:   text,
		Entities:  entities,
		NoWebpage: in.NoLinkPreview,
	}
	status := "draft cleared"
	if text != "" {
		req.ReplyTo = reply
		status = "draft saved, nothing was sent"
	}
	if _, err := acc.API().MessagesSaveDraft(ctx, req); err != nil {
		return chatResult{}, err
	}
	return chatResult{Chat: toolkit.RenderPeer(peer), Status: status}, nil
}

type deleteMessagesIn struct {
	toolkit.AccountArg
	Chat        string `json:"chat" jsonschema:"Chat of the messages: a chat ID from list_chats, an @username, a t.me link, a phone number of a contact, or \"me\"."`
	MessageIDs  []int  `json:"message_ids" jsonschema:"IDs of the messages to delete, 1 to 100."`
	ForEveryone bool   `json:"for_everyone" jsonschema:"true: delete for all participants of the chat. false: delete only for this account (private chats and basic groups only)."`
}

type deleteMessagesResult struct {
	// Chat is the chat the messages were deleted from.
	Chat *toolkit.Chat `json:"chat"`
	// Deleted is the number of messages Telegram deleted.
	Deleted int `json:"deleted"`
	// NotFound lists the requested IDs that are not messages of this chat
	// (already deleted, or IDs of another chat); nothing was done for them.
	NotFound []int `json:"not_found,omitempty"`
}

func deleteMessages(ctx context.Context, c *toolkit.Call, in deleteMessagesIn) (deleteMessagesResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return deleteMessagesResult{}, err
	}
	ids, err := validateMessageIDs(in.MessageIDs)
	if err != nil {
		return deleteMessagesResult{}, err
	}
	out := deleteMessagesResult{Chat: toolkit.RenderPeer(peer)}
	if channel, ok := peer.(peers.Channel); ok {
		if !in.ForEveryone {
			return deleteMessagesResult{}, toolkit.UserError("in a %s messages can only be deleted for everyone: "+
				"pass for_everyone=true if that is intended.", chatKind(peer))
		}
		res, err := acc.API().ChannelsDeleteMessages(ctx, &tg.ChannelsDeleteMessagesRequest{Channel: channel.InputChannel(), ID: ids})
		if err != nil {
			return deleteMessagesResult{}, err
		}
		out.Deleted = res.PtsCount
		return out, nil
	}

	// messages.deleteMessages has no chat argument: message IDs of private
	// chats and basic groups are global to the account, so a wrong ID would
	// silently delete a message of another chat. Delete only what is in
	// this chat.
	found, err := fetchMessages(ctx, acc, peer, ids)
	if err != nil {
		return deleteMessagesResult{}, err
	}
	var present []int
	for _, id := range ids {
		if _, ok := found[id]; ok {
			present = append(present, id)
		} else {
			out.NotFound = append(out.NotFound, id)
		}
	}
	if len(present) == 0 {
		return deleteMessagesResult{}, toolkit.UserError("none of the message IDs is a message of this chat: nothing was deleted. " +
			"Read the chat again to get current message IDs.")
	}
	res, err := acc.API().MessagesDeleteMessages(ctx, &tg.MessagesDeleteMessagesRequest{ID: present, Revoke: in.ForEveryone})
	if err != nil {
		return deleteMessagesResult{}, err
	}
	out.Deleted = res.PtsCount
	return out, nil
}

// fetchMessages loads messages of a chat by ID and returns those that exist
// and belong to that chat, by ID: regular messages (*tg.Message) and service
// messages (*tg.MessageService).
func fetchMessages(ctx context.Context, acc core.Account, peer peers.Peer, ids []int) (map[int]tg.NotEmptyMessage, error) {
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
		return nil, err
	}
	modified, ok := res.AsModified()
	if !ok {
		return nil, fmt.Errorf("unexpected response %T to a request for messages", res)
	}
	want := toolkit.PeerID(peerOf(peer))
	out := make(map[int]tg.NotEmptyMessage, len(ids))
	for _, m := range modified.GetMessages() {
		msg, ok := m.AsNotEmpty()
		if !ok || toolkit.PeerID(msg.GetPeerID()) != want {
			continue
		}
		out[msg.GetID()] = msg
	}
	return out, nil
}

// fetchMessage loads one regular message of a chat, or explains that it does
// not exist there.
func fetchMessage(ctx context.Context, acc core.Account, peer peers.Peer, id int) (*tg.Message, error) {
	found, err := fetchMessages(ctx, acc, peer, []int{id})
	if err != nil {
		return nil, err
	}
	switch msg := found[id].(type) {
	case *tg.Message:
		return msg, nil
	case nil:
		return nil, toolkit.UserError("message %d was not found in this chat: read the chat again to get current message IDs.", id)
	}
	return nil, toolkit.UserError("message %d is a service message (a notice like \"joined the group\"): it has no buttons and no poll.", id)
}

type deleteScheduledMessagesIn struct {
	toolkit.AccountArg
	Chat       string `json:"chat" jsonschema:"Chat the messages are scheduled in: a chat ID from list_chats, an @username, a t.me link, a phone number of a contact, or \"me\"."`
	MessageIDs []int  `json:"message_ids" jsonschema:"Scheduled message IDs to cancel, 1 to 100. These are IDs of the scheduled list, not of the chat history."`
}

func deleteScheduledMessages(ctx context.Context, c *toolkit.Call, in deleteScheduledMessagesIn) (chatResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return chatResult{}, err
	}
	ids, err := validateMessageIDs(in.MessageIDs)
	if err != nil {
		return chatResult{}, err
	}
	if _, err := acc.API().MessagesDeleteScheduledMessages(ctx, &tg.MessagesDeleteScheduledMessagesRequest{Peer: peer.InputPeer(), ID: ids}); err != nil {
		return chatResult{}, err
	}
	return chatResult{Chat: toolkit.RenderPeer(peer), Status: fmt.Sprintf("%d scheduled message(s) canceled", len(ids))}, nil
}
