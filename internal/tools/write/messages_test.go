package writetools

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/stretchr/testify/assert"
)

func TestSendMessage(t *testing.T) {
	t.Run("markdown to a user", func(t *testing.T) {
		e := newEnv(t)
		expect(e, sent(501, &tg.PeerUser{UserID: userID}, "hello bold"), func(req *tg.MessagesSendMessageRequest) {
			assert.Equal(t, userPeer, req.Peer)
			assert.Equal(t, "hello bold", req.Message)
			assert.Equal(t, []tg.MessageEntityClass{&tg.MessageEntityBold{Offset: 6, Length: 4}}, req.Entities)
			assert.NotZero(t, req.RandomID)
			assert.Nil(t, req.ReplyTo)
			assert.False(t, req.Silent)
			assert.False(t, req.NoWebpage)
			assert.Zero(t, req.ScheduleDate)
		})
		out := e.call("send_message", args{"chat": userRef, "text": "hello **bold**"})
		assert.EqualValues(t, 501, number(t, out, "message", "id"))
		assert.EqualValues(t, userID, number(t, out, "message", "chat_id"))
		assert.Nil(t, out["scheduled"])
	})

	t.Run("plain text keeps markup", func(t *testing.T) {
		e := newEnv(t)
		expect(e, sent(1, &tg.PeerChat{ChatID: groupID}, "x"), func(req *tg.MessagesSendMessageRequest) {
			assert.Equal(t, groupPeer, req.Peer)
			assert.Equal(t, "2 * 3 **is** 6", req.Message)
			assert.Empty(t, req.Entities)
		})
		e.call("send_message", args{"chat": groupRef, "text": "2 * 3 **is** 6", "format": "plain"})
	})

	t.Run("html", func(t *testing.T) {
		e := newEnv(t)
		expect(e, sent(1, &tg.PeerChannel{ChannelID: superID}, "x"), func(req *tg.MessagesSendMessageRequest) {
			assert.Equal(t, superPeer, req.Peer)
			assert.Equal(t, "a link", req.Message)
			assert.Equal(t, []tg.MessageEntityClass{&tg.MessageEntityTextURL{Offset: 2, Length: 4, URL: "https://example.com"}}, req.Entities)
		})
		e.call("send_message", args{"chat": superRef, "text": `a <a href="https://example.com">link</a>`, "format": "html"})
	})

	t.Run("markdown keeps line breaks and lists", func(t *testing.T) {
		e := newEnv(t)
		text := "Plan:\n- one\n- two\nsnake_case_name stays"
		expect(e, sent(1, &tg.PeerUser{UserID: userID}, "x"), func(req *tg.MessagesSendMessageRequest) {
			assert.Equal(t, text, req.Message)
			assert.Empty(t, req.Entities)
		})
		e.call("send_message", args{"chat": userRef, "text": text})
	})

	t.Run("reply, topic, silent, no preview", func(t *testing.T) {
		e := newEnv(t)
		expect(e, sent(1, &tg.PeerChannel{ChannelID: superID}, "x"), func(req *tg.MessagesSendMessageRequest) {
			assert.Equal(t, &tg.InputReplyToMessage{ReplyToMsgID: 7, TopMsgID: 3}, req.ReplyTo)
			assert.True(t, req.Silent)
			assert.True(t, req.NoWebpage)
		})
		e.call("send_message", args{"chat": superRef, "text": "hi", "reply_to": 7, "topic_id": 3, "silent": true, "no_link_preview": true})
	})

	t.Run("topic without reply", func(t *testing.T) {
		e := newEnv(t)
		expect(e, sent(1, &tg.PeerChannel{ChannelID: superID}, "x"), func(req *tg.MessagesSendMessageRequest) {
			assert.Equal(t, &tg.InputReplyToMessage{ReplyToMsgID: 3}, req.ReplyTo)
		})
		e.call("send_message", args{"chat": superRef, "text": "hi", "topic_id": 3})
	})

	// The General topic of a forum (ID 1) is not a thread: Telegram wants a
	// message for it sent as to an ordinary chat, and a reply in it without
	// top_msg_id.
	t.Run("general topic", func(t *testing.T) {
		e := newEnv(t)
		expect(e, sent(1, &tg.PeerChannel{ChannelID: superID}, "x"), func(req *tg.MessagesSendMessageRequest) {
			assert.Nil(t, req.ReplyTo)
		})
		e.call("send_message", args{"chat": superRef, "text": "hi", "topic_id": 1})

		expect(e, sent(2, &tg.PeerChannel{ChannelID: superID}, "x"), func(req *tg.MessagesSendMessageRequest) {
			assert.Equal(t, &tg.InputReplyToMessage{ReplyToMsgID: 7}, req.ReplyTo)
		})
		e.call("send_message", args{"chat": superRef, "text": "hi", "reply_to": 7, "topic_id": 1})
	})

	t.Run("scheduled", func(t *testing.T) {
		e := newEnv(t)
		fixClock(t, time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
		at := time.Date(2030, 1, 2, 9, 0, 0, 0, time.UTC)
		answer := &tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateNewScheduledMessage{
			Message: &tg.Message{ID: 9, PeerID: &tg.PeerUser{UserID: userID}, Message: "later", Out: true, Date: int(at.Unix())},
		}}}
		expect(e, answer, func(req *tg.MessagesSendMessageRequest) {
			assert.EqualValues(t, at.Unix(), req.ScheduleDate)
		})
		out := e.call("send_message", args{"chat": userRef, "text": "later", "schedule_at": "2030-01-02T12:00:00+03:00"})
		assert.Equal(t, true, out["scheduled"])
		assert.EqualValues(t, 9, number(t, out, "message", "id"))
	})

	// Telegram sends a message scheduled less than 10 seconds ahead by its
	// own clock at once: the result must not present its ID as a scheduled one.
	t.Run("schedule date that Telegram treats as now", func(t *testing.T) {
		fixClock(t, time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
		e := newEnv(t)
		expect(e, sent(9, &tg.PeerChannel{ChannelID: superID}, "x"), func(req *tg.MessagesSendMessageRequest) {
			assert.NotZero(t, req.ScheduleDate)
		})
		out := e.call("send_message", args{"chat": superRef, "text": "hi", "schedule_at": "2030-01-01T00:00:15Z"})
		assert.Nil(t, out["scheduled"])
		assert.EqualValues(t, 9, number(t, out, "message", "id"))

		expect(e, &tg.UpdateShortSentMessage{ID: 10, Out: true, Date: 1700000000}, func(*tg.MessagesSendMessageRequest) {})
		out = e.call("send_message", args{"chat": userRef, "text": "hi", "schedule_at": "2030-01-01T00:00:15Z"})
		assert.Nil(t, out["scheduled"])
	})

	// The other way round: Telegram queues a message that had no schedule
	// date (a video for a large channel, until it is processed). Its ID is
	// an ID of the schedule queue: used as a message ID it would name an
	// unrelated old post of the channel.
	t.Run("message that Telegram queued on its own", func(t *testing.T) {
		e := newEnv(t)
		answer := &tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateNewScheduledMessage{
			Message: &tg.Message{ID: 3, PeerID: &tg.PeerChannel{ChannelID: broadcastID}, Message: "x", Out: true, Date: 1700000600},
		}}}
		expect(e, answer, func(req *tg.MessagesSendMessageRequest) {
			assert.Zero(t, req.ScheduleDate)
		})
		out := e.call("send_message", args{"chat": broadcastRef, "text": "x"})
		assert.Equal(t, true, out["scheduled"])
	})

	t.Run("short answer of a private chat is rebuilt", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.UpdateShortSentMessage{ID: 77, Out: true, Date: 1700000000}, func(*tg.MessagesSendMessageRequest) {})
		out := e.call("send_message", args{"chat": userRef, "text": "hi there", "format": "plain"})
		assert.EqualValues(t, 77, number(t, out, "message", "id"))
		assert.EqualValues(t, userID, number(t, out, "message", "chat_id"))
		assert.Equal(t, "hi there", field(t, out, "message", "text"))
	})

	t.Run("saved messages", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.UpdateShortSentMessage{ID: 5, Out: true, Date: 1700000000}, func(req *tg.MessagesSendMessageRequest) {
			assert.Equal(t, &tg.InputPeerSelf{}, req.Peer)
		})
		out := e.call("send_message", args{"chat": "me", "text": "note"})
		assert.EqualValues(t, selfID, number(t, out, "message", "chat_id"))
	})

	t.Run("a failed send is not repeated", func(t *testing.T) {
		e := newEnv(t)
		// Exactly one request is scripted: a second attempt would be an
		// unexpected request and fail the test.
		expectErr(e, "CHAT_WRITE_FORBIDDEN", func(*tg.MessagesSendMessageRequest) {})
		e.callErr("send_message", args{"chat": superRef, "text": "hi"})
	})
}

