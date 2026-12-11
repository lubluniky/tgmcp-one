package toolkit

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tgerr"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

// UserError returns an error caused by the tool arguments, phrased for the
// model: what is wrong and how to fix it.
func UserError(format string, args ...any) error {
	return &userError{msg: fmt.Sprintf(format, args...)}
}

type userError struct{ msg string }

func (e *userError) Error() string { return e.msg }

// IsUserError reports whether err was created by UserError.
func IsUserError(err error) bool {
	var u *userError
	return errors.As(err, &u)
}

// TranslateError turns an error of a tool into one that is useful to the
// model: one sentence that says what happened and what to do next, followed
// by the machine-readable error type in parentheses.
//
// Telegram RPC errors (FLOOD_WAIT, PEER_ID_INVALID, CHAT_WRITE_FORBIDDEN, …)
// are explained from a catalog; RPC errors that are not in it keep their type
// and code. The core sentinel errors, timeouts and cancellations are
// explained too. A UserError and any other error is returned as it is.
func TranslateError(err error) error {
	if err == nil {
		return nil
	}
	if IsUserError(err) {
		return err
	}
	if msg, ok := translate(err); ok {
		return &translatedError{msg: msg, cause: err}
	}
	return err
}

// translatedError is the result of TranslateError: a message for the model
// that still unwraps to the original error.
type translatedError struct {
	msg   string
	cause error
}

func (e *translatedError) Error() string { return e.msg }
func (e *translatedError) Unwrap() error { return e.cause }

func translate(err error) (string, bool) {
	var translated *translatedError
	if errors.As(err, &translated) {
		return translated.msg, true
	}
	if rpc, ok := tgerr.As(err); ok {
		return translateRPC(rpc), true
	}
	var notFound *peers.PeerNotFoundError
	switch {
	case errors.As(err, &notFound):
		return "This chat or user is not known to the account, so Telegram cannot address it. " +
			"Find it first with search_chats or list_chats, or refer to it by @username (PEER_NOT_FOUND).", true
	case errors.Is(err, core.ErrNoAccounts):
		return "No Telegram account is connected to tgmcp. Ask the user to open the tgmcp settings page " +
			"(run \"tgmcp open\") and sign in; nothing can be done until then (NO_ACCOUNTS).", true
	case errors.Is(err, core.ErrAccountNotFound):
		return detail(err, core.ErrAccountNotFound, "No account matches the \"account\" argument") +
			". Call list_accounts to see the available accounts, or omit the argument to use the default one (ACCOUNT_NOT_FOUND).", true
	case errors.Is(err, core.ErrAmbiguousAccount):
		return detail(err, core.ErrAmbiguousAccount, "The \"account\" argument matches several accounts") +
			". Call list_accounts and pass the account ID instead (ACCOUNT_AMBIGUOUS).", true
	case errors.Is(err, core.ErrNoCredentials):
		return "The Telegram API credentials (api_id and api_hash) are not configured, so no account can connect. " +
			"Ask the user to set them on the tgmcp settings page (NO_CREDENTIALS).", true
	case errors.Is(err, core.ErrNotReady):
		return detail(err, core.ErrNotReady, "The account is not signed in or not connected") +
			". Ask the user to open the tgmcp settings page and sign in again; " +
			"call list_accounts to see which accounts are ready (ACCOUNT_NOT_READY).", true
	case errors.Is(err, core.ErrAccountLimit):
		return fmt.Sprintf("The limit of %d Telegram accounts is reached. An account has to be removed "+
			"on the tgmcp settings page before another one can be added (ACCOUNT_LIMIT).", core.MaxAccounts), true
	case errors.Is(err, core.ErrAccountExists):
		return "This Telegram account is already connected to tgmcp (ACCOUNT_EXISTS).", true
	case errors.Is(err, core.ErrNoLogin), errors.Is(err, core.ErrLoginState):
		return "The sign-in flow is not at this step. Signing in is done by the user on the tgmcp " +
			"settings page, not through tools (LOGIN_STATE).", true
	case errors.Is(err, context.DeadlineExceeded):
		return "The call did not finish in time and was aborted. Telegram may be slow or the account " +
			"is reconnecting; try again once, with a smaller limit if the call fetched a list (TIMEOUT).", true
	case errors.Is(err, context.Canceled):
		return "The call was canceled before it finished (CANCELED).", true
	}
	return "", false
}

