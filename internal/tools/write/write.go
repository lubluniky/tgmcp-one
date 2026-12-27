// Package writetools contains the MCP tools that change something in
// Telegram: sending, editing, deleting, forwarding, reactions, media, chat
// management.
//
// Conventions shared by every tool of the package:
//
//   - The conventions of the toolkit package apply: the optional "account"
//     argument (toolkit.AccountArg), chats referenced by a "chat" string, times
//     parsed with toolkit.ParseTime.
//   - Arguments are validated before anything is sent to Telegram; a mistake
//     in them is reported with toolkit.UserError, phrased for the model.
//   - No request with a side effect is ever sent twice: one call is at most
//     one send, one forward, one press of a button, and a failed request is
//     reported, not retried. A tool that needs several different requests
//     (create a channel, then add members) reports a failure of a later step in
//     its result instead of failing, so that the model does not repeat the
//     whole call. Requests that Telegram itself asks to repeat until done
//     (deleting a long history) are idempotent and bounded.
//   - Tools talk to the raw API (core.Account.API), so the exact request is
//     under the control of the tool and of its tests.
package writetools

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// Limits enforced before a request is sent.
const (
	// maxTextLength, maxCaptionLength and maxPremiumCaptionLength are the
	// Telegram limits of a message text and of a media caption, in UTF-16 code
	// units after formatting.
	maxTextLength           = 4096
	maxCaptionLength        = 1024
	maxPremiumCaptionLength = 4096
	// maxMessageIDs caps the message IDs of one call (the Telegram limit of
	// forwardMessages and deleteMessages).
	maxMessageIDs = 100
	// maxUsers caps the users of one call (create_group, add_chat_members).
	maxUsers = 50
	// maxScheduleAhead is how far in the future Telegram accepts a scheduled
	// message.
	maxScheduleAhead = 365 * 24 * time.Hour
	// maxHistoryRounds bounds the requests of an operation that Telegram
	// performs in batches (deleting a history, unpinning everything).
	maxHistoryRounds = 50
)

// Register adds the write and destructive tools to the registry.
//
// FROZEN SIGNATURE: called by internal/mcpserver.
func Register(r *toolkit.Registry) {
	registerMessageTools(r)
	registerFileTools(r)
	registerButtonTools(r)
	registerPollTools(r)
	registerChatTools(r)
	registerMemberTools(r)
	registerPeopleTools(r)
}

// now is the clock of the package, replaced in tests.
var now = time.Now

// chatResult is the result of a tool that changes a chat and has nothing more
// to report than the chat it acted on.
type chatResult struct {
	// Chat is the chat the tool acted on.
	Chat *toolkit.Chat `json:"chat,omitempty"`
	// Status says what happened, in a few words.
	Status string `json:"status"`
}

// messageResult is the result of a tool that produces one message.
type messageResult struct {
	// Message is the sent or edited message.
	Message *toolkit.Message `json:"message,omitempty"`
	// Scheduled is true if the message was put into the schedule queue of the
	// chat instead of sent now (schedule_at, or a video that Telegram still
	// processes); its ID is then an ID in the list of scheduled messages of
	// the chat, not a message ID of the chat.
	Scheduled bool `json:"scheduled,omitempty"`
}

// open resolves the account and the chat of a call. It is the first thing
// every chat tool does: toolkit.Call.Account enforces the access rules.
func open(ctx context.Context, c *toolkit.Call, account, chat string) (core.Account, peers.Peer, error) {
	acc, err := c.Account(account)
	if err != nil {
		return nil, nil, err
	}
	peer, err := c.Peer(ctx, acc, chat)
	if err != nil {
		return nil, nil, err
	}
	return acc, peer, nil
}

// captionLimit returns the media caption length limit for acc, in UTF-16 code
// units after formatting: 1024 for a standard account and up to 4096 for a
// Telegram Premium account.
func captionLimit(acc core.Account) int {
	if acc.Info().Premium {
		return maxPremiumCaptionLength
	}
	return maxCaptionLength
}

// hasFullAccess reports whether the caller has the access level of the
// destructive tools. A few options of write tools need it although the tool
// itself does not: the write level stands for additive changes, and these
// options cannot be undone or give away private data of the owner. The tool
// is then visible to a caller with write access, so the handler has to
// refuse the option itself.
func hasFullAccess(c *toolkit.Call) bool {
	return c.Principal.Access.Allows(core.ClassDestructive)
}

// randomID returns a random ID for a request that sends a message. Telegram
// uses it to drop duplicates of the same request.
func randomID() (int64, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, fmt.Errorf("generate random id: %w", err)
	}
	return int64(binary.LittleEndian.Uint64(b[:])), nil
}