// A request that sends something and is aborted without an answer may have
// been carried out: the model must not be told to try again, as the toolkit
// does for a timeout.
func TestUnansweredSendIsNotToBeRepeated(t *testing.T) {
	for _, cause := range []error{context.DeadlineExceeded, context.Canceled} {
		e := newEnv(t)
		e.Mock.ExpectFunc(typed(e, func(*tg.MessagesSendMessageRequest) {})).ThenErr(fmt.Errorf("invoke: %w", cause))
		msg := e.callErr("send_message", args{"chat": userRef, "text": "hi"}, "Do NOT repeat the call blindly")
		assert.NotContains(t, msg, "try again once")

		e.Mock.ExpectFunc(typed(e, func(*tg.MessagesForwardMessagesRequest) {})).ThenErr(cause)
		e.callErr("forward_messages", args{"from_chat": userRef, "to_chat": superRef, "message_ids": []int{1}}, "Do NOT repeat the call blindly")

		e.Mock.ExpectFunc(typed(e, func(*tg.ChannelsCreateChannelRequest) {})).ThenErr(cause)
		e.callErr("create_group", args{"title": "T", "type": "channel"}, "Do NOT repeat the call blindly")
	}

	// An error of Telegram is an answer: the request was refused.
	e := newEnv(t)
	expectErr(e, "CHAT_WRITE_FORBIDDEN", func(*tg.MessagesSendMessageRequest) {})
	msg := e.callErr("send_message", args{"chat": userRef, "text": "hi"}, "CHAT_WRITE_FORBIDDEN")
	assert.NotContains(t, msg, "Do NOT repeat")
}

