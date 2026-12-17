package tgcore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/gotd/log/logslog"
	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/store"
)

// Messages shown in AccountInfo.Error.
const (
	msgNoCredentials     = "Telegram API credentials are not configured. Set api_id and api_hash in the tgmcp settings."
	msgSessionInvalid    = "The Telegram session is no longer valid: it was terminated from another device or it expired. Sign in again."
	msgSessionDamaged    = "The saved Telegram session is damaged. Sign in again."
	msgSessionUnreadable = "The saved Telegram session cannot be read. Check the permissions of the tgmcp data " +
		"directory and that no newer tgmcp version has used it. Retrying."
	msgSessionOtherServers = "This account was signed in on other Telegram servers (production or test) than the " +
		"test_dc setting selects now. It is not started, because connecting would destroy its session. " +
		"Change the setting back, or remove the account."
	msgSignedOut = "This account is signed out. Sign in again."
	msgRetrying  = "The connection to Telegram failed. Retrying."
	msgShutDown  = "tgmcp is shutting down."
	// msgStillStopping is shown while startLater is set.
	msgStillStopping = "The previous connection of this account is still shutting down. The account connects again " +
		"by itself as soon as it has stopped. Restart tgmcp if this does not change within a minute."
)

// errSessionDamaged reports a session file that gotd cannot load.
var errSessionDamaged = errors.New("session file is damaged")

// errSessionOtherServers reports a session of the production servers while
// the test servers are configured, or the other way round.
var errSessionOtherServers = errors.New("session belongs to other Telegram servers")

// errStillStopping reports that the previous client of the account was told
// to stop and has not exited yet: see account.stopping.
var errStillStopping = errors.New("the previous client has not stopped yet")

// account is one Telegram account: the stable part that survives restarts of
// its client. It implements core.Account.
type account struct {
	writes writeGuard
	m      *Manager
	id     string
	log    *slog.Logger

	session *sessionFile
	feed    *feed
	offline offlineSet

	// life serializes everything that replaces the runtime or touches the
	// files of the account: start, stop, restart, removal. It may be held
	// while a client stops, so it is never taken from a callback of a client.
	life sync.Mutex
	// kv is the account database. Guarded by life.
	kv *kvStore

	// recMu serializes changes of the account record, including the write to
	// the store, so that concurrent changes are not lost.
	recMu sync.Mutex

	// mu guards the fields below. It is only held for short, non-blocking
	// sections, so callbacks of the client may take it.
	mu sync.Mutex
	// rec is the account record. For a pending account it is not stored.
	rec store.AccountRecord
	// pending marks a new account whose first login is in progress.
	pending bool
	// removed is set when the account is being deleted.
	removed bool
	// rt is the running client, nil when stopped.
	rt *runtime
	// stopping is the client that was told to stop last, until it has exited.
	// A client may take longer to stop than it is waited for. As long as it
	// runs, no other client is started, because two clients on one session
	// use the same authorization key at once, and no file of the account is
	// deleted, because the client may write the session again.
	stopping *runtime
	// startLater and wipeLater are what was put off because stopping did not
	// exit in time, and is done when it has: start the account again, delete
	// its files.
	startLater bool
	wipeLater  bool
	// lastClient is the client of the latest runtime, kept for Client().
	lastClient *telegram.Client
	// online: the primary connection is up. authKnown: Telegram told whether
	// the session is authorized. Both describe rt.
	online     bool
	authKnown  bool
	authorized bool
	state      core.AccountState
	errMsg     string
	frozen     bool
	self       *tg.User
	// retry restarts the client after a fatal error; retryDelay is its
	// current backoff.
	retry      *time.Timer
	retryDelay time.Duration
}

var _ core.Account = (*account)(nil)

// offlineSet is what API, Peers and Sender return while no client runs, so
// that callers that skipped Ready get an explanatory error, not a nil
// pointer.
type offlineSet struct {
	api    *tg.Client
	peers  *peers.Manager
	sender *message.Sender
}

