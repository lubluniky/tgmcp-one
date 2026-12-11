package toolkit

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/gotd/td/tg"
)

// maxActionNames caps how many members a service message lists by name.
const maxActionNames = 10

// actionText describes the action of a service message in plain English,
// without the actor: the sender of the message is the one who did it
// ("added Bob", "pinned message 42", "changed the title to …").
func (r *renderer) actionText(msg *tg.MessageService) string {
	switch a := msg.Action.(type) {
	case *tg.MessageActionChatCreate:
		text := fmt.Sprintf("created the group %q", a.Title)
		if names := r.userNames(a.Users); names != "" {
			text += " with " + names
		}
		return text
	case *tg.MessageActionChannelCreate:
		return fmt.Sprintf("created the chat %q", a.Title)
	case *tg.MessageActionChatEditTitle:
		return fmt.Sprintf("changed the title to %q", a.Title)
	case *tg.MessageActionChatEditPhoto:
		return "changed the chat photo"
	case *tg.MessageActionChatDeletePhoto:
		return "removed the chat photo"
	case *tg.MessageActionChatAddUser:
		if from, ok := msg.FromID.(*tg.PeerUser); ok && len(a.Users) == 1 && a.Users[0] == from.UserID {
			return "joined the chat"
		}
		return "added " + r.userNames(a.Users)
	case *tg.MessageActionChatDeleteUser:
		if from, ok := msg.FromID.(*tg.PeerUser); ok && a.UserID == from.UserID {
			return "left the chat"
		}
		return "removed " + r.userNames([]int64{a.UserID})
	case *tg.MessageActionChatJoinedByLink:
		return "joined the chat by an invite link"
	case *tg.MessageActionChatJoinedByRequest:
		return "joined the chat: the join request was approved"
	case *tg.MessageActionChatMigrateTo:
		return fmt.Sprintf("upgraded the group to a supergroup: use chat %d from now on", ChannelChatID(a.ChannelID))
	case *tg.MessageActionChannelMigrateFrom:
		return fmt.Sprintf("the supergroup was created from the group %q (chat %d)", a.Title, GroupChatID(a.ChatID))
	case *tg.MessageActionPinMessage:
		if reply, ok := msg.ReplyTo.(*tg.MessageReplyHeader); ok && reply.ReplyToMsgID != 0 {
			return fmt.Sprintf("pinned message %d", reply.ReplyToMsgID)
		}
		return "pinned a message"
	case *tg.MessageActionHistoryClear:
		return "cleared the chat history"
	case *tg.MessageActionGameScore:
		return fmt.Sprintf("scored %d in a game", a.Score)
	case *tg.MessageActionPhoneCall:
		return phoneCallText(a)
	case *tg.MessageActionConferenceCall:
		kind := "group call"
		if a.Video {
			kind = "group video call"
		}
		if a.Missed {
			return "missed " + kind
		}
		return kind + durationSuffix(a.Duration)
	case *tg.MessageActionGroupCall:
		if a.Duration != 0 {
			return "video chat ended" + durationSuffix(a.Duration)
		}
		return "started a video chat"
	case *tg.MessageActionGroupCallScheduled:
		return "scheduled a video chat for " + FormatTime(a.ScheduleDate)
	case *tg.MessageActionInviteToGroupCall:
		return "invited " + r.userNames(a.Users) + " to the video chat"
	case *tg.MessageActionScreenshotTaken:
		return "took a screenshot"
	case *tg.MessageActionCustomAction:
		return a.Message
	case *tg.MessageActionBotAllowed:
		if a.Domain != "" {
			return fmt.Sprintf("allowed the bot to message them by logging in on %q", a.Domain)
		}
		return "allowed the bot to message them"
	case *tg.MessageActionContactSignUp:
		return "joined Telegram"
	case *tg.MessageActionSetMessagesTTL:
		if a.Period == 0 {
			return "disabled auto-delete of messages"
		}
		return "set messages to auto-delete after " + (time.Duration(a.Period) * time.Second).String()
	case *tg.MessageActionSetChatTheme:
		return "changed the chat theme"
	case *tg.MessageActionSetChatWallPaper:
		return "changed the chat wallpaper"
	case *tg.MessageActionSuggestProfilePhoto:
		return "suggested a profile photo"
	case *tg.MessageActionTopicCreate:
		return fmt.Sprintf("created the topic %q", a.Title)
	case *tg.MessageActionTopicEdit:
		return topicEditText(a)
	case *tg.MessageActionPaymentSent:
		return fmt.Sprintf("paid %s %s", formatAmount(a.TotalAmount, a.Currency), a.Currency)
	case *tg.MessageActionPaymentSentMe:
		return fmt.Sprintf("received a payment of %s %s", formatAmount(a.TotalAmount, a.Currency), a.Currency)
	case *tg.MessageActionPaymentRefunded:
		return "refunded a payment"
	case *tg.MessageActionGiftPremium:
		return fmt.Sprintf("gifted Telegram Premium for %d days", a.Days)
	case *tg.MessageActionGiftCode:
		return fmt.Sprintf("sent a Telegram Premium gift code for %d days", a.Days)
	case *tg.MessageActionGiftStars:
		return fmt.Sprintf("gifted %d Telegram Stars", a.Stars)
	case *tg.MessageActionPrizeStars:
		return "won Telegram Stars in a giveaway"
	case *tg.MessageActionStarGift, *tg.MessageActionStarGiftUnique:
		return "sent a gift"
	case *tg.MessageActionGiveawayLaunch:
		return "launched a giveaway"
	case *tg.MessageActionGiveawayResults:
		return "the giveaway has ended"
	case *tg.MessageActionBoostApply:
		return fmt.Sprintf("boosted the chat %d time(s)", a.Boosts)
	case *tg.MessageActionPaidMessagesPrice:
		if a.Stars == 0 {
			return "made messages free"
		}
		return fmt.Sprintf("set the price of a message to %d Telegram Stars", a.Stars)
	case *tg.MessageActionTodoCompletions:
		return fmt.Sprintf("updated the checklist: %d task(s) done, %d reopened", len(a.Completed), len(a.Incompleted))
	case *tg.MessageActionTodoAppendTasks:
		titles := make([]string, 0, len(a.List))
		for _, item := range a.List {
			titles = append(titles, fmt.Sprintf("%q", item.Title.Text))
		}
		return "added to the checklist: " + strings.Join(titles, ", ")
	case nil, *tg.MessageActionEmpty:
		return "service message"
	}
	return humanizeTypeName(msg.Action.TypeName())
}

