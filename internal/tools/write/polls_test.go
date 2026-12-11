package writetools

import (
	"testing"

	"github.com/gotd/td/tg"
	"github.com/stretchr/testify/assert"
)

func TestSendPoll(t *testing.T) {
	t.Run("regular poll", func(t *testing.T) {
		e := newEnv(t)
		expect(e, sent(60, &tg.PeerChat{ChatID: groupID}, ""), func(req *tg.MessagesSendMediaRequest) {
			assert.Equal(t, groupPeer, req.Peer)
			assert.NotZero(t, req.RandomID)
			media, ok := req.Media.(*tg.InputMediaPoll)
			if !assert.True(t, ok, "media is %T", req.Media) {
				return
			}
			assert.NotZero(t, media.Poll.ID)
			assert.Equal(t, "Lunch?", media.Poll.Question.Text)
			assert.True(t, media.Poll.MultipleChoice)
			assert.True(t, media.Poll.PublicVoters)
			assert.False(t, media.Poll.Quiz)
			assert.Empty(t, media.CorrectAnswers)
			assert.Equal(t, []tg.PollAnswerClass{
				&tg.PollAnswer{Text: tg.TextWithEntities{Text: "Pizza"}, Option: []byte("0")},
				&tg.PollAnswer{Text: tg.TextWithEntities{Text: "Sushi"}, Option: []byte("1")},
			}, media.Poll.Answers)
		})
		out := e.call("send_poll", args{
			"chat": groupRef, "question": "Lunch?", "options": []string{"Pizza", " Sushi "},
			"multiple_choice": true, "public_voters": true,
		})
		assert.EqualValues(t, 60, number(t, out, "message", "id"))
	})

	t.Run("quiz", func(t *testing.T) {
		e := newEnv(t)
		expect(e, sent(61, &tg.PeerChannel{ChannelID: superID}, ""), func(req *tg.MessagesSendMediaRequest) {
			media, ok := req.Media.(*tg.InputMediaPoll)
			if !assert.True(t, ok) {
				return
			}
			assert.True(t, media.Poll.Quiz)
			assert.Equal(t, []int{1}, media.CorrectAnswers)
			assert.Equal(t, "Because.", media.Solution)
		})
		e.call("send_poll", args{
			"chat": superRef, "question": "2+2?", "options": []string{"3", "4"},
			"correct_option": 1, "explanation": "Because.",
		})
	})

	t.Run("validation", func(t *testing.T) {
		e := newEnv(t)
		e.callErr("send_poll", args{"chat": groupRef, "question": " ", "options": []string{"a", "b"}}, "question is required")
		e.callErr("send_poll", args{"chat": groupRef, "question": "q", "options": []string{"a"}}, "2 to 12")
		e.callErr("send_poll", args{"chat": groupRef, "question": "q", "options": []string{"a", ""}}, "options[1] is empty")
		e.callErr("send_poll", args{"chat": groupRef, "question": "q", "options": []string{"a", "a"}}, "repeats")
		e.callErr("send_poll", args{"chat": groupRef, "question": "q", "options": []string{"a", "b"}, "correct_option": 2}, "correct_option")
		e.callErr("send_poll", args{"chat": groupRef, "question": "q", "options": []string{"a", "b"}, "correct_option": 0, "multiple_choice": true}, "exactly one correct")
		e.callErr("send_poll", args{"chat": groupRef, "question": "q", "options": []string{"a", "b"}, "explanation": "x"}, "quizzes only")
	})
}

func TestVotePoll(t *testing.T) {
	poll := func(peer tg.PeerClass, multiple, closed bool) *tg.Message {
		return &tg.Message{ID: 70, PeerID: peer, Date: 1700000000, Media: &tg.MessageMediaPoll{
			Poll: tg.Poll{
				ID: 1, Question: tg.TextWithEntities{Text: "Lunch?"}, MultipleChoice: multiple, Closed: closed,
				Answers: []tg.PollAnswerClass{
					&tg.PollAnswer{Text: tg.TextWithEntities{Text: "Pizza"}, Option: []byte{0xA}},
					&tg.PollAnswer{Text: tg.TextWithEntities{Text: "Sushi"}, Option: []byte{0xB}},
					&tg.PollAnswer{Text: tg.TextWithEntities{Text: "Soup"}, Option: []byte{0xC}},
				},
			},
		}}
	}

	t.Run("vote sends the option keys of the poll", func(t *testing.T) {
		e := newEnv(t)
		expect(e, messagesOf(poll(&tg.PeerChat{ChatID: groupID}, true, false)), func(*tg.MessagesGetMessagesRequest) {})
		expect(e, &tg.Updates{}, func(req *tg.MessagesSendVoteRequest) {
			assert.Equal(t, groupPeer, req.Peer)
			assert.Equal(t, 70, req.MsgID)
			assert.Equal(t, [][]byte{{0xC}, {0xA}}, req.Options)
		})
		out := e.call("vote_poll", args{"chat": groupRef, "message_id": 70, "options": []int{2, 0, 2}})
		assert.Equal(t, []any{"Soup", "Pizza"}, out["voted"])
		assert.Equal(t, "Lunch?", out["question"])
	})

	t.Run("retract in a channel", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.MessagesChannelMessages{Messages: []tg.MessageClass{poll(&tg.PeerChannel{ChannelID: superID}, false, false)}},
			func(*tg.ChannelsGetMessagesRequest) {})
		expect(e, &tg.Updates{}, func(req *tg.MessagesSendVoteRequest) {
			assert.Equal(t, superPeer, req.Peer)
			assert.Empty(t, req.Options)
		})
		out := e.call("vote_poll", args{"chat": superRef, "message_id": 70, "options": []int{}})
		assert.Empty(t, out["voted"])
	})

	t.Run("refusals", func(t *testing.T) {
		e := newEnv(t)
		expect(e, messagesOf(poll(&tg.PeerChat{ChatID: groupID}, false, false)), func(*tg.MessagesGetMessagesRequest) {})
		e.callErr("vote_poll", args{"chat": groupRef, "message_id": 70, "options": []int{0, 1}}, "one option only")

		expect(e, messagesOf(poll(&tg.PeerChat{ChatID: groupID}, false, false)), func(*tg.MessagesGetMessagesRequest) {})
		e.callErr("vote_poll", args{"chat": groupRef, "message_id": 70, "options": []int{3}}, "does not exist")

		expect(e, messagesOf(poll(&tg.PeerChat{ChatID: groupID}, false, true)), func(*tg.MessagesGetMessagesRequest) {})
		e.callErr("vote_poll", args{"chat": groupRef, "message_id": 70, "options": []int{0}}, "closed")

		expect(e, messagesOf(&tg.Message{ID: 70, PeerID: &tg.PeerChat{ChatID: groupID}, Message: "text"}), func(*tg.MessagesGetMessagesRequest) {})
		e.callErr("vote_poll", args{"chat": groupRef, "message_id": 70, "options": []int{0}}, "not a poll")
	})
}