// peerOf returns the peer of a resolved chat as it appears in messages.
func peerOf(p peers.Peer) tg.PeerClass {
	switch p.(type) {
	case peers.Chat:
		return &tg.PeerChat{ChatID: p.ID()}
	case peers.Channel:
		return &tg.PeerChannel{ChannelID: p.ID()}
	default:
		return &tg.PeerUser{UserID: p.ID()}
	}
}

// chatKind names the kind of a chat in error messages.
func chatKind(p peers.Peer) string {
	switch v := p.(type) {
	case peers.Chat:
		return "basic group"
	case peers.Channel:
		if v.IsBroadcast() {
			return "channel"
		}
		return "supergroup"
	default:
		return "private chat"
	}
}

// validateMessageID checks a single message ID argument.
func validateMessageID(name string, id int) error {
	if id <= 0 {
		return toolkit.UserError("%s must be a positive message ID, as returned by the tools that read or send messages.", name)
	}
	return nil
}

// validateMessageIDs checks a list of message IDs and returns it sorted and
// without duplicates.
func validateMessageIDs(ids []int) ([]int, error) {
	if len(ids) == 0 {
		return nil, toolkit.UserError("message_ids is required: pass at least one message ID.")
	}
	if len(ids) > maxMessageIDs {
		return nil, toolkit.UserError("message_ids has %d IDs, at most %d are allowed per call: split the call.", len(ids), maxMessageIDs)
	}
	out := slices.Clone(ids)
	slices.Sort(out)
	out = slices.Compact(out)
	if out[0] <= 0 {
		return nil, toolkit.UserError("message_ids must contain positive message IDs only.")
	}
	return out, nil
}

// scheduleDate converts the schedule_at argument to the Unix time of the
// request; it returns 0 for an empty argument (send now).
func scheduleDate(value string) (int, error) {
	if value == "" {
		return 0, nil
	}
	t, err := toolkit.ParseTime("schedule_at", value)
	if err != nil {
		return 0, err
	}
	current := now()
	if !t.After(current.Add(10 * time.Second)) {
		return 0, toolkit.UserError("schedule_at is in the past or less than 10 seconds away (now is %s): "+
			"pass a later time, or omit schedule_at to send immediately.", current.UTC().Format(time.RFC3339))
	}
	if t.After(current.Add(maxScheduleAhead)) {
		return 0, toolkit.UserError("schedule_at is more than a year away: Telegram schedules messages at most 365 days ahead.")
	}
	return int(t.Unix()), nil
}

// generalTopicID is the ID of the "General" topic of every forum. It is not a
// message thread: a message gets there by being sent to the chat as usual,
// without a topic.
const generalTopicID = 1

// threadID returns the ID to send for a topic_id argument: 0 (no thread) for
// the General topic.
func threadID(topicID int) int {
	if topicID == generalTopicID {
		return 0
	}
	return topicID
}

// replyTo builds the reply header of a new message. topicID is the ID of a
// forum topic (the ID of the message that created it) or of a comment thread.
func replyTo(replyToID, topicID int) (tg.InputReplyToClass, error) {
	if replyToID < 0 {
		return nil, toolkit.UserError("reply_to must be a positive message ID.")
	}
	if topicID < 0 {
		return nil, toolkit.UserError("topic_id must be a positive ID of a forum topic.")
	}
	topicID = threadID(topicID)
	switch {
	case replyToID == 0 && topicID == 0:
		return nil, nil
	case replyToID == 0:
		// A message in a topic is a reply to the message that created it.
		return &tg.InputReplyToMessage{ReplyToMsgID: topicID}, nil
	default:
		return &tg.InputReplyToMessage{ReplyToMsgID: replyToID, TopMsgID: topicID}, nil
	}
}

// renderSent describes the message produced by a request that sends one
// message. Telegram answers a plain text message to a private chat with a
// short update that has no message in it: the message is then rebuilt from
// what was sent; replyToID is the message it was sent as a reply to, 0 for
// none.
func renderSent(ctx context.Context, acc core.Account, peer peers.Peer, upd tg.UpdatesClass, text string, entities []tg.MessageEntityClass, replyToID int) *toolkit.Message {
	if short, ok := upd.(*tg.UpdateShortSentMessage); ok {
		msg := &tg.Message{
			Out:      true,
			ID:       short.ID,
			PeerID:   peerOf(peer),
			Date:     short.Date,
			Message:  text,
			Media:    short.Media,
			Entities: entities,
		}
		if replyToID > 0 {
			// The short update does not say what the message replies to
			// either (seen on the real server: a reply in a private chat
			// came back without "reply_to").
			reply := &tg.MessageReplyHeader{}
			reply.SetReplyToMsgID(replyToID)
			msg.ReplyTo = reply
		}
		return toolkit.RenderMessage(ctx, acc, msg, tg.Entities{})
	}
	if msgs := toolkit.SentMessages(ctx, acc, upd); len(msgs) > 0 {
		return msgs[0]
	}
	return nil
}