func TestSendMessageValidation(t *testing.T) {
	fixClock(t, time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
	// No request is scripted: validation must fail before Telegram is called.
	cases := []struct {
		name string
		args args
		want string
	}{
		{"empty text", args{"chat": userRef, "text": "  \n "}, "must not be empty"},
		{"only markup", args{"chat": userRef, "text": "<b> </b>", "format": "html"}, "only markup"},
		{"too long", args{"chat": userRef, "text": strings.Repeat("a", 4097), "format": "plain"}, "4096"},
		{"too long in utf-16", args{"chat": userRef, "text": strings.Repeat("😀", 2049), "format": "plain"}, "4098 characters"},
		{"unknown format", args{"chat": userRef, "text": "hi", "format": "rtf"}, "format must be"},
		{"schedule in the past", args{"chat": userRef, "text": "hi", "schedule_at": "2029-12-31T23:00:00Z"}, "past"},
		{"schedule too far", args{"chat": userRef, "text": "hi", "schedule_at": "2031-06-01T00:00:00Z"}, "365 days"},
		{"schedule not a time", args{"chat": userRef, "text": "hi", "schedule_at": "tomorrow"}, "not a valid time"},
		{"negative reply", args{"chat": userRef, "text": "hi", "reply_to": -1}, "reply_to"},
		{"missing chat", args{"chat": "", "text": "hi"}, "chat is required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			newEnv(t).callErr("send_message", tc.args, tc.want)
		})
	}

	t.Run("exactly 4096 characters pass", func(t *testing.T) {
		e := newEnv(t)
		expect(e, sent(1, &tg.PeerUser{UserID: userID}, "x"), func(req *tg.MessagesSendMessageRequest) {
			assert.Len(t, req.Message, 4096)
		})
		e.call("send_message", args{"chat": userRef, "text": strings.Repeat("a", 4096), "format": "plain"})
	})
}

