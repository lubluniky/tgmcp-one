// Package tgcore is the Telegram layer: it implements core.Manager and
// core.Account on top of github.com/gotd/td.
//
// Every account has one gotd client. A gotd client is single-use, so each
// (re)start builds a new "runtime" (client, peer manager, updates manager,
// flood waiter) while the account object, its event feed and its database
// stay. See runtime.go, account.go and login.go.
package tgcore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/telegram"

	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/store"
)

const (
	// loginIdleTimeout cancels a login that sees no activity.
	loginIdleTimeout = 10 * time.Minute
	// loginRetention is how long the status of a finished login stays
	// readable through LoginStatus.
	loginRetention = 10 * time.Minute
	// connectTimeout bounds the wait for the connection in LoginBegin.
	connectTimeout = 30 * time.Second
	// logoutTimeout bounds the best-effort auth.logOut.
	logoutTimeout = 5 * time.Second
	// removeLogoutTimeout bounds the attempt to connect and log out when an
	// account is removed that has no ready client.
	removeLogoutTimeout = 10 * time.Second
	// closeTimeout bounds the wait for goroutines in Close.
	closeTimeout = 15 * time.Second
	// subscriberBuffer is how many notifications a slow subscriber may
	// fall behind before it starts losing them.
	subscriberBuffer = 64
)

// Options configure the Manager.
type Options struct {
	// Store holds settings (API credentials, proxy) and account records.
	Store *store.Store
	// Paths locates sessions, peer databases and downloads.
	Paths config.Paths
	// Logger is the structured logger. Nil discards logs.
	Logger *slog.Logger
	// Version is the tgmcp version, reported to Telegram as the app version.
	Version string
}

// Manager implements core.Manager.
type Manager struct {
	store   *store.Store
	paths   config.Paths
	log     *slog.Logger
	version string

	// baseCtx is the parent of every client; Close cancels it.
	baseCtx context.Context
	cancel  context.CancelFunc

	// mu guards the fields below. It is never held while waiting for a
	// client or doing I/O.
	mu       sync.Mutex
	started  bool
	closed   bool
	accounts map[string]*account
	logins   map[string]*login
	subs     map[int]*subscriber
	nextSub  int
	// wg counts the goroutines of the manager. Guarded by mu for Add, so
	// that it never races with the Wait in Close.
	wg sync.WaitGroup

	// finishMu serializes the completion of logins: checking that the
	// Telegram user is not connected yet and storing the account.
	finishMu sync.Mutex

	// Timeouts, variables for tests.
	loginIdle           time.Duration
	connectTimeout      time.Duration
	stopTimeout         time.Duration
	closeTimeout        time.Duration
	removeLogoutTimeout time.Duration
	// transportHook replaces buildTransport in tests.
	transportHook func(netConfig) (transport, error)
	// loginHook, if set, is called at the named points of a login: tests use
	// it to make another call arrive exactly there.
	loginHook func(point string)
}

var _ core.Manager = (*Manager)(nil)

type subscriber struct {
	ch   chan core.Notification
	once sync.Once
}

// New creates the account manager. It does not connect: call Start.
//
// FROZEN SIGNATURE: the daemon wires the application through this function.
func New(opts Options) (core.Manager, error) {
	return newManager(opts)
}

func newManager(opts Options) (*Manager, error) {
	if opts.Store == nil {
		return nil, errors.New("tgcore: store is required")
	}
	if opts.Paths.Home == "" {
		return nil, errors.New("tgcore: data directory is required")
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		store:               opts.Store,
		paths:               opts.Paths,
		log:                 log.With("component", "tgcore"),
		version:             opts.Version,
		baseCtx:             ctx,
		cancel:              cancel,
		accounts:            map[string]*account{},
		logins:              map[string]*login{},
		subs:                map[int]*subscriber{},
		loginIdle:           loginIdleTimeout,
		connectTimeout:      connectTimeout,
		stopTimeout:         stopTimeout,
		closeTimeout:        closeTimeout,
		removeLogoutTimeout: removeLogoutTimeout,
	}, nil
}

// netConfig returns the settings clients are built with and whether the API
// credentials are configured.
func (m *Manager) netConfig() (netConfig, bool) {
	apiID, apiHash, ok, _ := m.store.Credentials()
	set := m.store.Settings()
	return netConfig{apiID: apiID, apiHash: apiHash, proxy: set.Proxy, testDC: set.TestDC}, ok
}

func (m *Manager) transportFor(cfg netConfig) (transport, error) {
	if m.transportHook != nil {
		return m.transportHook(cfg)
	}
	return buildTransport(cfg)
}