// uncertainOutcome rewords the errors after which nobody knows whether a
// request reached Telegram — a timeout, a cancellation, an internal error of
// Telegram — for tools that change something and are not safe to repeat. The
// usual advice, to try again, would send a message twice.
func uncertainOutcome(err error) error {
	const advice = "so it is unknown whether the action took effect. Do not simply repeat the call: " +
		"first check the result (for example read the chat with get_messages), and repeat it only if nothing changed"
	var msg string
	rpc, isRPC := tgerr.As(err)
	switch {
	case isRPC && (rpc.Code == 500 || rpc.Code < 0):
		name := rpc.Message
		if name == "" {
			name = rpc.Type
		}
		msg = fmt.Sprintf("Telegram had an internal problem with this request, %s (%s, code %d).", advice, name, rpc.Code)
	case isRPC:
		return err
	case errors.Is(err, context.DeadlineExceeded):
		msg = "The call did not finish in time and was aborted, " + advice + " (TIMEOUT)."
	case errors.Is(err, context.Canceled):
		msg = "The call was canceled before it finished, " + advice + " (CANCELED)."
	default:
		return err
	}
	return &translatedError{msg: msg, cause: err}
}

// detail returns the text of err when it says more than the sentinel it
// wraps (e.g. the account name and state), otherwise fallback.
func detail(err, sentinel error, fallback string) string {
	text := strings.TrimRight(err.Error(), ". ")
	if text == "" || text == sentinel.Error() {
		return fallback
	}
	return strings.ToUpper(text[:1]) + text[1:]
}