func TestEditMessage(t *testing.T) {
	t.Run("request", func(t *testing.T) {
		e := newEnv(t)
		answer := &tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateEditChannelMessage{
			Message: &tg.Message{ID: 12, PeerID: &tg.PeerChannel{ChannelID: superID}, Message: "new text", Out: true, Date: 1700000000},
		}}}
		expect(e, answer, func(req *tg.MessagesEditMessageRequest) {
			assert.Equal(t, superPeer, req.Peer)
			assert.Equal(t, 12, req.ID)
			assert.Equal(t, "new text", req.Message)
			assert.Equal(t, []tg.MessageEntityClass{&tg.MessageEntityItalic{Offset: 0, Length: 3}}, req.Entities)
			assert.True(t, req.NoWebpage)
		})
		out := e.call("edit_message", args{"chat": superRef, "message_id": 12, "text": "*new* text", "no_link_preview": true})
		assert.EqualValues(t, 12, number(t, out, "message", "id"))
	})

	t.Run("not modified", func(t *testing.T) {
		e := newEnv(t)
		expectErr(e, "MESSAGE_NOT_MODIFIED", func(*tg.MessagesEditMessageRequest) {})
		e.callErr("edit_message", args{"chat": userRef, "message_id": 12, "text": "same"}, "already has exactly this text")
	})

	t.Run("validation", func(t *testing.T) {
		e := newEnv(t)
		e.callErr("edit_message", args{"chat": userRef, "message_id": 0, "text": "x"}, "message_id")
		e.callErr("edit_message", args{"chat": userRef, "message_id": 5, "text": ""}, "must not be empty")
	})
}

func TestForwardMessages(t *testing.T) {
	t.Run("request", func(t *testing.T) {
		e := newEnv(t)
		answer := &tg.Updates{Updates: []tg.UpdateClass{
			&tg.UpdateNewChannelMessage{Message: &tg.Message{ID: 100, PeerID: &tg.PeerChannel{ChannelID: superID}, Message: "a", Out: true, Date: 1700000000}},
			&tg.UpdateNewChannelMessage{Message: &tg.Message{ID: 101, PeerID: &tg.PeerChannel{ChannelID: superID}, Message: "b", Out: true, Date: 1700000000}},
		}}
		expect(e, answer, func(req *tg.MessagesForwardMessagesRequest) {
			assert.Equal(t, userPeer, req.FromPeer)
			assert.Equal(t, superPeer, req.ToPeer)
			assert.Equal(t, []int{3, 5}, req.ID, "sorted, without duplicates")
			if assert.Len(t, req.RandomID, 2) {
				assert.NotEqual(t, req.RandomID[0], req.RandomID[1])
			}
			assert.True(t, req.DropAuthor)
			assert.True(t, req.DropMediaCaptions)
			assert.True(t, req.Silent)
			assert.Equal(t, 4, req.TopMsgID)
		})
		out := e.call("forward_messages", args{
			"from_chat": userRef, "to_chat": superRef, "message_ids": []int{5, 3, 5},
			"hide_author": true, "hide_captions": true, "silent": true, "topic_id": 4,
		})
		assert.Len(t, out["messages"], 2)
		// The audit log records the chat that received the messages.
		assert.Equal(t, superRef, e.Audit.Recent(1)[0].Target)
	})

	t.Run("general topic is not a thread", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.MessagesForwardMessagesRequest) {
			assert.Zero(t, req.TopMsgID)
		})
		e.call("forward_messages", args{"from_chat": userRef, "to_chat": superRef, "message_ids": []int{3}, "topic_id": 1})
	})

	t.Run("validation", func(t *testing.T) {
		e := newEnv(t)
		ids := make([]int, 101)
		for i := range ids {
			ids[i] = i + 1
		}
		e.callErr("forward_messages", args{"from_chat": userRef, "to_chat": superRef, "message_ids": ids}, "at most 100")
		e.callErr("forward_messages", args{"from_chat": userRef, "to_chat": superRef, "message_ids": []int{}}, "at least one")
		e.callErr("forward_messages", args{"from_chat": userRef, "to_chat": superRef, "message_ids": []int{0}}, "positive")
		e.callErr("forward_messages", args{"from_chat": userRef, "to_chat": superRef, "message_ids": []int{1}, "hide_captions": true}, "hide_author")
		e.callErr("forward_messages", args{"from_chat": "", "to_chat": superRef, "message_ids": []int{1}}, "from_chat is required")
	})
}