// track registers a goroutine of the manager. It reports false after Close;
// otherwise the caller must call m.wg.Done.
func (m *Manager) track() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return false
	}
	m.wg.Add(1)
	return true
}

// Start implements core.Manager.
func (m *Manager) Start(context.Context) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("tgcore: manager is closed")
	}
	if m.started {
		m.mu.Unlock()
		return errors.New("tgcore: manager is already started")
	}
	m.started = true
	records := m.store.Accounts()
	accounts := make([]*account, 0, len(records))
	for _, rec := range records {
		acc := newAccount(m, rec, false)
		m.accounts[rec.ID] = acc
		accounts = append(accounts, acc)
	}
	m.mu.Unlock()

	if err := removeStaleAccountDirs(m.paths, records, m.log); err != nil {
		m.log.Warn("clean up account directories", "error", err)
	}
	for _, acc := range accounts {
		acc.life.Lock()
		if _, err := acc.startLocked(false); err != nil && !errors.Is(err, core.ErrNoCredentials) {
			acc.log.Warn("start client", "error", err)
		}
		acc.life.Unlock()
	}
	return nil
}

// pendingMarkerName is the file that marks an account directory as the data
// of a login in progress, i.e. of an account that is not stored yet.
const pendingMarkerName = ".pending"

// pendingMarker returns the path of the marker in an account directory.
func pendingMarker(accountDir string) string {
	return filepath.Join(accountDir, pendingMarkerName)
}

// removeStaleAccountDirs deletes the directories of logins that were abandoned
// when the daemon stopped: account directories that have no record in the
// store AND carry the pending marker.
//
// A directory without a record and without the marker is the session of an
// account that was signed in: its record is missing because the state file was
// lost, emptied or restored from an older copy. A session cannot be recreated
// without a new login, so such a directory is never deleted — it is reported
// and left for the owner to restore or remove.
func removeStaleAccountDirs(paths config.Paths, records []store.AccountRecord, log *slog.Logger) error {
	known := make(map[string]bool, len(records))
	for _, rec := range records {
		known[rec.ID] = true
	}
	entries, err := os.ReadDir(paths.AccountsDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		name := entry.Name()
		// Only directories this package could have created are touched.
		if !entry.IsDir() || !config.ValidAccountID(name) || known[name] {
			continue
		}
		dir := paths.AccountDir(name)
		if _, err := os.Lstat(pendingMarker(dir)); err != nil {
			log.Warn("account data without an account record was found and left untouched: "+
				"it may be the session of an account whose record was lost; delete the directory if it is not needed",
				"directory", dir)
			continue
		}
		log.Info("removing data of an abandoned login", "account", name)
		if err := os.RemoveAll(dir); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Close implements core.Manager.
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	accounts := make([]*account, 0, len(m.accounts))
	for _, acc := range m.accounts {
		accounts = append(accounts, acc)
	}
	logins := make([]*login, 0, len(m.logins))
	for _, l := range m.logins {
		logins = append(logins, l)
	}
	m.logins = map[string]*login{}
	m.mu.Unlock()

	// Stop every client at once, then wait for each.
	m.cancel()
	for _, l := range logins {
		l.end(codeCanceled, msgShutDown)
	}
	var stopping sync.WaitGroup
	for _, acc := range accounts {
		stopping.Add(1)
		go func() {
			defer stopping.Done()
			acc.shutdown(false)
		}()
	}
	stopping.Wait()

	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(m.closeTimeout)
	defer timer.Stop()
	var err error
	select {
	case <-done:
	case <-timer.C:
		err = errors.New("tgcore: some goroutines did not stop in time")
	}

	m.mu.Lock()
	subs := m.subs
	m.subs = map[int]*subscriber{}
	m.mu.Unlock()
	for _, sub := range subs {
		sub.close()
	}
	return err
}

// Reload implements core.Manager.
func (m *Manager) Reload(context.Context) error {
	m.mu.Lock()
	if m.closed || !m.started {
		m.mu.Unlock()
		return nil
	}
	accounts := make([]*account, 0, len(m.accounts))
	for _, acc := range m.accounts {
		accounts = append(accounts, acc)
	}
	logins := make([]*login, 0, len(m.logins))
	for _, l := range m.logins {
		logins = append(logins, l)
	}
	m.mu.Unlock()

	// A login in progress runs on a client with the old settings.
	for _, l := range logins {
		l.end(codeCanceled, "The settings were changed. Start the login again.")
	}

	var (
		restarting sync.WaitGroup
		errMu      sync.Mutex
		firstErr   error
	)
	for _, acc := range accounts {
		if acc.isPending() {
			continue
		}
		restarting.Add(1)
		go func() {
			defer restarting.Done()
			acc.life.Lock()
			defer acc.life.Unlock()
			// If the client does not stop in time, startLocked refuses to start
			// another one beside it and the account starts with the new
			// settings by itself, as soon as that client has exited.
			acc.stopLocked()
			_, err := acc.startLocked(false)
			if err == nil || errors.Is(err, core.ErrNoCredentials) || errors.Is(err, errSessionDamaged) ||
				errors.Is(err, errSessionUnreadable) || errors.Is(err, errSessionOtherServers) ||
				errors.Is(err, core.ErrAccountNotFound) || errors.Is(err, errStillStopping) {
				return
			}
			errMu.Lock()
			if firstErr == nil {
				firstErr = err
			}
			errMu.Unlock()
		}()
	}
	restarting.Wait()

	if firstErr == nil {
		// Report invalid settings even when there is no account yet.
		if cfg, ok := m.netConfig(); ok {
			if _, err := m.transportFor(cfg); err != nil {
				firstErr = fmt.Errorf("proxy setting: %w", err)
			}
		}
	}
	return firstErr
}

// storedAccounts returns the stored accounts ordered by creation time.
func (m *Manager) storedAccounts() []*account {
	records := m.store.Accounts()
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*account, 0, len(records))
	for _, rec := range records {
		if acc := m.accounts[rec.ID]; acc != nil && !acc.isPending() {
			out = append(out, acc)
		}
	}
	return out
}