// rpcCatalog explains Telegram RPC errors by type: what happened and what the
// model should do next. The error type is appended by translateRPC.
var rpcCatalog = map[string]string{
	// Peers.
	"PEER_ID_INVALID":          "Telegram does not accept this chat reference: the account has never seen this chat or user. Find it with search_chats or list_chats, or use its @username",
	"CHANNEL_INVALID":          "This channel or supergroup reference is invalid or outdated. Find the chat again with search_chats or list_chats and use the chat ID from there",
	"CHANNEL_PRIVATE":          "The account has no access to this channel or supergroup: it is private and the account is not a member, or it was banned from it. Do not retry; the account has to be invited or join by an invite link",
	"CHAT_ID_INVALID":          "This group reference is invalid. Find the chat again with list_chats and use the chat ID from there",
	"CHAT_INVALID":             "This chat cannot be used for this operation. Check the chat type with get_chat",
	"USER_ID_INVALID":          "This user reference is invalid: the account has never seen this user. Find the user with search_chats, or use their @username",
	"USERNAME_NOT_OCCUPIED":    "Nobody uses this @username. Check the spelling, or look for the chat by name with search_chats",
	"USERNAME_INVALID":         "This is not a valid @username (5-32 characters: letters, digits and underscores). Check the spelling, or look for the chat by name with search_chats",
	"USERNAME_OCCUPIED":        "This @username is already taken. Choose another one",
	"INPUT_USER_DEACTIVATED":   "This user account was deleted, so nothing can be done with it",
	"USER_NOT_PARTICIPANT":     "The user is not a member of this chat",
	"USER_ALREADY_PARTICIPANT": "The user is already a member of this chat; nothing to do",
	"USER_NOT_MUTUAL_CONTACT":  "This user can only be added by a mutual contact. Send them an invite link instead",
	"USER_PRIVACY_RESTRICTED":  "The privacy settings of this user forbid this action. Do not retry; tell the user of tgmcp",
	"USER_IS_BLOCKED":          "This user has blocked the account, so the action is not possible. Do not retry",
	"YOU_BLOCKED_USER":         "The account has blocked this user. Unblock the user first if the action is really wanted",
	"USER_BOT":                 "Bots cannot be used for this operation",
	"USER_BOT_INVALID":         "This operation needs a bot, and this user is not one",
	"BOT_METHOD_INVALID":       "This method is not available for this kind of account",
	"USER_CHANNELS_TOO_MUCH":   "This user is in too many chats and cannot be added to another one",
	"CHANNELS_TOO_MUCH":        "The account is in too many channels and supergroups. It has to leave some before joining another one",
	"USERS_TOO_MUCH":           "The chat has reached its member limit",
	"INVITE_HASH_EXPIRED":      "This invite link has expired or was revoked. Ask for a new one",
	"INVITE_HASH_INVALID":      "This invite link is not valid. Check that it was copied completely",
	"INVITE_REQUEST_SENT":      "A join request was sent and now waits for approval by the chat administrators. Do not retry",
	"CHANNEL_PUBLIC_GROUP_NA":  "This public group is not available",
	"CHAT_NOT_MODIFIED":        "The chat already has this value; nothing was changed",

	// Rights.
	"CHAT_WRITE_FORBIDDEN":       "The account may not send messages to this chat (for example a channel where it is not an administrator, or a group that restricts posting). Check \"can_send\" with get_chat; do not retry",
	"CHAT_ADMIN_REQUIRED":        "This action needs administrator rights in the chat, which the account does not have. Check \"admin_rights\" with get_chat; do not retry",
	"CHAT_ADMIN_INVITE_REQUIRED": "Only administrators may invite members to this chat",
	"RIGHT_FORBIDDEN":            "The administrator rights of the account do not allow this action",
	"USER_BANNED_IN_CHANNEL":     "The account is restricted from posting in supergroups and channels, or is banned in this chat. Do not retry; tell the user of tgmcp",
	"CHAT_RESTRICTED":            "The account is restricted in this chat and cannot do this. Do not retry",
	"CHAT_SEND_MEDIA_FORBIDDEN":  "This chat does not allow the account to send media. Send text instead, or check \"permissions\" with get_chat",
	"CHAT_SEND_PLAIN_FORBIDDEN":  "This chat does not allow the account to send plain text messages. Check \"permissions\" with get_chat",
	"CHAT_FORWARDS_RESTRICTED":   "This chat protects its content: messages cannot be forwarded or saved from it",
	"CHAT_GUEST_SEND_FORBIDDEN":  "The account must join this group before it can post in it",
	"CHAT_ABOUT_NOT_MODIFIED":    "The chat description is already this text; nothing was changed",
	"ADMINS_TOO_MUCH":            "The chat has reached its limit of administrators",
	"PREMIUM_ACCOUNT_REQUIRED":   "This feature needs Telegram Premium, which the account does not have. Do not retry",
	"PRIVACY_PREMIUM_REQUIRED":   "This user only accepts messages from contacts and Telegram Premium users. Do not retry",
	"ALLOW_PAYMENT_REQUIRED":     "This user charges Telegram Stars for incoming messages, and paying is not enabled for this call. Do not retry without the consent of the user of tgmcp",
	"PEER_FLOOD":                 "Telegram limits this account for acting on too many people it does not know (spam protection). Stop sending to new chats; do not retry now, the limit lifts after hours or days",
	"FROZEN_METHOD_INVALID":      "The account is frozen by Telegram and can only read. The owner has to appeal in the official app (see list_accounts: \"frozen\"); do not retry",
	"FROZEN_PARTICIPANT_MISSING": "The account is frozen by Telegram and cannot take part in this chat. The owner has to appeal in the official app; do not retry",

	// Messages.
	"MESSAGE_ID_INVALID":             "There is no such message in this chat: the message ID is wrong, belongs to another chat, or the message was deleted. Get valid IDs with get_messages or search_messages",
	"MSG_ID_INVALID":                 "There is no such message in this chat: the message ID is wrong, belongs to another chat, or the message was deleted. Get valid IDs with get_messages or search_messages",
	"MESSAGE_IDS_EMPTY":              "No message IDs were given. Pass at least one message ID",
	"REPLY_MESSAGE_ID_INVALID":       "The message to reply to does not exist in this chat. Check the ID with get_messages",
	"MESSAGE_NOT_MODIFIED":           "The message already has exactly this content, so nothing was changed. This is not a failure; do not retry",
	"MESSAGE_EMPTY":                  "The message has no text. Pass a non-empty text",
	"MESSAGE_TOO_LONG":               "The text is too long: a message holds up to 4096 characters. Split it into several messages",
	"MEDIA_CAPTION_TOO_LONG":         "The caption is too long: captions hold up to 1024 characters (4096 with Telegram Premium). Shorten it, or send the text as a separate message",
	"MESSAGE_EDIT_TIME_EXPIRED":      "This message is too old to be edited (Telegram allows edits for 48 hours in most chats). Send a new message instead",
	"MESSAGE_AUTHOR_REQUIRED":        "Only the author of the message can do this, and the account did not send it",
	"MESSAGE_DELETE_FORBIDDEN":       "The account may not delete this message: it is not its own message and the account lacks the administrator right, or the message is too old",
	"MEDIA_EMPTY":                    "The media is missing or cannot be used. Check the file or the message it is taken from",
	"MEDIA_INVALID":                  "Telegram rejected this media. Check the file type",
	"MEDIA_PREV_INVALID":             "The previous media of the message cannot be replaced by this one",
	"ENTITY_BOUNDS_INVALID":          "The text formatting is malformed. Check that every formatting mark is closed, or send the text without formatting",
	"ENTITIES_TOO_LONG":              "The text has too many formatted parts. Simplify the formatting",
	"TOPIC_CLOSED":                   "This forum topic is closed, so nothing can be posted in it. Choose another topic with list_topics",
	"TOPIC_DELETED":                  "This forum topic was deleted. Choose another topic with list_topics",
	"TOPIC_ID_INVALID":               "There is no such forum topic in this chat. Get the topic IDs with list_topics",
	"CHANNEL_FORUM_MISSING":          "This chat has no forum topics. Use get_messages without a topic",
	"REACTION_INVALID":               "This reaction is not allowed in this chat. See \"available_reactions\" in get_chat",
	"REACTION_EMPTY":                 "No reaction was given",
	"REACTIONS_TOO_MANY":             "The account cannot add more reactions to this message",
	"SCHEDULE_DATE_TOO_LATE":         "The schedule date is too far in the future: messages can be scheduled up to one year ahead",
	"SCHEDULE_DATE_INVALID":          "The schedule date is invalid: it must be in the future",
	"SCHEDULE_TOO_MUCH":              "The chat has reached its limit of 100 scheduled messages",
	"SCHEDULE_BOT_NOT_ALLOWED":       "Messages to bots cannot be scheduled",
	"QUERY_TOO_SHORT":                "The search query is too short. Use a longer query",
	"SEARCH_QUERY_EMPTY":             "The search query is empty. Pass a query, or use a filter that does not need one",
	"SEARCH_WITH_LINK_NOT_SUPPORTED": "Telegram cannot search by a link here. Search for words instead",
	"FOLDER_ID_INVALID":              "There is no such chat folder. Get the folder IDs with list_folders",
	"PINNED_DIALOGS_TOO_MUCH":        "The limit of pinned chats is reached. Unpin another chat first",
	"PINNED_TOO_MUCH":                "The limit of pinned items is reached. Unpin another one first",
	"BOT_RESPONSE_TIMEOUT":           "The bot did not answer in time. It may be offline; try again later, once",
	"BUTTON_DATA_INVALID":            "This button no longer works: the message was changed. Read the message again with get_message and use its current buttons",
	"DATA_INVALID":                   "Telegram rejected the data of this button or request. Read the message again with get_message",
	"MESSAGE_POLL_CLOSED":            "This poll is closed and takes no more votes",
	"OPTION_INVALID":                 "This is not one of the options of the poll. Read the poll again with get_message",
	"REVOTE_NOT_ALLOWED":             "The vote in this poll cannot be changed",
	"FILE_REFERENCE_EXPIRED":         "The reference to this file is outdated. Read the message again with get_message and repeat the call",
	"FILE_REFERENCE_INVALID":         "The reference to this file is not valid. Read the message again with get_message and repeat the call",
	"FILE_PARTS_INVALID":             "The file upload was rejected: the file is too large or was sent incorrectly",
	"FILE_PART_LENGTH_INVALID":       "The file upload was rejected",
	"PHOTO_INVALID_DIMENSIONS":       "Telegram does not accept the dimensions of this image as a photo. Send it as a file (document) instead",
	"PHOTO_EXT_INVALID":              "Telegram does not accept this image format as a photo. Send it as a file (document) instead",
	"IMAGE_PROCESS_FAILED":           "Telegram could not process this image. Send it as a file (document) instead",
	"WEBPAGE_CURL_FAILED":            "Telegram could not fetch this URL",
	"WEBPAGE_MEDIA_EMPTY":            "Telegram found no usable media at this URL",
	"INPUT_FILTER_INVALID":           "Telegram does not support this search filter here. Try another filter or none",
	"TAKEOUT_INIT_DELAY":             "Telegram requires a waiting period before this data export. Do not retry now",
	"STICKERS_EMPTY":                 "No stickers were given",
	"CONTACT_ID_INVALID":             "This user is not in the contact list of the account",
	"PHONE_NUMBER_INVALID":           "This is not a valid phone number. Use the international format, e.g. +15551234567",
	"PHONE_NOT_OCCUPIED":             "No Telegram account uses this phone number, or its owner hides it",
	"ABOUT_TOO_LONG":                 "The bio is too long",
	"FIRSTNAME_INVALID":              "The first name is not valid",
	"CHAT_TITLE_EMPTY":               "The chat title is empty. Pass a title",
	"HASH_INVALID":                   "The session reference is invalid",
	"LIMIT_INVALID":                  "Telegram rejected the page size. Use a smaller limit",
	"OFFSET_INVALID":                 "Telegram rejected the paging position. Start again without a cursor",
	"OFFSET_PEER_ID_INVALID":         "Telegram rejected the paging position. Start again without a cursor",
	"MIN_DATE_INVALID":               "The start of the date range is invalid",
	"MAX_DATE_INVALID":               "The end of the date range is invalid",
	"FROM_PEER_INVALID":              "The sender filter is invalid: it must be a user or a chat known to the account",
	"MSG_TOO_OLD":                    "This message is too old for this operation",

	// Session and account.
	"AUTH_KEY_UNREGISTERED":   "The Telegram session of this account is no longer valid: it was signed out. Ask the user to open the tgmcp settings page and sign in again; do not retry",
	"AUTH_KEY_INVALID":        "The Telegram session of this account is no longer valid. Ask the user to open the tgmcp settings page and sign in again; do not retry",
	"AUTH_KEY_DUPLICATED":     "The Telegram session of this account was used from two places at once and Telegram invalidated it. Ask the user to open the tgmcp settings page and sign in again; do not retry",
	"SESSION_REVOKED":         "The Telegram session of this account was terminated from another device. Ask the user to open the tgmcp settings page and sign in again; do not retry",
	"SESSION_EXPIRED":         "The Telegram session of this account has expired. Ask the user to open the tgmcp settings page and sign in again; do not retry",
	"SESSION_PASSWORD_NEEDED": "The account needs its two-step verification password. Ask the user to finish signing in on the tgmcp settings page",
	"USER_DEACTIVATED":        "This Telegram account was deleted. Nothing can be done with it",
	"USER_DEACTIVATED_BAN":    "This Telegram account was banned by Telegram. Nothing can be done with it; tell the user of tgmcp",
	"API_ID_INVALID":          "The Telegram API credentials are not valid. Ask the user to fix api_id and api_hash on the tgmcp settings page",
	"CONNECTION_NOT_INITED":   "The connection to Telegram is not ready yet. Try again in a few seconds, once",
}

