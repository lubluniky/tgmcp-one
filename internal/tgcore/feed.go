package tgcore

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

// feedSize is how many recent events an account keeps.
const feedSize = 1000

// errFeedClosed is returned by Wait when the account was removed or the
// manager was closed.
var errFeedClosed = errors.New("account stopped")

// feed is a bounded ring buffer of recent events implementing core.EventFeed.
// It belongs to the account, not to a client generation, so sequence numbers
// keep growing across reconnects and reloads.
type feed struct {
	mu     sync.Mutex
	buf    []core.Event // ring of cap(buf) slots
	start  int          // index of the oldest event
	n      int          // number of events held
	seq    uint64       // Seq of the newest event
	wake   chan struct{}
	closed bool
}

var _ core.EventFeed = (*feed)(nil)

func newFeed(size int) *feed {
	return &feed{buf: make([]core.Event, size), wake: make(chan struct{})}
}

// push appends an event, assigning its Seq. An event without a Time gets the
// current one: that is for the events Telegram does not date, see
// core.Event.Time.
func (f *feed) push(e core.Event) uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return f.seq
	}
	f.seq++
	e.Seq = f.seq
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	size := len(f.buf)
	if f.n < size {
		f.buf[(f.start+f.n)%size] = e
		f.n++
	} else {
		f.buf[f.start] = e
		f.start = (f.start + 1) % size
	}
	close(f.wake)
	f.wake = make(chan struct{})
	return e.Seq
}

// close wakes all waiters; later Wait calls fail at once.
func (f *feed) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	f.closed = true
	close(f.wake)
}

// Since implements core.EventFeed.
func (f *feed) Since(after uint64, limit int) ([]core.Event, uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.n == 0 || after >= f.seq {
		return nil, f.seq
	}
	oldest := f.seq - uint64(f.n) + 1
	from := max(after+1, oldest)
	count := int(f.seq - from + 1)
	if limit > 0 && count > limit {
		count = limit
	}
	out := make([]core.Event, count)
	offset := int(from - oldest)
	for i := range out {
		out[i] = f.buf[(f.start+offset+i)%len(f.buf)]
	}
	return out, f.seq
}

// Wait implements core.EventFeed.
func (f *feed) Wait(ctx context.Context, after uint64) (uint64, error) {
	for {
		f.mu.Lock()
		seq, wake, closed := f.seq, f.wake, f.closed
		f.mu.Unlock()
		if seq > after {
			return seq, nil
		}
		if closed {
			return seq, errFeedClosed
		}
		select {
		case <-ctx.Done():
			return seq, ctx.Err()
		case <-wake:
		}
	}
}