type offlineInvoker struct {
	acc *account
}

// Invoke implements tg.Invoker.
func (o offlineInvoker) Invoke(context.Context, bin.Encoder, bin.Decoder) error {
	if err := o.acc.Ready(); err != nil {
		return err
	}
	return fmt.Errorf("%w: the connection of account %q was restarted, try again", core.ErrNotReady, o.acc.Info().DisplayName())
}

func newAccount(m *Manager, rec store.AccountRecord, pending bool) *account {
	a := &account{
		m:       m,
		id:      rec.ID,
		log:     m.log.With("account", rec.ID),
		session: &sessionFile{path: m.paths.SessionFile(rec.ID)},
		feed:    newFeed(feedSize),
		rec:     rec,
		pending: pending,
		state:   core.StateStopped,
	}
	api := tg.NewClient(offlineInvoker{acc: a})
	a.offline = offlineSet{
		api:    api,
		peers:  peers.Options{}.Build(api),
		sender: message.NewSender(api),
	}
	return a
}

// ID implements core.Account.
func (a *account) ID() string { return a.id }

// Info implements core.Account.
func (a *account) Info() core.AccountInfo {
	a.mu.Lock()
	defer a.mu.Unlock()
	return core.AccountInfo{
		ID:        a.id,
		Label:     a.rec.Label,
		State:     a.state,
		Error:     a.errMsg,
		IsDefault: a.m.store.DefaultAccount() == a.id,
		ReadOnly:  a.rec.ReadOnly,
		UserID:    a.rec.UserID,
		FirstName: a.rec.FirstName,
		LastName:  a.rec.LastName,
		Username:  a.rec.Username,
		Phone:     a.rec.Phone,
		Premium:   a.rec.Premium,
		Frozen:    a.frozen,
		CreatedAt: a.rec.CreatedAt,
	}
}

// Ready implements core.Account.
func (a *account) Ready() error {
	info := a.Info()
	name := info.DisplayName()
	switch info.State {
	case core.StateReady:
		return nil
	case core.StateConnecting:
		return fmt.Errorf("%w: account %q is connecting to Telegram, try again in a few seconds", core.ErrNotReady, name)
	case core.StateAuthRequired:
		return fmt.Errorf("%w: account %q is signed out of Telegram: open the tgmcp settings page and sign in again",
			core.ErrNotReady, name)
	case core.StateError:
		return fmt.Errorf("%w: account %q cannot connect to Telegram: %s", core.ErrNotReady, name, info.Error)
	}
	if _, ok := a.m.netConfig(); !ok {
		return fmt.Errorf("account %q is stopped: %w", name, core.ErrNoCredentials)
	}
	return fmt.Errorf("%w: account %q is stopped", core.ErrNotReady, name)
}

func (a *account) current() *runtime {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.rt
}

// API implements core.Account.
func (a *account) API() *tg.Client {
	if rt := a.current(); rt != nil {
		return rt.api
	}
	return a.offline.api
}

// Client implements core.Account. It is nil until the account was started
// for the first time; afterwards it may be a client that has stopped.
func (a *account) Client() *telegram.Client {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastClient
}

// Peers implements core.Account.
func (a *account) Peers() *peers.Manager {
	if rt := a.current(); rt != nil {
		return rt.peers
	}
	return a.offline.peers
}

// Sender implements core.Account.
func (a *account) Sender() *message.Sender {
	if rt := a.current(); rt != nil {
		return rt.sender
	}
	return a.offline.sender
}

// Self implements core.Account.
func (a *account) Self() *tg.User {
	self, _ := a.selfUser()
	return self
}

func (a *account) selfUser() (*tg.User, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.self, a.self != nil
}

