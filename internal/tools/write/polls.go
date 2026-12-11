package writetools

import (
	"context"
	"strconv"
	"strings"

	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// Limits of polls.
const (
	minPollOptions     = 2
	maxPollOptions     = 12
	maxPollQuestion    = 255
	maxPollOption      = 100
	maxPollExplanation = 200
)

func registerPollTools(r *toolkit.Registry) {
	toolkit.Register(r, toolkit.Spec{
		Name:  "send_poll",
		Title: "Send poll",
		Description: "Send a poll to a chat: a question with 2 to 12 answer options. By default the poll is anonymous with one choice per voter; " +
			"it can allow several choices, show who voted, or be a quiz with one correct option and an explanation. " +
			"Polls cannot be sent to private chats with people (only to groups, channels, bots and Saved Messages). " +
			"Every call sends a new poll: never repeat a call that succeeded. Returns the sent message.",
		Class: core.ClassWrite,
	}, sendPoll)

	toolkit.Register(r, toolkit.Spec{
		Name:  "vote_poll",
		Title: "Vote in poll",
		Description: "Vote in a poll on behalf of the account, or retract its vote. Options are chosen by their position in the poll, counting from 0. " +
			"In a non-anonymous poll the other members see the vote. In a quiz the vote cannot be changed afterwards. " +
			"An empty options list retracts the vote.",
		Class: core.ClassWrite,
	}, votePoll)
}

type sendPollIn struct {
	toolkit.AccountArg
	Chat           string   `json:"chat" jsonschema:"Chat to send the poll to: a chat ID from list_chats, an @username, a t.me link, or \"me\"."`
	Question       string   `json:"question" jsonschema:"The question, plain text, at most 255 characters."`
	Options        []string `json:"options" jsonschema:"Answer options, 2 to 12, plain text, each at most 100 characters."`
	MultipleChoice bool     `json:"multiple_choice,omitempty" jsonschema:"Let a voter choose several options."`
	PublicVoters   bool     `json:"public_voters,omitempty" jsonschema:"Show who voted for what. Polls are anonymous by default."`
	CorrectOption  *int     `json:"correct_option,omitempty" jsonschema:"Makes the poll a quiz: position of the correct option, counting from 0."`
	Explanation    string   `json:"explanation,omitempty" jsonschema:"Quiz only: text shown to a voter who chose a wrong option, at most 200 characters."`
	ReplyTo        int      `json:"reply_to,omitempty" jsonschema:"ID of a message of this chat to reply to."`
	TopicID        int      `json:"topic_id,omitempty" jsonschema:"ID of the forum topic to post in."`
	Silent         bool     `json:"silent,omitempty" jsonschema:"Send without a notification sound for the recipients."`
	ScheduleAt     string   `json:"schedule_at,omitempty" jsonschema:"Send later, at this time in RFC 3339 format (a time without a zone is UTC). Omit to send now."`
}

func sendPoll(ctx context.Context, c *toolkit.Call, in sendPollIn) (messageResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return messageResult{}, err
	}
	question := strings.TrimSpace(in.Question)
	if question == "" {
		return messageResult{}, toolkit.UserError("question is required and must not be empty.")
	}
	if n := textLength(question); n > maxPollQuestion {
		return messageResult{}, toolkit.UserError("question is %d characters long, the limit is %d.", n, maxPollQuestion)
	}
	if len(in.Options) < minPollOptions || len(in.Options) > maxPollOptions {
		return messageResult{}, toolkit.UserError("options must have %d to %d entries, got %d.", minPollOptions, maxPollOptions, len(in.Options))
	}
	poll := tg.Poll{
		Question:       tg.TextWithEntities{Text: question},
		MultipleChoice: in.MultipleChoice,
		PublicVoters:   in.PublicVoters,
	}
	seen := make(map[string]bool, len(in.Options))
	for i, option := range in.Options {
		option = strings.TrimSpace(option)
		switch {
		case option == "":
			return messageResult{}, toolkit.UserError("options[%d] is empty: every option needs a text.", i)
		case textLength(option) > maxPollOption:
			return messageResult{}, toolkit.UserError("options[%d] is longer than %d characters.", i, maxPollOption)
		case seen[option]:
			return messageResult{}, toolkit.UserError("options[%d] repeats another option (%q): options must differ.", i, option)
		}
		seen[option] = true
		// The option key is what a vote refers to; like the official apps,
		// it is the position of the option.
		poll.Answers = append(poll.Answers, &tg.PollAnswer{
			Text:   tg.TextWithEntities{Text: option},
			Option: []byte(strconv.Itoa(i)),
		})
	}
	media := &tg.InputMediaPoll{}
	switch {
	case in.CorrectOption != nil:
		if *in.CorrectOption < 0 || *in.CorrectOption >= len(in.Options) {
			return messageResult{}, toolkit.UserError("correct_option must be a position in options, 0 to %d.", len(in.Options)-1)
		}
		if in.MultipleChoice {
			return messageResult{}, toolkit.UserError("a quiz has exactly one correct option: do not combine correct_option with multiple_choice.")
		}
		if n := textLength(in.Explanation); n > maxPollExplanation {
			return messageResult{}, toolkit.UserError("explanation is %d characters long, the limit is %d.", n, maxPollExplanation)
		}
		poll.Quiz = true
		media.CorrectAnswers = []int{*in.CorrectOption}
		media.Solution = in.Explanation
	case in.Explanation != "":
		return messageResult{}, toolkit.UserError("explanation is for quizzes only: pass correct_option too, or drop explanation.")
	}
	reply, err := replyTo(in.ReplyTo, in.TopicID)
	if err != nil {
		return messageResult{}, err
	}
	schedule, err := scheduleDate(in.ScheduleAt)
	if err != nil {
		return messageResult{}, err
	}
	if poll.ID, err = randomID(); err != nil {
		return messageResult{}, err
	}
	media.Poll = poll
	id, err := randomID()
	if err != nil {
		return messageResult{}, err
	}
	upd, err := acc.API().MessagesSendMedia(ctx, &tg.MessagesSendMediaRequest{
		Peer:         peer.InputPeer(),
		Media:        media,
		RandomID:     id,
		ReplyTo:      reply,
		Silent:       in.Silent,
		ScheduleDate: schedule,
	})
	if err != nil {
		return messageResult{}, unconfirmed(err)
	}
	return messageResult{Message: renderSent(ctx, acc, peer, upd, "", nil, 0), Scheduled: wasScheduled(schedule, upd)}, nil
}

