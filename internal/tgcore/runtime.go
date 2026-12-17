package tgcore

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gotd/contrib/middleware/floodwait"
	"github.com/gotd/log/logslog"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/telegram/updates/hook"
	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

const (
	// stopTimeout bounds the wait for a client to stop.
	stopTimeout = 10 * time.Second
	// maxChannelDifferences limits concurrent updates.getChannelDifference
	// requests, so that an account in many busy channels stays under the
	// per-method rate limit.
	maxChannelDifferences = 4
	// retryMin and retryMax bound the backoff of background retries.
	retryMin = 2 * time.Second
	retryMax = time.Minute
)

// runtime is one generation of an account's gotd client with everything bound
// to it. A *telegram.Client is single-use, so every restart (reload, retry
// after a fatal error, new login) builds a new runtime; the account holds the
// current one.
type runtime struct {
	acc *account
	log *slog.Logger
	cfg netConfig

	// ctx is the lifetime of the runtime.
	ctx    context.Context
	cancel context.CancelFunc

	client *telegram.Client
	api    *tg.Client
	peers  *peers.Manager
	sender *message.Sender
	gaps   *updates.Manager
	// direct is the update handler behind the updates manager.
	direct   telegram.UpdateHandler
	waiter   *floodwait.Waiter
	store    *peerStore
	qrSignal qrlogin.LoggedIn

	// interactive is set while a login drives the runtime: the missing
	// authorization is then expected and must not stop the client.
	interactive atomic.Bool

	// connected is closed once the client is connected for the first time.
	connected chan struct{}
	// done is closed when the client and every goroutine of the runtime
	// have stopped. exitErr is valid afterwards.
	done    chan struct{}
	exitErr error

	// goMu guards closing and wg.Add against wg.Wait.
	goMu    sync.Mutex
	closing bool
	wg      sync.WaitGroup

	updatesOnce sync.Once
	probing     atomic.Bool
}

// newRuntime builds the client of an account. It does not connect: see run.
func newRuntime(acc *account, cfg netConfig, tr transport, kv *kvStore, interactive bool) *runtime {
	ctx, cancel := context.WithCancel(acc.m.baseCtx)
	rt := &runtime{
		acc:       acc,
		log:       acc.log,
		cfg:       cfg,
		ctx:       ctx,
		cancel:    cancel,
		waiter:    newFloodWaiter(),
		store:     &peerStore{kv: kv},
		connected: make(chan struct{}),
		done:      make(chan struct{}),
	}
	rt.interactive.Store(interactive)

	dispatcher := tg.NewUpdateDispatcher()
	rt.registerEvents(dispatcher)
	rt.qrSignal = qrlogin.OnLoginToken(dispatcher)

	gotdLog := logslog.New(slog.New(quietHandler{Handler: acc.log.Handler()}))
	rt.client = telegram.NewClient(cfg.apiID, cfg.apiHash, telegram.Options{
		DC:                     tr.dc,
		DCList:                 tr.list,
		Resolver:               tr.resolver,
		PublicKeys:             tr.keys,
		SessionStorage:         acc.session,
		Logger:                 gotdLog,
		Device:                 deviceConfig(acc.m.version),
		UpdateHandler:          telegram.UpdateHandlerFunc(rt.handleUpdates),
		Middlewares:            rt.middlewares(),
		OnConnectionStateEvent: func(e telegram.ConnectionStateEvent) { acc.onConnState(rt, e.State) },
		OnSelfSuccess:          func(self *tg.User) { acc.onSelf(rt, self) },
		OnSelfError:            func(ctx context.Context, err error) error { return acc.onSelfError(ctx, rt, err) },
		OnAuthLost:             func(ctx context.Context, err error) error { return acc.onAuthLost(ctx, rt, err) },
		OnFrozen:               func(_ context.Context, st telegram.FreezeState) { acc.setFrozen(rt, st.Frozen()) },
	})
	rt.api = rt.client.API()
	rt.peers = peers.Options{Storage: rt.store, Logger: gotdLog}.Build(rt.api)
	rt.direct = rt.peers.UpdateHook(telegram.UpdateHandlerFunc(rt.dispatch(dispatcher)))
	rt.gaps = updates.New(updates.Config{
		Handler:                         rt.direct,
		Storage:                         &stateStore{kv: kv},
		AccessHasher:                    rt.peers,
		Logger:                          gotdLog,
		MaxChannelDifferenceConcurrency: maxChannelDifferences,
		// Telegram pushes updates as soon as the client is connected, before
		// the updates manager has loaded the stored state. Passed on as they
		// are (the default), they would be delivered a second time by the
		// difference the manager fetches when it starts.
		BeforeRun: updates.BeforeRunBuffer,
		// A gap in the updates is normally filled by fetching the difference.
		// These two are called when that fails: Telegram answers that the
		// difference is too long, or rejects the stored state, and the
		// manager goes on from the current state. What happened in between
		// never reaches the handler. The manager only logs that; the readers
		// of the event feed have to be told.
		OnChannelGap: rt.onChannelGap,
		OnTooLong:    func() { rt.reportGap(0) },
	})
	rt.sender = message.NewSender(rt.api).
		WithUploader(uploader.NewUploader(rt.api)).
		WithResolver(cachedResolver{rt: rt})
	return rt
}

