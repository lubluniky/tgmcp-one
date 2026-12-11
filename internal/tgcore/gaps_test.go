package tgcore

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/gotd/td/tgtest"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

// differenceScript answers the difference requests of the fake Telegram with
// what a test queued, and with "nothing new" otherwise.
type differenceScript struct {
	mu       sync.Mutex
	common   []tg.UpdatesDifferenceClass
	channels map[int64][]tg.UpdatesChannelDifferenceClass
	// asked counts the requests per channel.
	asked map[int64]int
}

func (s *differenceScript) askedFor(channelID int64) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked[channelID]
}

func (s *differenceScript) queue(diff tg.UpdatesDifferenceClass) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.common = append(s.common, diff)
}

func (s *differenceScript) queueChannel(channelID int64, diff tg.UpdatesChannelDifferenceClass) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.channels == nil {
		s.channels = map[int64][]tg.UpdatesChannelDifferenceClass{}
	}
	s.channels[channelID] = append(s.channels[channelID], diff)
}

// install replaces the difference handlers of the fake Telegram.
func (s *differenceScript) install(f *fakeTelegram) {
	d := f.cluster.Common()
	d.HandleFunc(tg.UpdatesGetDifferenceRequestTypeID, func(server *tgtest.Server, req *tgtest.Request) error {
		if f.seen("updates.getDifference", server, req) == nil {
			return server.SendErr(req, errUnauthorized)
		}
		s.mu.Lock()
		var diff tg.UpdatesDifferenceClass = &tg.UpdatesDifferenceEmpty{Date: int(time.Now().Unix()), Seq: 1}
		if len(s.common) > 0 {
			diff, s.common = s.common[0], s.common[1:]
		}
		s.mu.Unlock()
		return server.SendResult(req, diff)
	})
	d.HandleFunc(tg.UpdatesGetChannelDifferenceRequestTypeID, func(server *tgtest.Server, req *tgtest.Request) error {
		if f.seen("updates.getChannelDifference", server, req) == nil {
			return server.SendErr(req, errUnauthorized)
		}
		var r tg.UpdatesGetChannelDifferenceRequest
		if err := r.Decode(req.Buf); err != nil {
			return err
		}
		channel, ok := r.Channel.(*tg.InputChannel)
		if !ok {
			return server.SendErr(req, tgerr.New(400, "CHANNEL_INVALID"))
		}
		s.mu.Lock()
		if s.asked == nil {
			s.asked = map[int64]int{}
		}
		s.asked[channel.ChannelID]++
		var diff tg.UpdatesChannelDifferenceClass = &tg.UpdatesChannelDifferenceEmpty{Final: true, Pts: r.Pts}
		if queued := s.channels[channel.ChannelID]; len(queued) > 0 {
			diff, s.channels[channel.ChannelID] = queued[0], queued[1:]
		}
		s.mu.Unlock()
		return server.SendResult(req, diff)
	})
}

// feedEvents returns the kinds of the events in a feed and, to tell them
// apart, the ID of the message of each, or of the channel of a gap.
func feedEvents(f core.EventFeed) (kinds []core.EventKind, ids []int64) {
	events, _ := f.Since(0, 0)
	for _, e := range events {
		kinds = append(kinds, e.Kind)
		switch {
		case e.Kind == core.EventGap:
			ids = append(ids, e.ChannelID)
		case e.Message != nil:
			ids = append(ids, int64(e.Message.GetID()))
		default:
			ids = append(ids, 0)
		}
	}
	return kinds, ids
}