// ResolvePeer implements core.Account.
func (a *account) ResolvePeer(ctx context.Context, ref string) (peers.Peer, error) {
	parsed, err := parsePeerRef(ref)
	if err != nil {
		return nil, err
	}
	if err := a.Ready(); err != nil {
		return nil, err
	}
	rt := a.current()
	if rt == nil {
		return nil, fmt.Errorf("%w: the connection of account %q was restarted, try again", core.ErrNotReady, a.Info().DisplayName())
	}
	return rt.resolve(ctx, parsed)
}

// Events implements core.Account.
func (a *account) Events() core.EventFeed { return a.feed }

// DownloadDir implements core.Account.
func (a *account) DownloadDir() string {
	dir := a.m.paths.DownloadsDir(a.id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		a.log.Warn("create downloads directory", "error", err)
	}
	return dir
}

// record returns a copy of the account record.
func (a *account) record() store.AccountRecord {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.rec
}

// isPending reports whether the account is not stored yet.
func (a *account) isPending() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.pending
}

// updateRecord changes the account record and saves it, unless the account
// is pending or removed.
func (a *account) updateRecord(fn func(*store.AccountRecord)) (store.AccountRecord, error) {
	a.recMu.Lock()
	defer a.recMu.Unlock()

	a.mu.Lock()
	rec, pending, removed := a.rec, a.pending, a.removed
	a.mu.Unlock()
	if removed {
		return rec, fmt.Errorf("%w: %q", core.ErrAccountNotFound, a.id)
	}
	before := rec
	fn(&rec)
	if rec == before {
		return rec, nil
	}
	if !pending {
		if err := a.m.store.PutAccount(rec); err != nil {
			return before, err
		}
	}
	a.mu.Lock()
	a.rec = rec
	a.mu.Unlock()
	return rec, nil
}

// applyProfile copies the Telegram identity of the current user to a record.
func applyProfile(rec *store.AccountRecord, self *tg.User) {
	rec.UserID = self.ID
	rec.FirstName = self.FirstName
	rec.LastName = self.LastName
	rec.Phone = normalizePhone(self.Phone)
	rec.Premium = self.Premium
	rec.Username = self.Username
	if rec.Username == "" {
		for _, u := range self.Usernames {
			if u.Active {
				rec.Username = u.Username
				break
			}
		}
	}
}

// recomputeLocked recomputes the state from the connection flags. a.mu must
// be held and a client must be running.
func (a *account) recomputeLocked() {
	switch {
	case a.authKnown && !a.authorized:
		a.state = core.StateAuthRequired
		if a.errMsg == "" {
			a.errMsg = msgSignedOut
		}
	case a.online && a.authorized:
		a.state, a.errMsg = core.StateReady, ""
	default:
		a.state = core.StateConnecting
	}
}

// notify tells subscribers that the account changed. An account that is not
// stored yet is not announced: it is not listed either.
func (a *account) notify() {
	if a.isPending() {
		return
	}
	a.m.notify(core.NotifyAccount, a.id)
}

// onConnState is called by the client when the primary connection changes.
func (a *account) onConnState(rt *runtime, s telegram.ConnectionState) {
	a.mu.Lock()
	if a.rt != rt {
		a.mu.Unlock()
		return
	}
	before, beforeMsg := a.state, a.errMsg
	a.online = s == telegram.ConnectionStateReady
	if a.online {
		a.retryDelay = 0
		if !a.authKnown || a.authorized {
			a.errMsg = ""
		}
	}
	a.recomputeLocked()
	changed := a.state != before || a.errMsg != beforeMsg
	a.mu.Unlock()
	if changed {
		a.notify()
	}
}