func TestDeleteMessages(t *testing.T) {
	t.Run("channel", func(t *testing.T) {
		e := newEnv(t)
		expect(e, affected(2), func(req *tg.ChannelsDeleteMessagesRequest) {
			assert.Equal(t, superChannel, req.Channel)
			assert.Equal(t, []int{4, 9}, req.ID)
		})
		out := e.call("delete_messages", args{"chat": superRef, "message_ids": []int{9, 4}, "for_everyone": true})
		assert.EqualValues(t, 2, number(t, out, "deleted"))
	})

	t.Run("channel only for me is impossible", func(t *testing.T) {
		e := newEnv(t)
		e.callErr("delete_messages", args{"chat": broadcastRef, "message_ids": []int{9}, "for_everyone": false}, "only be deleted for everyone")
	})

	t.Run("private chat deletes only messages of that chat", func(t *testing.T) {
		e := newEnv(t)
		// Message 8 exists, but in another chat: IDs of private chats are
		// global to the account, and deleteMessages takes no chat.
		expect(e, messagesOf(
			&tg.Message{ID: 7, PeerID: &tg.PeerUser{UserID: userID}, Message: "mine"},
			&tg.Message{ID: 8, PeerID: &tg.PeerUser{UserID: botID}, Message: "other chat"},
			&tg.MessageEmpty{ID: 9},
		), func(req *tg.MessagesGetMessagesRequest) {
			assert.Equal(t, []tg.InputMessageClass{&tg.InputMessageID{ID: 7}, &tg.InputMessageID{ID: 8}, &tg.InputMessageID{ID: 9}}, req.ID)
		})
		expect(e, affected(1), func(req *tg.MessagesDeleteMessagesRequest) {
			assert.Equal(t, []int{7}, req.ID)
			assert.True(t, req.Revoke)
		})
		out := e.call("delete_messages", args{"chat": userRef, "message_ids": []int{7, 8, 9}, "for_everyone": true})
		assert.EqualValues(t, 1, number(t, out, "deleted"))
		assert.Equal(t, []any{float64(8), float64(9)}, out["not_found"])
	})

	t.Run("basic group only for me", func(t *testing.T) {
		e := newEnv(t)
		expect(e, messagesOf(&tg.Message{ID: 7, PeerID: &tg.PeerChat{ChatID: groupID}, Message: "x"}), func(*tg.MessagesGetMessagesRequest) {})
		expect(e, affected(1), func(req *tg.MessagesDeleteMessagesRequest) {
			assert.Equal(t, []int{7}, req.ID)
			assert.False(t, req.Revoke)
		})
		e.call("delete_messages", args{"chat": groupRef, "message_ids": []int{7}, "for_everyone": false})
	})

	t.Run("service messages can be deleted", func(t *testing.T) {
		e := newEnv(t)
		expect(e, messagesOf(
			&tg.MessageService{ID: 7, PeerID: &tg.PeerUser{UserID: userID}, Action: &tg.MessageActionPhoneCall{CallID: 1}},
		), func(*tg.MessagesGetMessagesRequest) {})
		expect(e, affected(1), func(req *tg.MessagesDeleteMessagesRequest) {
			assert.Equal(t, []int{7}, req.ID)
		})
		out := e.call("delete_messages", args{"chat": userRef, "message_ids": []int{7}, "for_everyone": false})
		assert.EqualValues(t, 1, number(t, out, "deleted"))
		assert.Nil(t, out["not_found"])
	})

	t.Run("nothing of this chat: nothing is deleted", func(t *testing.T) {
		e := newEnv(t)
		expect(e, messagesOf(&tg.Message{ID: 8, PeerID: &tg.PeerUser{UserID: botID}, Message: "other chat"}), func(*tg.MessagesGetMessagesRequest) {})
		e.callErr("delete_messages", args{"chat": userRef, "message_ids": []int{8}, "for_everyone": true}, "nothing was deleted")
	})

	t.Run("validation", func(t *testing.T) {
		e := newEnv(t)
		e.callErr("delete_messages", args{"chat": userRef, "message_ids": []int{}, "for_everyone": true}, "at least one")
		// for_everyone has no default: the caller must decide.
		e.callErr("delete_messages", args{"chat": userRef, "message_ids": []int{1}}, "for_everyone")
	})
}

