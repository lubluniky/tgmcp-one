package tgcore

import (
	"context"
	"sync"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// Private chats and basic groups share the account's ID space. Each channel
// has its own. A negative namespace covers an unknown destination.
type messageKey struct {
	channel int64
	id      int
}

func keyFor(m *tg.Message) messageKey {
	k := messageKey{id: m.ID}
	if ch, ok := m.PeerID.(*tg.PeerChannel); ok {
		k.channel = ch.ChannelID
	}
	return k
}

type writeGuard struct {
	mu      sync.Mutex
	active  int
	through int64
	recent  map[messageKey]time.Time
	sweep   time.Time
}

// Retain IDs on the monotonic clock, independently of Telegram timestamps.
func (g *writeGuard) remember(k messageKey) {
	if k.id <= 0 {
		return
	}
	now := time.Now()
	if g.recent == nil {
		g.recent = make(map[messageKey]time.Time)
	}
	if !now.Before(g.sweep) {
		for old, until := range g.recent {
			if now.After(until) {
				delete(g.recent, old)
			}
		}
		g.sweep = now.Add(time.Minute)
	}
	g.recent[k] = now.Add(10 * time.Minute)
}

func (g *writeGuard) record(in bin.Encoder, result tg.UpdatesClass) {
	var dest tg.InputPeerClass
	switch v := in.(type) {
	case interface{ GetToPeer() tg.InputPeerClass }:
		dest = v.GetToPeer()
	case interface{ GetPeer() tg.InputPeerClass }:
		dest = v.GetPeer()
	}
	var channel int64
	switch p := dest.(type) {
	case *tg.InputPeerChannel:
		channel = p.ChannelID
	case *tg.InputPeerChannelFromMessage:
		channel = p.ChannelID
	case *tg.InputPeerUser, *tg.InputPeerUserFromMessage, *tg.InputPeerSelf, *tg.InputPeerChat:
	default:
		channel = -1
	}
	var updates []tg.UpdateClass
	switch v := result.(type) {
	case *tg.UpdateShortSentMessage:
		g.remember(messageKey{channel, v.ID})
	case *tg.UpdateShortMessage:
		g.remember(messageKey{0, v.ID})
	case *tg.UpdateShortChatMessage:
		g.remember(messageKey{0, v.ID})
	case *tg.UpdateShort:
		updates = []tg.UpdateClass{v.Update}
	case *tg.Updates:
		updates = v.Updates
	case *tg.UpdatesCombined:
		updates = v.Updates
	}
	for _, u := range updates {
		switch v := u.(type) {
		case *tg.UpdateMessageID:
			g.remember(messageKey{channel, v.ID})
		case interface{ GetMessage() tg.MessageClass }:
			if msg, ok := v.GetMessage().(*tg.Message); ok {
				g.remember(keyFor(msg))
			}
		}
	}
}

// How long after a write a new message still counts as written by this daemon,
// in seconds. When the answer of Telegram got lost nobody knows the ID of the
// message, and the clocks may differ: then no message is taken for one that
// the owner wrote for as long as a command stays valid.
const (
	writeMargin      = 5
	unansweredMargin = 65
)

func (g *writeGuard) Handle(next tg.Invoker) telegram.InvokeFunc {
	return func(ctx context.Context, in bin.Encoder, out bin.Decoder) (err error) {
		box, updates := out.(*tg.UpdatesBox)
		_, editing := in.(*tg.MessagesEditMessageRequest)
		if !updates || editing {
			return next.Invoke(ctx, in, out)
		}
		g.mu.Lock()
		g.active++
		g.mu.Unlock()
		defer func() {
			margin := int64(writeMargin)
			if _, answered := tgerr.As(err); err != nil && !answered {
				margin = unansweredMargin
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			g.record(in, box.Updates)
			g.through = max(g.through, time.Now().Unix()+margin)
			g.active--
		}()
		return next.Invoke(ctx, in, out)
	}
}
func (g *writeGuard) local(msg tg.MessageClass) bool {
	m, ok := msg.(*tg.Message)
	if !ok {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	k := keyFor(m)
	if g.active > 0 || int64(m.Date) <= g.through {
		if m.Out || g.active > 0 {
			g.remember(k)
		}
		return true
	}
	_, exact := g.recent[k]
	_, unknown := g.recent[messageKey{-1, m.ID}]
	return exact || unknown
}