// rpcPrefixes explains families of RPC errors that share a prefix; checked
// when the exact type is not in rpcCatalog.
var rpcPrefixes = []struct{ prefix, text string }{
	{"CHAT_SEND_", "This chat does not allow the account to send this kind of content. Send plain text instead, or check \"permissions\" with get_chat"},
	{"FILE_REFERENCE_", "The reference to this file is outdated. Read the message again with get_message and repeat the call"},
	{"FROZEN_", "The account is frozen by Telegram and can only read. The owner has to appeal in the official app; do not retry"},
	{"PRIVACY_", "The privacy settings of the other side forbid this action. Do not retry"},
}

func translateRPC(rpc *tgerr.Error) string {
	name := rpc.Message
	if name == "" {
		name = rpc.Type
	}
	switch rpc.Type {
	case tgerr.ErrFloodWait:
		return fmt.Sprintf("Telegram rate limit: this kind of request is blocked for the account for %s. "+
			"Do not repeat it before that; requests of other kinds still work (%s).", waitText(rpc.Argument), name)
	case tgerr.ErrPremiumFloodWait:
		return fmt.Sprintf("Telegram rate limit for accounts without Premium: this kind of request is blocked for %s. "+
			"Do not repeat it before that (%s).", waitText(rpc.Argument), name)
	case "SLOWMODE_WAIT":
		return fmt.Sprintf("This chat is in slow mode: the account can post here again in %s. "+
			"Do not retry earlier (%s).", waitText(rpc.Argument), name)
	case "FLOOD_TEST_PHONE_WAIT", "TAKEOUT_INIT_DELAY":
		return fmt.Sprintf("Telegram requires waiting %s before this request. Do not retry earlier (%s).",
			waitText(rpc.Argument), name)
	}
	if text, ok := rpcCatalog[rpc.Type]; ok {
		return fmt.Sprintf("%s (%s).", text, name)
	}
	for _, family := range rpcPrefixes {
		if strings.HasPrefix(rpc.Type, family.prefix) {
			return fmt.Sprintf("%s (%s).", family.text, name)
		}
	}
	switch {
	case rpc.Code == 500 || rpc.Code < 0:
		return fmt.Sprintf("Telegram had an internal problem with this request. It is usually temporary: "+
			"try again once in a few seconds, and report the failure if it repeats (%s, code %d).", name, rpc.Code)
	case rpc.Code == 401:
		return fmt.Sprintf("Telegram does not accept the session of this account. Ask the user to open "+
			"the tgmcp settings page and sign in again; do not retry (%s, code %d).", name, rpc.Code)
	case rpc.Code == 403:
		return fmt.Sprintf("Telegram forbids this action for the account in this chat. Do not retry "+
			"(%s, code %d).", name, rpc.Code)
	case rpc.Code == 420:
		return fmt.Sprintf("Telegram rate limit: wait %s before repeating this request (%s, code %d).",
			waitText(rpc.Argument), name, rpc.Code)
	}
	return fmt.Sprintf("Telegram rejected the request with the error %s (code %d). Check the arguments; "+
		"do not repeat the same call unchanged.", name, rpc.Code)
}

// waitText renders a wait of the given number of seconds for the model.
func waitText(seconds int) string {
	if seconds <= 0 {
		return "a while"
	}
	switch {
	case seconds < 120:
		return fmt.Sprintf("%d seconds", seconds)
	case seconds < 2*60*60:
		return fmt.Sprintf("%d seconds (about %d minutes)", seconds, (seconds+30)/60)
	}
	return fmt.Sprintf("%d seconds (about %d hours)", seconds, (seconds+1800)/3600)
}