// middlewares returns the request middleware of the client. They are called
// first to last, so the last one is the closest to the network and sees an
// answer first: the peer cache and the updates manager see the final result
// of a request, after flood waits were retried.
func (rt *runtime) middlewares() []telegram.Middleware {
	return []telegram.Middleware{
		harvestMiddleware{sink: rt.remember},
		hook.UpdateHook(rt.applyResultUpdates),
		hook.AffectedHook(rt),
		floodMiddleware{waiter: rt.waiter, gate: newFloodGate()},
		newRateMiddleware(),
		&rt.acc.writes,
	}
}

// quietHandler keeps gotd's routine messages (connection attempts, restored
// sessions, ...) out of the log unless debug logging is on.
type quietHandler struct {
	slog.Handler
}

func (h quietHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if level < slog.LevelWarn && !h.Handler.Enabled(ctx, slog.LevelDebug) {
		return false
	}
	return h.Handler.Enabled(ctx, level)
}

func (h quietHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return quietHandler{Handler: h.Handler.WithAttrs(attrs)}
}

func (h quietHandler) WithGroup(name string) slog.Handler {
	return quietHandler{Handler: h.Handler.WithGroup(name)}
}

// run connects the client and blocks until it stops for any reason: stop, a
// fatal error or lost authorization. It closes done at the end.
func (rt *runtime) run() {
	defer close(rt.done)
	defer rt.cancel()

	// The flood waiter must run before the first request and until the last.
	waiterCtx, stopWaiter := context.WithCancel(context.WithoutCancel(rt.ctx))
	waiterReady := make(chan struct{})
	waiterDone := make(chan struct{})
	go func() {
		defer close(waiterDone)
		_ = rt.waiter.Run(waiterCtx, func(ctx context.Context) error {
			close(waiterReady)
			<-ctx.Done()
			return nil
		})
	}()
	<-waiterReady

	// The startup has no deadline: gotd retries transient connection errors
	// with its own backoff, so Start fails only on a fatal error or a stop.
	err := rt.client.Start(rt.ctx, telegram.WithLifetime(rt.ctx))
	if err == nil {
		close(rt.connected)
		err = rt.client.Wait(context.Background())
	}
	rt.cancel()
	if closeErr := rt.client.Close(); err == nil {
		err = closeErr
	}

	rt.goMu.Lock()
	rt.closing = true
	rt.goMu.Unlock()
	rt.wg.Wait()

	stopWaiter()
	<-waiterDone
	rt.exitErr = err
}

// stop stops the runtime and waits for it, at most timeout: stopTimeout,
// except in tests. It reports whether the runtime has stopped. It must not be
// called from a callback of the client.
func (rt *runtime) stop(timeout time.Duration) bool {
	rt.cancel()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-rt.done:
		return true
	case <-timer.C:
		return false
	}
}

// spawn runs f in a goroutine that the runtime waits for when it stops.
func (rt *runtime) spawn(f func(ctx context.Context)) {
	rt.goMu.Lock()
	defer rt.goMu.Unlock()
	if rt.closing {
		return
	}
	rt.wg.Add(1)
	go func() {
		defer rt.wg.Done()
		f(rt.ctx)
	}()
}

// auth returns the authentication client of the runtime.
func (rt *runtime) auth() *auth.Client {
	return rt.client.Auth()
}

// handleUpdates receives the updates pushed by Telegram.
func (rt *runtime) handleUpdates(ctx context.Context, u tg.UpdatesClass) error {
	if rt.interactive.Load() && hasLoginToken(u) {
		// The signal of the QR login arrives before the account is signed in.
		// The updates manager only runs afterwards and buffers until then.
		return rt.direct.Handle(ctx, u)
	}
	if err := rt.gaps.Handle(ctx, u); err != nil && !errors.Is(err, updates.ErrStopped) {
		return err
	}
	return nil
}

// hasLoginToken reports whether the updates carry updateLoginToken: a QR code
// of this client was scanned.
func hasLoginToken(u tg.UpdatesClass) bool {
	var list []tg.UpdateClass
	switch u := u.(type) {
	case *tg.UpdateShort:
		list = []tg.UpdateClass{u.Update}
	case *tg.Updates:
		list = u.Updates
	case *tg.UpdatesCombined:
		list = u.Updates
	}
	for _, update := range list {
		if _, ok := update.(*tg.UpdateLoginToken); ok {
			return true
		}
	}
	return false
}