// A gap in the updates is normally filled: the updates manager fetches the
// difference and the missed events reach the feed late. Telegram can also
// answer that the difference is too long and give only the new state. What
// happened in between is then lost, and the feed must say so: its readers
// (get_updates, wait_for_messages) otherwise take it for complete.
func TestUnrecoveredUpdateGapsReachTheFeed(t *testing.T) {
	env := newTestEnv(t)
	script := &differenceScript{}
	script.install(env.tg)
	env.start()
	id := env.signIn("15550000001", testUser(1001, "15550000001"))
	acc, err := env.m.Account(id)
	require.NoError(t, err)
	a := acc.(*account)
	// The updates manager runs once it has asked for the difference since
	// the stored state.
	eventually(t, "the updates manager to run", func() bool {
		return a.current() != nil && env.tg.count("updates.getDifference") > 0
	})
	rt := a.current()
	ctx := testCtx(t)
	feed := acc.Events()
	now := int(time.Now().Unix())
	state := tg.UpdatesState{Pts: 2, Qts: 1, Date: now, Seq: 1}
	wait := func(what string, n int) {
		t.Helper()
		eventually(t, what, func() bool {
			_, latest := feed.Since(0, 0)
			return latest >= uint64(n)
		})
	}
	// tooLong is how Telegram announces that updates were not sent.
	tooLong := func() { require.NoError(t, rt.handleUpdates(ctx, &tg.UpdatesTooLong{})) }
	channel := func(id int64) *tg.Channel {
		return &tg.Channel{ID: id, AccessHash: id * 3, Title: "Channel", Photo: &tg.ChatPhotoEmpty{}}
	}
	// channelTooLong is the same for one channel, which the account follows
	// since pts 5.
	channelTooLong := func(id int64) {
		require.NoError(t, (&stateStore{kv: rt.store.kv}).SetChannelPts(ctx, 1001, id, 5))
		require.NoError(t, rt.handleUpdates(ctx, &tg.Updates{
			Updates: []tg.UpdateClass{&tg.UpdateChannelTooLong{ChannelID: id}},
			Chats:   []tg.ChatClass{channel(id)},
			Date:    now,
		}))
	}

	// A gap that the difference fills is not reported: the message is there.
	script.queue(&tg.UpdatesDifference{
		NewMessages: []tg.MessageClass{&tg.Message{ID: 10, PeerID: &tg.PeerUser{UserID: 777}, Message: "late", Date: now}},
		Users:       []tg.UserClass{&tg.User{ID: 777, AccessHash: 4242, FirstName: "Friend"}},
		State:       state,
	})
	tooLong()
	wait("the missed message", 1)

	// The difference is too long: the updates of private chats and basic
	// groups up to pts 50 are gone.
	script.queue(&tg.UpdatesDifferenceTooLong{Pts: 50})
	tooLong()
	wait("the gap of the common updates", 2)

	// The same for channels, which have their own sequence of updates: one
	// whose difference arrives, ...
	script.queueChannel(556, &tg.UpdatesChannelDifference{
		Final:       true,
		Pts:         7,
		NewMessages: []tg.MessageClass{&tg.Message{ID: 20, PeerID: &tg.PeerChannel{ChannelID: 556}, Message: "post", Date: now}},
		Chats:       []tg.ChatClass{channel(556)},
	})
	channelTooLong(556)
	wait("the missed post", 3)

	// ... one where Telegram answers "too long" although the channel is still
	// at pts 5, which loses nothing, ...
	tooLongAt := func(id int64, pts, top int) *tg.UpdatesChannelDifferenceTooLong {
		dialog := &tg.Dialog{Peer: &tg.PeerChannel{ChannelID: id}, TopMessage: top}
		dialog.SetPts(pts)
		return &tg.UpdatesChannelDifferenceTooLong{
			Final:    true,
			Dialog:   dialog,
			Messages: []tg.MessageClass{&tg.Message{ID: top, PeerID: &tg.PeerChannel{ChannelID: id}, Message: "newest", Date: now}},
			Chats:    []tg.ChatClass{channel(id)},
		}
	}
	script.queueChannel(557, tooLongAt(557, 5, 76))
	channelTooLong(557)
	eventually(t, "the answer for the channel without news", func() bool { return script.askedFor(557) >= 2 })

	// ... and one where Telegram gives the current state of the channel and
	// its newest message only. That message may have been delivered before:
	// it is not an event.
	script.queueChannel(555, tooLongAt(555, 100, 77))
	channelTooLong(555)
	wait("the gap of the channel", 4)

	// Give a wrong extra event the time to show up.
	time.Sleep(300 * time.Millisecond)
	kinds, ids := feedEvents(feed)
	require.Equal(t, []core.EventKind{core.EventNewMessage, core.EventGap, core.EventNewMessage, core.EventGap}, kinds)
	require.Equal(t, []int64{10, 0, 20, 555}, ids, "the common gap names no chat, the gap of a channel its channel")

	events, _ := feed.Since(0, 0)
	for _, e := range events {
		if e.Kind == core.EventGap {
			require.WithinDuration(t, time.Now(), e.Time, time.Minute, "a gap is dated when it is noticed")
			require.Nil(t, e.Message)
		}
	}

	// The manager goes on after the gaps: the next update arrives.
	env.tg.push(1001, &tg.UpdateNewMessage{
		Message: &tg.Message{ID: 11, PeerID: &tg.PeerUser{UserID: 777}, Message: "next", Date: now},
		Pts:     51, PtsCount: 1,
	})
	wait("the message after the gap", 5)
	kinds, ids = feedEvents(feed)
	require.Equal(t, core.EventNewMessage, kinds[4])
	require.Equal(t, int64(11), ids[4])
}