// Accounts implements core.Manager.
func (m *Manager) Accounts() []core.AccountInfo {
	accounts := m.storedAccounts()
	out := make([]core.AccountInfo, 0, len(accounts))
	for _, acc := range accounts {
		out = append(out, acc.Info())
	}
	return out
}

// Account implements core.Manager.
func (m *Manager) Account(ref string) (core.Account, error) {
	accounts := m.storedAccounts()
	infos := make([]core.AccountInfo, 0, len(accounts))
	for _, acc := range accounts {
		infos = append(infos, acc.Info())
	}
	idx, err := matchAccount(infos, ref)
	if err != nil {
		return nil, err
	}
	return accounts[idx], nil
}

// matchAccount resolves an account reference against the accounts (ordered
// by creation time) and returns the index of the match.
//
// An empty reference selects the default account. Otherwise the reference is
// compared, case-insensitively, with the ID, the label, the username (with
// or without "@"), the phone number (with or without "+") and the Telegram
// user ID. "@" restricts the match to usernames and "+" to phone numbers.
func matchAccount(accounts []core.AccountInfo, ref string) (int, error) {
	if len(accounts) == 0 {
		return 0, core.ErrNoAccounts
	}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		for i, a := range accounts {
			if a.IsDefault {
				return i, nil
			}
		}
		if len(accounts) == 1 {
			return 0, nil
		}
		return 0, fmt.Errorf("%w: several accounts are connected and none is the default, name the account",
			core.ErrAmbiguousAccount)
	}

	want := strings.ToLower(ref)
	var keys func(a core.AccountInfo) []string
	switch {
	case strings.HasPrefix(want, "@"):
		want = want[1:]
		keys = func(a core.AccountInfo) []string { return []string{a.Username} }
	case strings.HasPrefix(want, "+"):
		want = normalizePhone(want)
		keys = func(a core.AccountInfo) []string { return []string{a.Phone} }
	default:
		keys = func(a core.AccountInfo) []string {
			userID := ""
			if a.UserID != 0 {
				userID = strconv.FormatInt(a.UserID, 10)
			}
			return []string{a.Label, a.Username, a.Phone, userID}
		}
		// The ID is unique, so it wins over e.g. a label equal to it.
		for i, a := range accounts {
			if strings.ToLower(a.ID) == want {
				return i, nil
			}
		}
	}
	found := -1
	for i, a := range accounts {
		for _, key := range keys(a) {
			if key == "" || strings.ToLower(strings.TrimPrefix(key, "+")) != want {
				continue
			}
			if found >= 0 {
				return 0, fmt.Errorf("%w: %q matches several accounts, use the account ID", core.ErrAmbiguousAccount, ref)
			}
			found = i
			break
		}
	}
	if found < 0 {
		return 0, fmt.Errorf("%w: %q", core.ErrAccountNotFound, ref)
	}
	return found, nil
}

// stored returns the stored account with the ID.
func (m *Manager) stored(id string) (*account, error) {
	m.mu.Lock()
	acc := m.accounts[id]
	m.mu.Unlock()
	if acc == nil || acc.isPending() {
		return nil, fmt.Errorf("%w: %q", core.ErrAccountNotFound, id)
	}
	return acc, nil
}