// onSelf is called when Telegram returned the current user: the session is
// authorized.
func (a *account) onSelf(rt *runtime, self *tg.User) {
	if rt.interactive.Load() {
		// The login in progress adopts the account itself, after checking
		// whose account it is.
		return
	}
	if a.current() != rt {
		return
	}
	if _, err := a.updateRecord(func(rec *store.AccountRecord) { applyProfile(rec, self) }); err != nil {
		a.log.Warn("save account profile", "error", err)
	}
	a.mu.Lock()
	if a.rt != rt {
		a.mu.Unlock()
		return
	}
	a.self = self
	a.authKnown, a.authorized = true, true
	a.recomputeLocked()
	a.mu.Unlock()
	a.notify()

	rt.remember(rt.ctx, []tg.UserClass{self}, nil)
	rt.startUpdates(self.ID)
}

// onSelfError is called when the request for the current user failed on
// connect. A returned error stops the client.
func (a *account) onSelfError(ctx context.Context, rt *runtime, err error) error {
	if !auth.IsUnauthorized(err) {
		// Transient: ask again, or the state would stay unknown until the
		// next reconnect.
		rt.probe()
		return nil
	}
	if a.markSignedOut(rt, signedOutMessage(err), true) {
		// Expected while a login is in progress.
		return nil
	}
	// The request may have been sent before a login completed and answered
	// after it: see confirmSignedOut.
	self, signedOut := rt.confirmSignedOut(ctx)
	switch {
	case self != nil:
		a.onSelf(rt, self)
		return nil
	case !signedOut:
		// The client is stopping: nothing is known.
		return nil
	}
	a.markSignedOut(rt, signedOutMessage(err), false)
	return err
}

// onAuthLost is called when a request of a signed-in client revealed that
// the session was terminated. The returned error stops the client.
func (a *account) onAuthLost(ctx context.Context, rt *runtime, err error) error {
	self, signedOut := rt.confirmSignedOut(ctx)
	switch {
	case self != nil:
		a.log.Info("ignoring an authorization error that Telegram does not confirm",
			"reason", telegram.AuthLostKindOf(err).String())
		return nil
	case !signedOut:
		return nil
	}
	a.log.Warn("authorization lost", "reason", telegram.AuthLostKindOf(err).String())
	a.markSignedOut(rt, signedOutMessage(err), false)
	return err
}

// markSignedOut records that Telegram reported the session as not
// authorized. With duringLogin it only does so while a login drives the
// client, and reports false if the login has completed meanwhile: the account
// is then signed in, whatever a request from before said.
func (a *account) markSignedOut(rt *runtime, msg string, duringLogin bool) bool {
	a.mu.Lock()
	// adopt clears interactive before it marks the account as signed in
	// under a.mu, so this check cannot miss a completed login.
	interactive := rt.interactive.Load()
	if duringLogin && !interactive {
		a.mu.Unlock()
		return false
	}
	if a.rt != rt {
		a.mu.Unlock()
		return true
	}
	before, beforeMsg := a.state, a.errMsg
	a.authKnown, a.authorized = true, false
	a.self = nil
	if !interactive || a.errMsg == "" {
		a.errMsg = msg
	}
	a.recomputeLocked()
	changed := a.state != before || a.errMsg != beforeMsg
	a.mu.Unlock()
	if changed {
		a.notify()
	}
	return true
}

// signedOutMessage explains a lost authorization to the user.
func signedOutMessage(err error) string {
	switch telegram.AuthLostKindOf(err) {
	case telegram.AuthLostBanned:
		return "Telegram banned this account. Log in from an official Telegram app to see the details."
	case telegram.AuthLostDeleted:
		return "This Telegram account was deleted."
	case telegram.AuthLostKeyInvalid:
		return "Telegram invalidated the session, e.g. because it was used from two places at once. Sign in again."
	}
	return msgSessionInvalid
}

func (a *account) setFrozen(rt *runtime, frozen bool) {
	a.mu.Lock()
	if a.rt != rt || a.frozen == frozen {
		a.mu.Unlock()
		return
	}
	a.frozen = frozen
	a.mu.Unlock()
	a.notify()
}

