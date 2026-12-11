package tgcore

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

func seqs(events []core.Event) []uint64 {
	out := make([]uint64, len(events))
	for i, e := range events {
		out[i] = e.Seq
	}
	return out
}

func TestFeedSince(t *testing.T) {
	f := newFeed(4)
	events, latest := f.Since(0, 0)
	require.Empty(t, events)
	require.Zero(t, latest)

	for i := 1; i <= 3; i++ {
		require.Equal(t, uint64(i), f.push(core.Event{Kind: core.EventNewMessage, DeletedIDs: []int{i}}))
	}
	events, latest = f.Since(0, 0)
	require.Equal(t, []uint64{1, 2, 3}, seqs(events))
	require.Equal(t, uint64(3), latest)
	require.False(t, events[0].Time.IsZero(), "the time is filled in")
	require.Equal(t, []int{1}, events[0].DeletedIDs)

	events, _ = f.Since(1, 0)
	require.Equal(t, []uint64{2, 3}, seqs(events))
	events, _ = f.Since(0, 2)
	require.Equal(t, []uint64{1, 2}, seqs(events), "the limit keeps the oldest")
	events, latest = f.Since(3, 0)
	require.Empty(t, events)
	require.Equal(t, uint64(3), latest)
	events, _ = f.Since(100, 0)
	require.Empty(t, events)
}

func TestFeedIsBounded(t *testing.T) {
	f := newFeed(4)
	for i := 1; i <= 10; i++ {
		f.push(core.Event{DeletedIDs: []int{i}})
	}
	events, latest := f.Since(0, 0)
	require.Equal(t, []uint64{7, 8, 9, 10}, seqs(events), "older events are lost")
	require.Equal(t, uint64(10), latest)
	for _, e := range events {
		require.Equal(t, []int{int(e.Seq)}, e.DeletedIDs, "the ring keeps events in order")
	}
	events, _ = f.Since(8, 1)
	require.Equal(t, []uint64{9}, seqs(events))
	events, _ = f.Since(2, 0)
	require.Equal(t, []uint64{7, 8, 9, 10}, seqs(events), "a position older than the buffer reads everything left")
}

func TestFeedWait(t *testing.T) {
	f := newFeed(8)
	f.push(core.Event{})

	latest, err := f.Wait(context.Background(), 0)
	require.NoError(t, err)
	require.Equal(t, uint64(1), latest, "an existing event returns at once")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	latest, err = f.Wait(ctx, 1)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, uint64(1), latest)

	var wg sync.WaitGroup
	results := make([]uint64, 3)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			latest, err := f.Wait(context.Background(), 1)
			if err == nil {
				results[i] = latest
			}
		}()
	}
	time.Sleep(10 * time.Millisecond)
	f.push(core.Event{})
	wg.Wait()
	require.Equal(t, []uint64{2, 2, 2}, results, "every waiter is woken")
}

func TestFeedClose(t *testing.T) {
	f := newFeed(8)
	f.push(core.Event{})
	done := make(chan error, 1)
	go func() {
		_, err := f.Wait(context.Background(), 1)
		done <- err
	}()
	time.Sleep(10 * time.Millisecond)
	f.close()
	f.close()
	select {
	case err := <-done:
		require.ErrorIs(t, err, errFeedClosed)
	case <-time.After(time.Second):
		t.Fatal("Wait did not return when the account stopped")
	}

	latest, err := f.Wait(context.Background(), 0)
	require.NoError(t, err, "buffered events are still readable")
	require.Equal(t, uint64(1), latest)
	_, err = f.Wait(context.Background(), 1)
	require.ErrorIs(t, err, errFeedClosed)
	require.Equal(t, uint64(1), f.push(core.Event{}), "a stopped feed takes no events")
}