func TestDeleteScheduledMessages(t *testing.T) {
	e := newEnv(t)
	expect(e, &tg.Updates{}, func(req *tg.MessagesDeleteScheduledMessagesRequest) {
		assert.Equal(t, userPeer, req.Peer)
		assert.Equal(t, []int{2, 3}, req.ID)
	})
	out := e.call("delete_scheduled_messages", args{"chat": userRef, "message_ids": []int{3, 2}})
	assert.Contains(t, out["status"], "2 scheduled")
}

func TestMarkRead(t *testing.T) {
	t.Run("private chat", func(t *testing.T) {
		e := newEnv(t)
		expect(e, affected(3), func(req *tg.MessagesReadHistoryRequest) {
			assert.Equal(t, userPeer, req.Peer)
			assert.Equal(t, 0, req.MaxID)
		})
		e.call("mark_read", args{"chat": userRef})
	})

	t.Run("basic group up to a message", func(t *testing.T) {
		e := newEnv(t)
		expect(e, affected(3), func(req *tg.MessagesReadHistoryRequest) {
			assert.Equal(t, groupPeer, req.Peer)
			assert.Equal(t, 40, req.MaxID)
		})
		e.call("mark_read", args{"chat": groupRef, "max_id": 40})
	})

	t.Run("channel with mentions and reactions", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.BoolTrue{}, func(req *tg.ChannelsReadHistoryRequest) {
			assert.Equal(t, superChannel, req.Channel)
			assert.Equal(t, 0, req.MaxID)
		})
		// Telegram clears mentions in batches: Offset > 0 asks for another call.
		expect(e, &tg.MessagesAffectedHistory{Offset: 1}, func(req *tg.MessagesReadMentionsRequest) {
			assert.Equal(t, superPeer, req.Peer)
		})
		expect(e, &tg.MessagesAffectedHistory{}, func(req *tg.MessagesReadMentionsRequest) {})
		expect(e, &tg.MessagesAffectedHistory{}, func(req *tg.MessagesReadReactionsRequest) {
			assert.Equal(t, superPeer, req.Peer)
		})
		out := e.call("mark_read", args{"chat": superRef, "mentions": true, "reactions": true})
		assert.Equal(t, "messages marked as read, mentions cleared, reactions cleared", out["status"])
	})
}

func TestSendReaction(t *testing.T) {
	t.Run("set", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.MessagesSendReactionRequest) {
			assert.Equal(t, superPeer, req.Peer)
			assert.Equal(t, 15, req.MsgID)
			assert.Equal(t, []tg.ReactionClass{&tg.ReactionEmoji{Emoticon: "👍"}}, req.Reaction)
			assert.True(t, req.AddToRecent)
			assert.True(t, req.Big)
		})
		out := e.call("send_reaction", args{"chat": superRef, "message_id": 15, "emoji": "👍", "big": true})
		assert.Equal(t, "reaction set", out["status"])
	})

	t.Run("custom emoji", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.MessagesSendReactionRequest) {
			assert.Equal(t, []tg.ReactionClass{&tg.ReactionCustomEmoji{DocumentID: 5368324170671202286}}, req.Reaction)
		})
		e.call("send_reaction", args{"chat": userRef, "message_id": 15, "custom_emoji_id": "5368324170671202286"})
	})

	t.Run("remove", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.MessagesSendReactionRequest) {
			assert.Equal(t, userPeer, req.Peer)
			assert.Empty(t, req.Reaction)
			assert.False(t, req.AddToRecent)
		})
		out := e.call("send_reaction", args{"chat": userRef, "message_id": 15, "remove": true})
		assert.Equal(t, "reaction removed", out["status"])
	})

	t.Run("validation", func(t *testing.T) {
		e := newEnv(t)
		e.callErr("send_reaction", args{"chat": userRef, "message_id": 15}, "exactly one")
		e.callErr("send_reaction", args{"chat": userRef, "message_id": 15, "emoji": "👍", "remove": true}, "exactly one")
		e.callErr("send_reaction", args{"chat": userRef, "message_id": 15, "custom_emoji_id": "abc"}, "decimal number")
		e.callErr("send_reaction", args{"chat": userRef, "message_id": 15, "emoji": "this is not an emoji"}, "single emoji")
	})
}

