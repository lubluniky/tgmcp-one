package chathooks

import (
	"context"
	"sync"
	"time"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

const (
	// eventBatch is how many events a watcher reads at a time.
	eventBatch = 256
	// resyncInterval is how often the set of accounts is re-read in case a
	// notification about it was lost.
	resyncInterval = time.Minute
)

// watchAccounts keeps one watcher per account, following accounts that are
// added, removed or replaced, until ctx is done.
func (s *Service) watchAccounts(ctx context.Context) {
	type watcher struct {
		acc  core.Account
		stop context.CancelFunc
		done chan struct{}
	}
	watchers := map[string]*watcher{}
	var wg sync.WaitGroup
	defer wg.Wait()

	resync := func() {
		current := map[string]bool{}
		for _, info := range s.manager.Accounts() {
			acc, err := s.manager.Account(info.ID)
			if err != nil || acc.ID() != info.ID {
				continue
			}
			current[info.ID] = true
			if w := watchers[info.ID]; w != nil {
				select {
				case <-w.done:
					// The feed of the account ended: it was removed, and this
					// is a new account with its ID, or the fake of a test.
				default:
					if w.acc == acc {
						continue
					}
					w.stop()
				}
			}
			watchCtx, stop := context.WithCancel(ctx)
			w := &watcher{acc: acc, stop: stop, done: make(chan struct{})}
			watchers[info.ID] = w
			wg.Go(func() {
				defer close(w.done)
				s.watch(watchCtx, acc)
			})
		}
		for id, w := range watchers {
			if !current[id] {
				w.stop()
				delete(watchers, id)
			}
		}
	}

	notes, unsubscribe := s.manager.Subscribe()
	defer unsubscribe()
	ticker := time.NewTicker(resyncInterval)
	defer ticker.Stop()
	for {
		resync()
		select {
		case <-ctx.Done():
			for _, w := range watchers {
				w.stop()
			}
			return
		case _, ok := <-notes:
			if !ok {
				notes = nil
			}
		case <-ticker.C:
		}
	}
}

// watch reads the event feed of an account from its beginning and fires the
// hooks, until ctx is done or the account stops.
func (s *Service) watch(ctx context.Context, acc core.Account) {
	feed := acc.Events()
	var after uint64
	for {
		events, latest := feed.Since(after, eventBatch)
		if len(events) > 0 && events[0].Seq > after+1 {
			// The feed keeps only so many events, and dropped some that were
			// not read yet.
			s.fireAll(acc)
		}
		for _, e := range events {
			after = e.Seq
			s.fire(acc, e)
		}
		if len(events) > 0 && after < latest {
			continue
		}
		if _, err := feed.Wait(ctx, after); err != nil {
			return
		}
	}
}