// setState sets a state that does not come from a running client.
func (a *account) setState(state core.AccountState, msg string) {
	a.mu.Lock()
	changed := a.state != state || a.errMsg != msg
	a.state, a.errMsg = state, msg
	a.mu.Unlock()
	if changed {
		a.notify()
	}
}

// startLocked builds and starts a new client. a.life must be held and no
// client may be running. interactive starts it for a login.
//
// On failure the account state explains why, and the error is returned.
func (a *account) startLocked(interactive bool) (*runtime, error) {
	a.mu.Lock()
	removed := a.removed
	a.mu.Unlock()
	if removed || !a.m.track() {
		return nil, fmt.Errorf("%w: %q", core.ErrAccountNotFound, a.id)
	}
	// The goroutine of the client takes over the tracking once it runs.
	started := false
	defer func() {
		if !started {
			a.m.wg.Done()
		}
	}()

	if a.previousStillRuns(interactive) {
		return nil, errStillStopping
	}
	cfg, ok := a.m.netConfig()
	if !ok {
		a.setState(core.StateStopped, msgNoCredentials)
		return nil, core.ErrNoCredentials
	}
	tr, err := a.m.transportFor(cfg)
	if err != nil {
		a.setState(core.StateError, "The proxy setting is invalid: "+err.Error()+".")
		return nil, fmt.Errorf("proxy setting: %w", err)
	}
	dir := a.m.paths.AccountDir(a.id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		a.setState(core.StateError, "The account directory cannot be created.")
		return nil, fmt.Errorf("create account directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		a.setState(core.StateError, "The account directory cannot be protected.")
		return nil, fmt.Errorf("restrict account directory: %w", err)
	}
	if a.isPending() {
		// Mark the directory as the data of a login in progress: only marked
		// directories are cleaned up at startup, see removeStaleAccountDirs.
		if err := os.WriteFile(pendingMarker(dir), nil, 0o600); err != nil {
			a.setState(core.StateError, "The account directory cannot be written.")
			return nil, fmt.Errorf("mark account directory: %w", err)
		}
	}
	if a.kv == nil {
		kv, err := openKV(a.m.paths.PeersDB(a.id), a.log)
		if err != nil {
			a.setState(core.StateError, "The account database cannot be opened. Is another tgmcp using this data directory?")
			return nil, err
		}
		a.kv = kv
	}
	if err := a.session.usable(a.m.baseCtx); err != nil {
		if errors.Is(err, errSessionUnreadable) {
			// Not a lost authorization: the session may be intact, and a login
			// would delete it. Keep it and try again later.
			a.log.Warn("session file cannot be read", "error", err)
			a.setState(core.StateError, msgSessionUnreadable)
			if !interactive {
				a.retryLater()
			}
			return nil, err
		}
		a.log.Warn("session file is damaged", "error", err)
		if !interactive {
			a.setState(core.StateAuthRequired, msgSessionDamaged)
			return nil, errSessionDamaged
		}
		if err := a.session.remove(); err != nil {
			return nil, err
		}
	}
	if test, ok := a.session.testServers(a.m.baseCtx); ok && test != cfg.testDC {
		// Servers that do not know the key of a session answer "auth key not
		// found", and gotd then creates a new key over the stored session:
		// connecting would destroy it.
		a.log.Warn("session belongs to other Telegram servers", "session_test_servers", test)
		a.setState(core.StateError, msgSessionOtherServers)
		return nil, errSessionOtherServers
	}

	rt := newRuntime(a, cfg, tr, a.kv, interactive)
	a.mu.Lock()
	before := a.state
	a.rt, a.lastClient = rt, rt.client
	a.startLater = false
	a.online, a.authKnown, a.authorized, a.frozen = false, false, false, false
	if interactive && before == core.StateAuthRequired {
		// Stay signed out while the login runs.
		a.authKnown = true
	} else {
		a.state, a.errMsg = core.StateConnecting, ""
	}
	changed := a.state != before
	a.mu.Unlock()
	if changed {
		a.notify()
	}

	started = true
	go func() {
		defer a.m.wg.Done()
		rt.run()
		a.onExit(rt)
	}()
	return rt, nil
}

// stopLocked stops the running client, if any, and waits for it, at most
// stopTimeout. It reports whether no client of the account runs anymore.
// a.life must be held.
//
// If it reports false, the client is left to stop on its own and the caller
// must neither start another one nor delete the files of the account: see
// account.stopping. A client that was waited for in vain is not waited for
// again, so later calls report false at once until it has exited.
func (a *account) stopLocked() bool {
	a.mu.Lock()
	rt, wait := a.rt, true
	if rt != nil {
		a.rt, a.stopping = nil, rt
	} else {
		rt, wait = a.stopping, false
	}
	a.online = false
	if a.retry != nil {
		a.retry.Stop()
		a.retry = nil
	}
	a.mu.Unlock()

	if rt == nil {
		return true
	}
	if !wait {
		return hasExited(rt)
	}
	if !rt.stop(a.m.stopTimeout) {
		a.log.Warn("client did not stop in time, it is left to stop on its own")
		return false
	}
	return true
}

// hasExited reports whether the client of a runtime has stopped, without
// waiting for it.
func hasExited(rt *runtime) bool {
	select {
	case <-rt.done:
		return true
	default:
		return false
	}
}

// previousStillRuns reports whether the client that was stopped last has not
// exited yet, in which case no new one may be started. Unless the client is
// wanted for a login, which fails and can be repeated, the account is then
// started as soon as the previous client has exited: see onExit.
func (a *account) previousStillRuns(interactive bool) bool {
	a.mu.Lock()
	if a.stopping == nil || hasExited(a.stopping) {
		a.mu.Unlock()
		return false
	}
	changed := false
	if !interactive {
		a.startLater = true
		changed = a.state != core.StateConnecting || a.errMsg != msgStillStopping
		a.state, a.errMsg = core.StateConnecting, msgStillStopping
	}
	a.mu.Unlock()
	if changed {
		a.notify()
	}
	return true
}

// onExit handles a client that has exited. One that stopped by itself is
// accounted for: lost authorization, a fatal error, or a startup that
// failed. For one that was stopped on purpose, what was put off until it has
// exited is done.
func (a *account) onExit(rt *runtime) {
	err := rt.exitErr
	interactive := rt.interactive.Load()

	a.mu.Lock()
	if a.rt != rt {
		// Stopped or replaced on purpose. If it took longer to stop than it
		// was waited for, what was put off meanwhile is done now.
		var start, wipe bool
		if a.stopping == rt {
			a.stopping = nil
			start, wipe = a.startLater && !a.removed, a.wipeLater
			a.startLater, a.wipeLater = false, false
		}
		a.mu.Unlock()
		switch {
		case wipe:
			a.life.Lock()
			a.wipeLocked()
			a.life.Unlock()
		case start:
			a.restart()
		}
		return
	}
	a.rt = nil
	a.online = false
	var authLost *telegram.AuthLostError
	var cfgErr *telegram.ConfigError
	retry := false
	switch {
	case interactive:
		// The login reports the failure; an existing account stays signed out.
		if !a.pending {
			a.state = core.StateAuthRequired
			if a.errMsg == "" {
				a.errMsg = msgSignedOut
			}
		}
	case errors.As(err, &authLost), telegram.IsAuthLost(err), auth.IsUnauthorized(err), a.authKnown && !a.authorized:
		a.state = core.StateAuthRequired
		if a.errMsg == "" {
			a.errMsg = msgSessionInvalid
		}
	case errors.As(err, &cfgErr):
		a.state = core.StateError
		a.errMsg = fmt.Sprintf("Telegram rejected the connection (%s). Check api_id and api_hash in the tgmcp settings.", cfgErr.Err.Type)
	case a.m.baseCtx.Err() != nil:
		a.state, a.errMsg = core.StateStopped, msgShutDown
	default:
		a.state, a.errMsg = core.StateConnecting, msgRetrying
		retry = true
	}
	if retry {
		a.retryDelay = min(max(a.retryDelay*2, retryMin), retryMax)
		a.retry = time.AfterFunc(a.retryDelay, a.restart)
	}
	a.mu.Unlock()

	if err != nil {
		a.log.Warn("client stopped", "error", err, "retry", retry)
	}
	a.notify()
	if interactive {
		a.m.loginConnectionLost(a, rt)
	}
}

// retryLater schedules a restart of the client with the retry backoff.
func (a *account) retryLater() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.retry != nil {
		a.retry.Stop()
	}
	a.retryDelay = min(max(a.retryDelay*2, retryMin), retryMax)
	a.retry = time.AfterFunc(a.retryDelay, a.restart)
}