func TestPinMessage(t *testing.T) {
	t.Run("pin silently by default", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.MessagesUpdatePinnedMessageRequest) {
			assert.Equal(t, superPeer, req.Peer)
			assert.Equal(t, 8, req.ID)
			assert.True(t, req.Silent)
			assert.False(t, req.Unpin)
			assert.False(t, req.PmOneside)
		})
		e.call("pin_message", args{"chat": superRef, "message_id": 8})
	})

	t.Run("pin with notification, one side", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.MessagesUpdatePinnedMessageRequest) {
			assert.Equal(t, userPeer, req.Peer)
			assert.False(t, req.Silent)
			assert.True(t, req.PmOneside)
		})
		e.call("pin_message", args{"chat": userRef, "message_id": 8, "notify": true, "only_for_me": true})
	})

	t.Run("only_for_me needs a private chat", func(t *testing.T) {
		newEnv(t).callErr("pin_message", args{"chat": groupRef, "message_id": 8, "only_for_me": true}, "private chats only")
	})

	t.Run("unpin one", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.MessagesUpdatePinnedMessageRequest) {
			assert.Equal(t, groupPeer, req.Peer)
			assert.Equal(t, 8, req.ID)
			assert.True(t, req.Unpin)
		})
		e.call("unpin_message", args{"chat": groupRef, "message_id": 8})
	})

	t.Run("unpin all", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.MessagesAffectedHistory{Offset: 5}, func(req *tg.MessagesUnpinAllMessagesRequest) {
			assert.Equal(t, superPeer, req.Peer)
		})
		expect(e, &tg.MessagesAffectedHistory{}, func(*tg.MessagesUnpinAllMessagesRequest) {})
		out := e.call("unpin_message", args{"chat": superRef, "all": true})
		assert.Equal(t, "all messages unpinned", out["status"])
	})

	// Unpinning everything cannot be undone: it is held to the level of the
	// destructive tools, although unpin_message is a write tool.
	t.Run("unpin all needs full access", func(t *testing.T) {
		e := newEnv(t)
		// Nothing is scripted: the refusal must not reach Telegram.
		e.CallAs(writePrincipal, "unpin_message", map[string]any{"chat": superRef, "all": true}).
			RequireError("needs full access", "has write access", "Nothing was unpinned", "Tell the user")

		expect(e, &tg.MessagesAffectedHistory{}, func(*tg.MessagesUnpinAllMessagesRequest) {})
		out := e.callAs(remotePrincipal, "unpin_message", args{"chat": superRef, "all": true})
		assert.Equal(t, "all messages unpinned", out["status"])
	})

	t.Run("unpin one works with write access", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.MessagesUpdatePinnedMessageRequest) {
			assert.Equal(t, 8, req.ID)
			assert.True(t, req.Unpin)
		})
		out := e.callAs(writePrincipal, "unpin_message", args{"chat": groupRef, "message_id": 8})
		assert.Equal(t, "message 8 unpinned", out["status"])
	})

	t.Run("unpin needs a message or all", func(t *testing.T) {
		e := newEnv(t)
		e.callErr("unpin_message", args{"chat": superRef}, "either message_id")
		e.callErr("unpin_message", args{"chat": superRef, "message_id": 3, "all": true}, "not both")
	})
}

