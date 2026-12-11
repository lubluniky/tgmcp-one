package daemon

import (
	"context"
	"sync"
	"time"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/core/coretest"
)

// fakeScanDelay is how long a QR code of the fake login stays on screen
// before it is "scanned".
const fakeScanDelay = 3 * time.Second

// fakeManager is the Telegram layer of the offline development mode
// (TGMCP_FAKE=1): in-memory accounts that never talk to Telegram. It comes
// with two demo accounts, and its QR logins complete by themselves.
type fakeManager struct {
	*coretest.Manager
	scanDelay time.Duration

	stop context.CancelFunc
	done sync.WaitGroup
}

func newFakeManager() *fakeManager {
	m := &fakeManager{Manager: coretest.NewManager(), scanDelay: fakeScanDelay}
	m.AddAccount(core.AccountInfo{
		Label:     "personal",
		UserID:    501,
		FirstName: "Demo",
		LastName:  "Personal",
		Username:  "demo_personal",
		Phone:     "15550000501",
	}, nil)
	m.AddAccount(core.AccountInfo{
		Label:     "work",
		UserID:    502,
		FirstName: "Demo",
		LastName:  "Work",
		Username:  "demo_work",
		Phone:     "15550000502",
		Premium:   true,
		ReadOnly:  true,
	}, nil)
	return m
}

// Start begins watching for QR logins.
func (m *fakeManager) Start(ctx context.Context) error {
	if err := m.Manager.Start(ctx); err != nil {
		return err
	}
	events, unsubscribe := m.Subscribe()
	watchCtx, stop := context.WithCancel(context.Background())
	m.stop = stop
	m.done.Go(func() {
		defer unsubscribe()
		m.watchLogins(watchCtx, events)
	})
	return nil
}

// Close stops the watcher.
func (m *fakeManager) Close() error {
	if m.stop != nil {
		m.stop()
		m.done.Wait()
	}
	return m.Manager.Close()
}

// watchLogins "scans" the QR code of every login a few seconds after it is
// shown, as a phone would.
func (m *fakeManager) watchLogins(ctx context.Context, events <-chan core.Notification) {
	var mu sync.Mutex
	scheduled := map[string]bool{}
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			if ev.Kind != core.NotifyLogin {
				continue
			}
			status, err := m.LoginStatus(ev.AccountID)
			if err != nil || status.Step != core.LoginStepQR {
				continue
			}
			mu.Lock()
			pending := scheduled[ev.AccountID]
			scheduled[ev.AccountID] = true
			mu.Unlock()
			if pending {
				continue
			}
			m.done.Go(func() {
				select {
				case <-ctx.Done():
					return
				case <-time.After(m.scanDelay):
				}
				mu.Lock()
				delete(scheduled, ev.AccountID)
				mu.Unlock()
				// The login may have been canceled or completed otherwise.
				_ = m.ScanQR(ev.AccountID)
			})
		}
	}
}