// The updates manager reports every "too long" answer for a channel. Only
// those after which updates are missing are events of the feed.
func TestChannelGapEvents(t *testing.T) {
	acc := &account{feed: newFeed(16)}
	rt := &runtime{acc: acc}

	// The channel had nothing new: the manager stepped from pts 5 to 6.
	rt.onChannelGap(updates.ChannelGap{ChannelID: 1, LocalPts: 5, RemotePts: 6})
	_, latest := acc.feed.Since(0, 0)
	require.Zero(t, latest)

	// The channel is at pts 200, or Telegram did not say where it is.
	rt.onChannelGap(updates.ChannelGap{ChannelID: 2, LocalPts: 5, RemotePts: 200})
	rt.onChannelGap(updates.ChannelGap{ChannelID: 3, LocalPts: 5})
	kinds, ids := feedEvents(acc.feed)
	require.Equal(t, []core.EventKind{core.EventGap, core.EventGap}, kinds)
	require.Equal(t, []int64{2, 3}, ids)
}

// An event carries the time it happened, which is not when it arrives: what
// the account missed while it was offline is delivered after it reconnects.
// The order of the feed stays the order of arrival.
func TestEventsCarryTheTimeOfTheMessage(t *testing.T) {
	acc := &account{feed: newFeed(16)}
	rt := &runtime{acc: acc, log: discardLog()}
	d := tg.NewUpdateDispatcher()
	rt.registerEvents(d)

	const sent, edited = 1700000000, 1700003600
	require.NoError(t, d.Handle(context.Background(), &tg.Updates{
		Updates: []tg.UpdateClass{
			&tg.UpdateNewMessage{Message: &tg.Message{ID: 1, Date: sent + 60}},
			// Sent before the first one, delivered after it.
			&tg.UpdateNewChannelMessage{Message: &tg.Message{ID: 2, Date: sent}},
			&tg.UpdateNewMessage{Message: &tg.MessageService{ID: 3, Date: sent + 1}},
			&tg.UpdateEditMessage{Message: &tg.Message{ID: 1, Date: sent + 60, EditDate: edited}},
			&tg.UpdateEditChannelMessage{Message: &tg.Message{ID: 2, Date: sent, EditDate: edited + 1, EditHide: true}},
			// Telegram gives no time for these.
			&tg.UpdateEditMessage{Message: &tg.Message{ID: 4, Date: sent}},
			&tg.UpdateEditMessage{Message: &tg.MessageService{ID: 5, Date: sent}},
			&tg.UpdateNewMessage{Message: &tg.MessageEmpty{ID: 6}},
			&tg.UpdateDeleteMessages{Messages: []int{1}},
			&tg.UpdateDeleteChannelMessages{ChannelID: 555, Messages: []int{2}},
		},
	}))
	rt.onChannelGap(updates.ChannelGap{ChannelID: 555, LocalPts: 5, RemotePts: 500})

	events, latest := acc.feed.Since(0, 0)
	require.Equal(t, uint64(11), latest)
	at := func(unix int64) time.Time { return time.Unix(unix, 0) }
	for i, want := range []time.Time{at(sent + 60), at(sent), at(sent + 1), at(edited), at(edited + 1)} {
		require.True(t, events[i].Time.Equal(want), "event %d: %v, want %v", i, events[i].Time, want)
	}
	for i, e := range events[5:] {
		require.WithinDuration(t, time.Now(), e.Time, time.Minute, "event %d has the time of arrival", i+5)
	}
	// The feed is in the order of arrival and its cursors go by Seq, whatever
	// the times say.
	for i, e := range events {
		require.Equal(t, uint64(i+1), e.Seq)
	}
	require.True(t, events[1].Time.Before(events[0].Time))
	after, _ := acc.feed.Since(1, 0)
	require.Len(t, after, 10)
	require.Equal(t, 2, after[0].Message.GetID())
	require.Equal(t, core.EventGap, events[10].Kind)
	require.Equal(t, int64(555), events[10].ChannelID)
}