func TestSaveDraft(t *testing.T) {
	t.Run("save", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.BoolTrue{}, func(req *tg.MessagesSaveDraftRequest) {
			assert.Equal(t, userPeer, req.Peer)
			assert.Equal(t, "draft text", req.Message)
			assert.Equal(t, []tg.MessageEntityClass{&tg.MessageEntityBold{Offset: 0, Length: 5}}, req.Entities)
			assert.Equal(t, &tg.InputReplyToMessage{ReplyToMsgID: 4}, req.ReplyTo)
		})
		out := e.call("save_draft", args{"chat": userRef, "text": "**draft** text", "reply_to": 4})
		assert.Contains(t, out["status"], "nothing was sent")
	})

	t.Run("empty text clears", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.BoolTrue{}, func(req *tg.MessagesSaveDraftRequest) {
			assert.Equal(t, groupPeer, req.Peer)
			assert.Empty(t, req.Message)
			assert.Nil(t, req.ReplyTo)
		})
		out := e.call("save_draft", args{"chat": groupRef, "text": ""})
		assert.Equal(t, "draft cleared", out["status"])
	})

	t.Run("too long", func(t *testing.T) {
		newEnv(t).callErr("save_draft", args{"chat": userRef, "text": strings.Repeat("a", 5000), "format": "plain"}, "limit is 4096")
	})
}

// Telegram answers a text sent to a private chat with a short update that
// does not say what the message replies to: the result must say it anyway.
func TestSendMessageResultKeepsReplyTo(t *testing.T) {
	e := newEnv(t)
	expect(e, &tg.UpdateShortSentMessage{ID: 11, Out: true, Date: 1700000000}, func(req *tg.MessagesSendMessageRequest) {
		reply, ok := req.ReplyTo.(*tg.InputReplyToMessage)
		if assert.True(t, ok) {
			assert.Equal(t, 7, reply.ReplyToMsgID)
		}
	})
	out := e.call("send_message", args{"chat": userRef, "text": "hi", "reply_to": 7})
	assert.EqualValues(t, 7, number(t, out, "message", "reply_to", "message_id"))

	expect(e, &tg.UpdateShortSentMessage{ID: 12, Out: true, Date: 1700000000}, func(*tg.MessagesSendMessageRequest) {})
	out = e.call("send_message", args{"chat": userRef, "text": "hi"})
	message, _ := out["message"].(map[string]any)
	assert.Nil(t, message["reply_to"])
}

// A rich message is parsed by Telegram: the Markdown goes out as it is, and
// an account that may not send one is told what to do instead.
func TestSendMessageRich(t *testing.T) {
	e := newEnv(t)
	sent := &tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateNewMessage{Message: &tg.Message{
		ID: 21, Out: true, PeerID: &tg.PeerUser{UserID: 100}, Date: 1700000000,
	}}}}
	expect(e, sent, func(req *tg.MessagesSendMessageRequest) {
		rich, ok := req.RichMessage.(*tg.InputRichMessageMarkdown)
		if assert.True(t, ok, "rich message = %T", req.RichMessage) {
			assert.Equal(t, "# Title\n\n    code\n\n| a | b |", rich.Markdown)
		}
		assert.Empty(t, req.Message)
		assert.Empty(t, req.Entities)
	})
	out := e.call("send_message", args{"chat": userRef, "text": "# Title\n\n\tcode\n\n| a | b |", "format": "rich"})
	assert.EqualValues(t, 21, number(t, out, "message", "id"))

	e.callErr("send_message", args{"chat": userRef, "text": "  ", "format": "rich"}, "empty")
	e.callErr("send_message", args{"chat": userRef, "text": strings.Repeat("я", 32769), "format": "rich"}, "at most 32768")

	expectErr(e, "RICH_MESSAGE_UNSUPPORTED", func(*tg.MessagesSendMessageRequest) {})
	e.callErr("send_message", args{"chat": userRef, "text": "# Title", "format": "rich"}, "cannot send rich messages", "markdown")
}