// applyResultUpdates passes the updates returned by the account's own
// requests (e.g. a sent message) to the updates manager; without it they
// look like gaps. It never fails the request: a message that was sent must
// not look unsent because tracking it failed.
func (rt *runtime) applyResultUpdates(ctx context.Context, u tg.UpdatesClass) error {
	if err := rt.gaps.Handle(ctx, u); err != nil {
		rt.log.Debug("apply updates of a response", "error", err)
	}
	return nil
}

// HandleAffected implements hook.AffectedHandler: it applies the pts of the
// account's own reads and deletes, never failing the request.
func (rt *runtime) HandleAffected(ctx context.Context, channelID int64, pts, ptsCount int) error {
	if err := rt.gaps.HandleAffected(ctx, channelID, pts, ptsCount); err != nil {
		rt.log.Debug("apply affected pts", "error", err)
	}
	return nil
}

// dispatch is the handler behind the updates manager: it indexes usernames
// and passes the update to the event handlers.
func (rt *runtime) dispatch(d tg.UpdateDispatcher) func(ctx context.Context, u tg.UpdatesClass) error {
	return func(ctx context.Context, u tg.UpdatesClass) error {
		switch u := u.(type) {
		case *tg.Updates:
			rt.indexUsernames(u.Users, u.Chats)
		case *tg.UpdatesCombined:
			rt.indexUsernames(u.Users, u.Chats)
		}
		return d.Handle(ctx, u)
	}
}

// onChannelGap is called when Telegram answered that the difference of a
// channel or supergroup is too long.
func (rt *runtime) onChannelGap(gap updates.ChannelGap) {
	if gap.RemotePts == gap.LocalPts+1 {
		// Nothing was lost: Telegram gave the answer although the channel has
		// nothing new, and the manager moved one step on to get out of it. A
		// difference that is too long is more than one request can hold.
		return
	}
	rt.reportGap(gap.ChannelID)
}

// reportGap tells the readers of the event feed that updates were lost for
// good: those of a channel or supergroup, or with channelID 0 those of the
// private chats and basic groups. Without the event a reader takes the feed
// for complete.
func (rt *runtime) reportGap(channelID int64) {
	rt.acc.feed.push(core.Event{Kind: core.EventGap, ChannelID: channelID})
}

// eventTime returns when a message event happened: when the message was sent
// or, for an edit, edited. Updates do not always arrive when they happen:
// what the account missed while it was offline is delivered after it
// reconnects. The zero time, for which the feed takes the current time, is
// returned where the message does not tell.
func eventTime(kind core.EventKind, msg tg.MessageClass) time.Time {
	var date int
	switch m := msg.(type) {
	case *tg.Message:
		date = m.Date
		if kind == core.EventEditedMessage {
			// Not the date of the message: an edit without a date did not
			// happen when the message was sent.
			date = m.EditDate
		}
	case *tg.MessageService:
		if kind == core.EventNewMessage {
			date = m.Date
		}
	}
	if date <= 0 {
		return time.Time{}
	}
	return time.Unix(int64(date), 0)
}

// registerEvents feeds message updates into the event feed of the account.
func (rt *runtime) registerEvents(d tg.UpdateDispatcher) {
	f := rt.acc.feed
	message := func(kind core.EventKind, msg tg.MessageClass, e tg.Entities) error {
		f.push(core.Event{Local: rt.acc.writes.local(msg), Kind: kind, Time: eventTime(kind, msg), Message: msg, Entities: e})
		return nil
	}
	d.OnNewMessage(func(_ context.Context, e tg.Entities, u *tg.UpdateNewMessage) error {
		return message(core.EventNewMessage, u.Message, e)
	})
	d.OnNewChannelMessage(func(_ context.Context, e tg.Entities, u *tg.UpdateNewChannelMessage) error {
		return message(core.EventNewMessage, u.Message, e)
	})
	d.OnEditMessage(func(_ context.Context, e tg.Entities, u *tg.UpdateEditMessage) error {
		return message(core.EventEditedMessage, u.Message, e)
	})
	d.OnEditChannelMessage(func(_ context.Context, e tg.Entities, u *tg.UpdateEditChannelMessage) error {
		return message(core.EventEditedMessage, u.Message, e)
	})
	d.OnDeleteMessages(func(_ context.Context, e tg.Entities, u *tg.UpdateDeleteMessages) error {
		f.push(core.Event{Kind: core.EventDeletedMessage, DeletedIDs: u.Messages, Entities: e})
		return nil
	})
	d.OnDeleteChannelMessages(func(_ context.Context, e tg.Entities, u *tg.UpdateDeleteChannelMessages) error {
		f.push(core.Event{Kind: core.EventDeletedMessage, DeletedIDs: u.Messages, ChannelID: u.ChannelID, Entities: e})
		return nil
	})
}