// restart starts a new client after a fatal error of the previous one, or
// when the previous one has exited later than it was waited for.
func (a *account) restart() {
	if !a.m.track() {
		return
	}
	defer a.m.wg.Done()

	a.life.Lock()
	defer a.life.Unlock()
	a.mu.Lock()
	running := a.rt != nil
	a.retry = nil
	a.mu.Unlock()
	if running {
		return
	}
	if _, err := a.startLocked(false); err != nil {
		a.log.Warn("restart client", "error", err)
	}
}

// adopt makes the account of a completed login a regular, signed-in one: it
// stores the record with the profile of self and starts the updates.
func (a *account) adopt(rt *runtime, self *tg.User) error {
	a.recMu.Lock()
	a.mu.Lock()
	rec, removed := a.rec, a.removed
	a.mu.Unlock()
	if removed {
		a.recMu.Unlock()
		return fmt.Errorf("%w: %q", core.ErrAccountNotFound, a.id)
	}
	applyProfile(&rec, self)
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	if err := a.m.store.PutAccount(rec); err != nil {
		a.recMu.Unlock()
		return err
	}
	// The account is stored: its directory is no longer the data of a login
	// in progress. A marker that cannot be removed is harmless, because the
	// cleanup never touches the directory of a stored account.
	if err := os.Remove(pendingMarker(a.m.paths.AccountDir(a.id))); err != nil && !errors.Is(err, os.ErrNotExist) {
		a.log.Warn("remove the pending marker", "error", err)
	}
	a.mu.Lock()
	a.rec, a.pending = rec, false
	a.mu.Unlock()
	a.recMu.Unlock()

	rt.interactive.Store(false)
	a.mu.Lock()
	if a.rt == rt {
		a.self = self
		a.authKnown, a.authorized = true, true
		a.errMsg = ""
		a.recomputeLocked()
	}
	a.mu.Unlock()
	a.notify()

	rt.remember(rt.ctx, []tg.UserClass{self}, nil)
	rt.startUpdates(self.ID)
	return nil
}

