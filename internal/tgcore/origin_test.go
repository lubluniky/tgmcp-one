package tgcore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/stretchr/testify/require"
)

func TestCommandWriteGuard(t *testing.T) {
	var g writeGuard
	msg := &tg.Message{Date: int(time.Now().Unix())}
	require.False(t, g.local(msg))
	invoke := g.Handle(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, _ bin.Decoder) error {
		_, send := in.(*tg.MessagesSendMessageRequest)
		require.Equal(t, send, g.local(msg))
		return nil
	}))
	require.NoError(t, invoke(t.Context(), &tg.MessagesEditMessageRequest{}, &tg.UpdatesBox{}))
	require.False(t, g.local(msg))
	require.NoError(t, invoke(t.Context(), &tg.MessagesSendMessageRequest{}, &tg.UpdatesBox{}))
	require.True(t, g.local(msg))
	require.False(t, g.local(&tg.Message{Date: int(g.through + 1)}))
}

func TestDelayedCommandEcho(t *testing.T) {
	var g writeGuard
	msg := &tg.Message{Out: true, ID: 77, Date: int(time.Now().Unix() + 90), PeerID: &tg.PeerChannel{ChannelID: 10}}
	invoke := g.Handle(telegram.InvokeFunc(func(_ context.Context, _ bin.Encoder, out bin.Decoder) error {
		require.True(t, g.local(msg))
		out.(*tg.UpdatesBox).Updates = &tg.UpdatesCombined{Updates: []tg.UpdateClass{
			&tg.UpdateMessageID{ID: 78},
			&tg.UpdateNewChannelMessage{Message: &tg.Message{ID: 79, PeerID: msg.PeerID}},
		}}
		return nil
	}))
	require.NoError(t, invoke(t.Context(), &tg.MessagesSendMessageRequest{Peer: &tg.InputPeerChannel{ChannelID: 10}}, &tg.UpdatesBox{}))
	for _, id := range []int{77, 78, 79} {
		msg.ID = id
		require.True(t, g.local(msg))
		require.True(t, g.local(msg))
	}
	msg.PeerID = &tg.PeerChannel{ChannelID: 11}
	require.False(t, g.local(msg))
	g.record(&tg.MessagesSendMessageRequest{Peer: &tg.InputPeerSelf{}}, &tg.UpdateShortSentMessage{ID: 80})
	require.True(t, g.local(&tg.Message{ID: 80, Date: msg.Date, PeerID: &tg.PeerUser{UserID: 10}}))
}

// The answer to a send can get lost after Telegram has stored the message.
// Its ID is unknown then, so it must not pass for a command of the owner.
func TestUnansweredWriteIsLocal(t *testing.T) {
	echo := func() *tg.Message {
		return &tg.Message{ID: 90, Date: int(time.Now().Unix() + 30), PeerID: &tg.PeerUser{UserID: 10}}
	}
	send := func(err error) *writeGuard {
		g := &writeGuard{}
		invoke := g.Handle(telegram.InvokeFunc(func(context.Context, bin.Encoder, bin.Decoder) error { return err }))
		require.ErrorIs(t, invoke(t.Context(), &tg.MessagesSendMessageRequest{Peer: &tg.InputPeerSelf{}}, &tg.UpdatesBox{}), err)
		return g
	}
	require.True(t, send(context.DeadlineExceeded).local(echo()))
	require.True(t, send(errors.New("connection closed")).local(echo()))
	require.False(t, send(tgerr.New(400, "MESSAGE_EMPTY")).local(echo()), "Telegram refused the message")
	require.False(t, send(nil).local(echo()))
}