// unconfirmed is the error of a request that is not safe to repeat and got no
// answer before the call was aborted: Telegram may have carried it out. The
// toolkit would tell the model to try a timed-out call again, which for such
// a request means a second message, forward, press or chat.
func unconfirmed(err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return toolkit.UserError("Telegram did not answer in time, so it is not known whether the request was carried out. " +
			"Do NOT repeat the call blindly: read the chat first to see whether it took effect, and repeat it only if it did not.")
	}
	return err
}

// wasScheduled reports whether a request that sends messages put them into
// the schedule queue of the chat, so that their IDs are IDs of that queue and
// not of the chat history. The answer of Telegram decides, not the request:
//
//   - a message scheduled less than 10 seconds ahead — by the clock of
//     Telegram, not of this host — is sent immediately and comes back as an
//     ordinary new message;
//   - a video sent to a large channel without any schedule date is queued
//     until Telegram has processed it, and comes back as a scheduled message.
//
// schedule, the date of the request, decides only when the answer has neither.
func wasScheduled(schedule int, upd tg.UpdatesClass) bool {
	var updates []tg.UpdateClass
	switch u := upd.(type) {
	case *tg.UpdateShortSentMessage, *tg.UpdateShortMessage, *tg.UpdateShortChatMessage:
		return false
	case *tg.Updates:
		updates = u.Updates
	case *tg.UpdatesCombined:
		updates = u.Updates
	}
	for _, update := range updates {
		switch update.(type) {
		case *tg.UpdateNewScheduledMessage:
			return true
		case *tg.UpdateNewMessage, *tg.UpdateNewChannelMessage:
			return false
		}
	}
	return schedule != 0
}

// chatsOf returns the chats that came with the response of a request.
func chatsOf(upd tg.UpdatesClass) []tg.ChatClass {
	switch u := upd.(type) {
	case *tg.Updates:
		return u.Chats
	case *tg.UpdatesCombined:
		return u.Chats
	}
	return nil
}

// renderCreatedChat describes the first group or channel found in the
// response of a request that creates or joins a chat. It returns nil if the
// response has none.
func renderCreatedChat(acc core.Account, upd tg.UpdatesClass) (*toolkit.Chat, peers.Peer) {
	for _, chat := range chatsOf(upd) {
		switch v := chat.(type) {
		case *tg.Chat:
			p := acc.Peers().Chat(v)
			return toolkit.RenderPeer(p), p
		case *tg.Channel:
			p := acc.Peers().Channel(v)
			return toolkit.RenderPeer(p), p
		}
	}
	return nil, nil
}

// resolveUsers resolves user references given in a list argument.
func resolveUsers(ctx context.Context, acc core.Account, name string, refs []string) ([]peers.User, error) {
	if len(refs) > maxUsers {
		return nil, toolkit.UserError("%s has %d entries, at most %d are allowed per call.", name, len(refs), maxUsers)
	}
	users := make([]peers.User, 0, len(refs))
	seen := make(map[int64]bool, len(refs))
	for _, ref := range refs {
		user, err := resolveUser(ctx, acc, name, ref)
		if err != nil {
			return nil, err
		}
		if seen[user.ID()] {
			continue
		}
		seen[user.ID()] = true
		users = append(users, user)
	}
	return users, nil
}

// resolveUser resolves a reference that must be a user. It does not touch the
// audit target of the call.
func resolveUser(ctx context.Context, acc core.Account, name, ref string) (peers.User, error) {
	if ref == "" {
		return peers.User{}, toolkit.UserError("%s must not be empty: pass a user ID, an @username or a phone number of a contact.", name)
	}
	p, err := acc.ResolvePeer(ctx, ref)
	if err != nil {
		return peers.User{}, err
	}
	return asUser(p, name, ref)
}

// asUser checks that a resolved reference is a user.
func asUser(p peers.Peer, name, ref string) (peers.User, error) {
	user, ok := p.(peers.User)
	if !ok {
		return peers.User{}, toolkit.UserError("%q in %s is a %s, not a user.", ref, name, chatKind(p))
	}
	return user, nil
}

// openUser resolves the account of a call and a user the call acts on,
// recording the user as the audit target.
func openUser(ctx context.Context, c *toolkit.Call, account, ref string) (core.Account, peers.User, error) {
	acc, err := c.Account(account)
	if err != nil {
		return nil, peers.User{}, err
	}
	if ref == "" {
		return nil, peers.User{}, toolkit.UserError("user is required: pass a user ID, an @username or a phone number of a contact.")
	}
	p, err := c.Peer(ctx, acc, ref)
	if err != nil {
		return nil, peers.User{}, err
	}
	user, err := asUser(p, "user", ref)
	if err != nil {
		return nil, peers.User{}, err
	}
	return acc, user, nil
}