// shutdown stops the client and closes the database. With wipe it also
// deletes every file of the account. The account cannot be started again.
func (a *account) shutdown(wipe bool) {
	a.retire()
	a.life.Lock()
	defer a.life.Unlock()
	a.closeLocked(wipe, a.stopLocked())
}

// remove is the shutdown of an account that the user removes. Before the
// files are deleted it terminates the session on Telegram's side, best
// effort: without that the session stays in the list of devices of the user.
func (a *account) remove(ctx context.Context) {
	info := a.Info()
	tried := false
	if rt := a.current(); rt != nil && info.State == core.StateReady {
		logOut(ctx, rt)
		tried = true
	}
	a.retire()

	a.life.Lock()
	defer a.life.Unlock()
	stopped := a.stopLocked()
	var err error
	switch {
	case tried:
		// The running client logged out, or warned that it could not.
	case info.State == core.StateAuthRequired && info.Error != msgSessionDamaged:
		// Telegram reported the session as terminated: nothing is left of it.
	case !stopped:
		err = errStillStopping
	default:
		err = a.logOutStopped(ctx)
	}
	if err != nil {
		sessionLeft(a.log, err)
	}
	a.closeLocked(true, stopped)
}

// retire marks the account as deleted: from now on it is not started and its
// record is not saved anymore.
func (a *account) retire() {
	a.recMu.Lock()
	a.mu.Lock()
	a.removed = true
	a.mu.Unlock()
	a.recMu.Unlock()
}