type votePollIn struct {
	toolkit.AccountArg
	Chat      string `json:"chat" jsonschema:"Chat of the poll: a chat ID from list_chats, an @username, a t.me link, a phone number of a contact, or \"me\"."`
	MessageID int    `json:"message_id" jsonschema:"ID of the message with the poll."`
	Options   []int  `json:"options" jsonschema:"Positions of the options to vote for, counting from 0 in the order the poll shows them. Several only in a multiple-choice poll. An empty list retracts the vote."`
}

type votePollResult struct {
	// Chat is the chat of the poll.
	Chat *toolkit.Chat `json:"chat"`
	// Question is the question of the poll.
	Question string `json:"question"`
	// Voted are the texts of the options the account now votes for; empty
	// if the vote was retracted.
	Voted []string `json:"voted"`
}

func votePoll(ctx context.Context, c *toolkit.Call, in votePollIn) (votePollResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return votePollResult{}, err
	}
	if err := validateMessageID("message_id", in.MessageID); err != nil {
		return votePollResult{}, err
	}
	msg, err := fetchMessage(ctx, acc, peer, in.MessageID)
	if err != nil {
		return votePollResult{}, err
	}
	media, ok := msg.Media.(*tg.MessageMediaPoll)
	if !ok {
		return votePollResult{}, toolkit.UserError("message %d is not a poll.", in.MessageID)
	}
	poll := media.Poll
	if poll.Closed {
		return votePollResult{}, toolkit.UserError("the poll is closed: it does not accept votes any more.")
	}
	if len(in.Options) > 1 && !poll.MultipleChoice {
		return votePollResult{}, toolkit.UserError("this poll allows one option only: pass a single position in options.")
	}
	out := votePollResult{Chat: toolkit.RenderPeer(peer), Question: poll.Question.Text, Voted: []string{}}
	keys := make([][]byte, 0, len(in.Options))
	chosen := make(map[int]bool, len(in.Options))
	for _, index := range in.Options {
		if index < 0 || index >= len(poll.Answers) {
			return votePollResult{}, toolkit.UserError("option %d does not exist: the poll has %d options, numbered 0 to %d.",
				index, len(poll.Answers), len(poll.Answers)-1)
		}
		if chosen[index] {
			continue
		}
		chosen[index] = true
		answer, ok := poll.Answers[index].(*tg.PollAnswer)
		if !ok {
			return votePollResult{}, toolkit.UserError("option %d of this poll cannot be voted for through tgmcp.", index)
		}
		keys = append(keys, answer.Option)
		out.Voted = append(out.Voted, answer.Text.Text)
	}
	if _, err := acc.API().MessagesSendVote(ctx, &tg.MessagesSendVoteRequest{
		Peer:    peer.InputPeer(),
		MsgID:   in.MessageID,
		Options: keys,
	}); err != nil {
		return votePollResult{}, err
	}
	return out, nil
}