// SetDefault implements core.Manager.
func (m *Manager) SetDefault(id string) error {
	if _, err := m.stored(id); err != nil {
		return err
	}
	previous := m.store.DefaultAccount()
	if err := m.store.SetDefaultAccount(id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: %q", core.ErrAccountNotFound, id)
		}
		return err
	}
	if previous != "" && previous != id {
		m.notify(core.NotifyAccount, previous)
	}
	m.notify(core.NotifyAccount, id)
	return nil
}

// UpdateAccount implements core.Manager.
func (m *Manager) UpdateAccount(id string, patch core.AccountPatch) (core.AccountInfo, error) {
	acc, err := m.stored(id)
	if err != nil {
		return core.AccountInfo{}, err
	}
	if patch.Label != nil && len(strings.TrimSpace(*patch.Label)) > 64 {
		return core.AccountInfo{}, fmt.Errorf("%w: the label must be at most 64 characters", store.ErrInvalidInput)
	}
	if _, err := acc.updateRecord(func(rec *store.AccountRecord) {
		if patch.Label != nil {
			rec.Label = strings.TrimSpace(*patch.Label)
		}
		if patch.ReadOnly != nil {
			rec.ReadOnly = *patch.ReadOnly
		}
	}); err != nil {
		return core.AccountInfo{}, err
	}
	m.notify(core.NotifyAccount, id)
	return acc.Info(), nil
}

// RemoveAccount implements core.Manager.
func (m *Manager) RemoveAccount(ctx context.Context, id string) error {
	acc, err := m.stored(id)
	if err != nil {
		return err
	}
	m.mu.Lock()
	l := m.logins[id]
	delete(m.logins, id)
	m.mu.Unlock()
	if l != nil {
		l.end(codeCanceled, "The account was removed.")
	}

	acc.remove(ctx)

	previous := m.store.DefaultAccount()
	if err := m.store.DeleteAccount(id); err != nil && !errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("delete account record: %w", err)
	}
	m.mu.Lock()
	if m.accounts[id] == acc {
		delete(m.accounts, id)
	}
	m.mu.Unlock()
	m.notify(core.NotifyAccount, id)
	if next := m.store.DefaultAccount(); next != "" && next != previous {
		m.notify(core.NotifyAccount, next)
	}
	return nil
}

// logOut terminates the Telegram session of a client, best effort and
// bounded: the local data is deleted either way.
func logOut(ctx context.Context, rt *runtime) {
	ctx, cancel := context.WithTimeout(withDirect(ctx), logoutTimeout)
	defer cancel()
	stop := context.AfterFunc(rt.ctx, cancel)
	defer stop()
	if _, err := rt.client.LogOut(ctx); err != nil {
		sessionLeft(rt.log, err)
	}
}

// sessionLeft reports that a session tgmcp gives up could not be terminated
// on Telegram's side, and what follows from that for the user.
func sessionLeft(log *slog.Logger, err error) {
	log.Warn("the Telegram session could not be terminated: it may still be listed in "+
		"Telegram > Settings > Devices and can be terminated there", "error", err)
}

// Subscribe implements core.Manager.
func (m *Manager) Subscribe() (<-chan core.Notification, func()) {
	sub := &subscriber{ch: make(chan core.Notification, subscriberBuffer)}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		sub.close()
		return sub.ch, func() {}
	}
	id := m.nextSub
	m.nextSub++
	m.subs[id] = sub
	m.mu.Unlock()
	return sub.ch, func() {
		m.mu.Lock()
		delete(m.subs, id)
		m.mu.Unlock()
		sub.close()
	}
}

// close closes the channel once. The subscriber must be out of m.subs, or a
// concurrent notify could send on the closed channel.
func (s *subscriber) close() {
	s.once.Do(func() { close(s.ch) })
}

// notify tells every subscriber what changed, without blocking: a subscriber
// whose buffer is full loses the notification.
func (m *Manager) notify(kind core.NotificationKind, accountID string) {
	n := core.Notification{Kind: kind, AccountID: accountID}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, sub := range m.subs {
		select {
		case sub.ch <- n:
		default:
		}
	}
}

// accountByUser returns the stored account of a Telegram user, other than
// the account except.
func (m *Manager) accountByUser(userID int64, except *account) *account {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, acc := range m.accounts {
		if acc == except {
			continue
		}
		acc.mu.Lock()
		match := !acc.pending && !acc.removed && acc.rec.UserID == userID
		acc.mu.Unlock()
		if match {
			return acc
		}
	}
	return nil
}

// Interface check of the gotd session storage, which lives in this package.
var _ telegram.SessionStorage = (*sessionFile)(nil)