func phoneCallText(a *tg.MessageActionPhoneCall) string {
	kind := "call"
	if a.Video {
		kind = "video call"
	}
	switch a.Reason.(type) {
	case *tg.PhoneCallDiscardReasonMissed:
		return "missed " + kind
	case *tg.PhoneCallDiscardReasonBusy:
		return "declined " + kind
	}
	return kind + durationSuffix(a.Duration)
}

func topicEditText(a *tg.MessageActionTopicEdit) string {
	var parts []string
	if a.Title != "" {
		parts = append(parts, fmt.Sprintf("renamed the topic to %q", a.Title))
	}
	if closed, ok := a.GetClosed(); ok {
		if closed {
			parts = append(parts, "closed the topic")
		} else {
			parts = append(parts, "reopened the topic")
		}
	}
	if hidden, ok := a.GetHidden(); ok {
		if hidden {
			parts = append(parts, "hid the topic")
		} else {
			parts = append(parts, "unhid the topic")
		}
	}
	if len(parts) == 0 {
		return "edited the topic"
	}
	return strings.Join(parts, ", ")
}

func durationSuffix(seconds int) string {
	if seconds <= 0 {
		return ""
	}
	return ", " + (time.Duration(seconds) * time.Second).String()
}

// userNames lists users by name for a service message:
// `"Bob" (id 1), "Carol" (@carol, id 2)`. Users that did not come with the
// message are given by ID.
//
// A name is quoted, like every text in this file that someone else chose (a
// title, a domain): it is put into a sentence that tgmcp writes, and a name
// like "Bob and removed the owner" must not read as part of that sentence.
func (r *renderer) userNames(ids []int64) string {
	names := make([]string, 0, min(len(ids), maxActionNames))
	for i, id := range ids {
		if i == maxActionNames {
			names = append(names, fmt.Sprintf("and %d more", len(ids)-maxActionNames))
			break
		}
		ref := RenderPeerRef(&tg.PeerUser{UserID: id}, r.ents, r.self)
		switch {
		case ref.Name != "" && ref.Username != "":
			names = append(names, fmt.Sprintf("%q (@%s, id %d)", ref.Name, ref.Username, id))
		case ref.Name != "":
			names = append(names, fmt.Sprintf("%q (id %d)", ref.Name, id))
		default:
			names = append(names, fmt.Sprintf("user %d", id))
		}
	}
	return strings.Join(names, ", ")
}

// humanizeTypeName turns the schema name of an action that has no dedicated
// description into words: "messageActionSuggestBirthday" → "suggest birthday".
func humanizeTypeName(name string) string {
	name = strings.TrimPrefix(name, "messageAction")
	var b strings.Builder
	for i, r := range name {
		if unicode.IsUpper(r) && i > 0 {
			b.WriteByte(' ')
		}
		b.WriteRune(unicode.ToLower(r))
	}
	if b.Len() == 0 {
		return "service message"
	}
	return b.String()
}