// remember stores users and chats in the peer cache. It makes no requests,
// so it is safe to call from the request middleware. peers.Manager skips
// "min" users and channels, whose access hashes are not usable.
func (rt *runtime) remember(ctx context.Context, users []tg.UserClass, chats []tg.ChatClass) {
	if err := rt.peers.Apply(ctx, users, chats); err != nil {
		rt.log.Debug("save peers", "error", err)
	}
	rt.indexUsernames(users, chats)
}

// indexUsernames keeps the persistent username index up to date.
func (rt *runtime) indexUsernames(users []tg.UserClass, chats []tg.ChatClass) {
	now := time.Now()
	for _, u := range users {
		user, ok := u.(*tg.User)
		if !ok || user.Min {
			continue
		}
		for _, name := range activeUsernames(user.Username, user.Usernames) {
			rt.store.saveUsername(name, tdlibUserID(user.ID), now)
		}
	}
	for _, c := range chats {
		channel, ok := c.(*tg.Channel)
		if !ok || channel.Min {
			continue
		}
		for _, name := range activeUsernames(channel.Username, channel.Usernames) {
			rt.store.saveUsername(name, tdlibChannelID(channel.ID), now)
		}
	}
}

// startUpdates runs the updates manager of a signed-in account, once per
// runtime.
func (rt *runtime) startUpdates(userID int64) {
	rt.updatesOnce.Do(func() {
		rt.spawn(func(ctx context.Context) { rt.runUpdates(ctx, userID) })
	})
}

func (rt *runtime) runUpdates(ctx context.Context, userID int64) {
	// The peer manager must know the current user: it is the access hasher
	// of the updates manager.
	for delay := retryMin; ; delay = min(delay*2, retryMax) {
		err := rt.peers.Init(ctx)
		if err == nil {
			break
		}
		rt.log.Debug("load current user", "error", err)
		if !sleep(ctx, delay) {
			return
		}
	}
	if st, err := rt.client.FreezeState(ctx); err == nil {
		rt.acc.setFrozen(rt, st.Frozen())
	}

	for delay := retryMin; ; delay = min(delay*2, retryMax) {
		err := rt.gaps.Run(ctx, rt.api, userID, updates.AuthOptions{})
		if ctx.Err() != nil {
			return
		}
		// The manager stopped although the account is still running, e.g.
		// on a failed state load. Restart it, or events stop silently.
		rt.log.Warn("updates stopped, restarting", "error", err)
		rt.gaps.Reset()
		if !sleep(ctx, delay) {
			return
		}
	}
}

// probe fetches the current user until Telegram answers. It is used when the
// request gotd makes on connect failed for a transient reason, which would
// otherwise leave the authorization unknown until the next reconnect.
func (rt *runtime) probe() {
	if !rt.probing.CompareAndSwap(false, true) {
		return
	}
	rt.spawn(func(ctx context.Context) {
		defer rt.probing.Store(false)
		for delay := retryMin; ; delay = min(delay*2, retryMax) {
			if !sleep(ctx, delay) {
				return
			}
			self, err := rt.client.Self(ctx)
			switch {
			case err == nil:
				rt.acc.onSelf(rt, self)
				return
			case auth.IsUnauthorized(err):
				if rt.acc.onSelfError(ctx, rt, err) != nil {
					// Not inside a callback of the client, but Stop is all
					// that is needed: run does the rest.
					rt.client.Stop()
				}
				return
			}
		}
	})
}

// confirmSignedOut asks Telegram for the current user after an error said
// that the session is not authorized, and reports the user if it is, or that
// Telegram confirmed the error. Both results are empty if the client stopped
// before Telegram answered.
//
// Such an error is not always what it looks like. Requests are answered out
// of order: a request that was sent just before a login completed is refused
// with AUTH_KEY_UNREGISTERED, and when that answer is handled after the one
// of the login, gotd reports the fresh authorization as lost. This happens
// when a QR login moves to another data center, where gotd asks for the
// current user on the new connection while the login token is imported. A
// session must not be given up on such an answer, so it is asked once more.
func (rt *runtime) confirmSignedOut(ctx context.Context) (self *tg.User, signedOut bool) {
	for delay := retryMin; ; delay = min(delay*2, retryMax) {
		self, err := rt.client.Self(ctx)
		switch {
		case err == nil:
			return self, false
		case auth.IsUnauthorized(err), telegram.IsAuthLost(err):
			return nil, true
		}
		if !sleep(ctx, delay) {
			return nil, false
		}
	}
}

// sleep waits for d and reports false if ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