// closeLocked completes a shutdown after the client was told to stop; stopped
// tells whether it has exited. a.life must be held.
func (a *account) closeLocked(wipe, stopped bool) {
	// Safe also under a client that still runs: it only finds its changes
	// not saved anymore.
	if a.kv != nil {
		if err := a.kv.close(); err != nil {
			a.log.Warn("close account database", "error", err)
		}
		a.kv = nil
	}
	if wipe && (stopped || !a.wipeWhenStopped()) {
		a.wipeLocked()
	}
	a.feed.close()
	a.mu.Lock()
	a.state, a.errMsg = core.StateStopped, ""
	a.mu.Unlock()
}

// wipeWhenStopped puts the deletion of the files off until the client that
// is still stopping has exited: see onExit. It reports false if the client
// has exited meanwhile. a.life must be held.
func (a *account) wipeWhenStopped() bool {
	a.mu.Lock()
	later := a.stopping != nil
	if later {
		a.wipeLater = true
	}
	a.mu.Unlock()
	if !later {
		return false
	}
	a.log.Info("the files of the account are deleted as soon as its client has stopped")
	// Should the daemon stop before the client does, the next start deletes
	// the directory: see removeStaleAccountDirs.
	if err := os.WriteFile(pendingMarker(a.m.paths.AccountDir(a.id)), nil, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
		a.log.Warn("mark account directory for deletion", "error", err)
	}
	return true
}

// wipeLocked deletes every file of the account. a.life must be held and no
// client of the account may be running.
func (a *account) wipeLocked() {
	for _, dir := range []string{a.m.paths.AccountDir(a.id), a.m.paths.DownloadsDir(a.id)} {
		if err := os.RemoveAll(dir); err != nil {
			a.log.Warn("delete account data", "error", err)
		}
	}
}

// logOutStopped terminates the session of an account that has no running
// client: it connects with the stored session only to log out, once and for
// at most removeLogoutTimeout. An error means that the session may still be
// authorized. a.life must be held and no client of the account may be
// running.
func (a *account) logOutStopped(ctx context.Context) error {
	if err := a.session.usable(ctx); err != nil {
		return err
	}
	test, ok := a.session.testServers(ctx)
	if !ok {
		// No session was saved: nothing to terminate.
		return nil
	}
	cfg, ok := a.m.netConfig()
	if !ok {
		return core.ErrNoCredentials
	}
	// Only the servers the session was created on know it, whatever test_dc
	// selects now.
	cfg.testDC = test
	tr, err := a.m.transportFor(cfg)
	if err != nil {
		return fmt.Errorf("proxy setting: %w", err)
	}

	// The removal goes on when its caller has given up, so does this.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.m.removeLogoutTimeout)
	defer cancel()
	stop := context.AfterFunc(a.m.baseCtx, cancel)
	defer stop()
	client := telegram.NewClient(cfg.apiID, cfg.apiHash, telegram.Options{
		DC:             tr.dc,
		DCList:         tr.list,
		Resolver:       tr.resolver,
		PublicKeys:     tr.keys,
		SessionStorage: a.session,
		Logger:         logslog.New(slog.New(quietHandler{Handler: a.log.Handler()})),
		Device:         deviceConfig(a.m.version),
		NoUpdates:      true,
	})
	return client.Run(ctx, func(ctx context.Context) error {
		_, err := client.LogOut(ctx)
		return err
	})
}
