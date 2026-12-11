package tgcore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/store"
)

// loginRPCTimeout bounds one request of a login.
const loginRPCTimeout = time.Minute

// login is an interactive login of one account, driven by the web UI through
// the Login* methods of the Manager.
//
// Login codes and passwords pass through the method arguments only: they are
// never stored in the login and never logged.
type login struct {
	m   *Manager
	acc *account
	// isNew: the login creates a new account, which is deleted again unless
	// the login succeeds.
	isNew bool

	// ctx ends when the login is over; it cancels requests in flight.
	ctx    context.Context
	cancel context.CancelFunc

	// op serializes the steps of the login: the Login* calls and the
	// completion of a QR flow. It is held during requests to Telegram.
	op sync.Mutex

	// mu guards the fields below; it is only held for short sections.
	mu     sync.Mutex
	status core.LoginStatus
	// over: the login is done or failed and does not change anymore.
	over bool
	rt   *runtime
	// codeHash identifies the code that was sent (not a secret by itself).
	codeHash string
	// emailCode: the code was sent to the login e-mail.
	emailCode bool
	// qr is the QR flow in progress, nil otherwise. A flow that is not the
	// current one must not touch the login.
	qr *qrFlow
	// timer cancels an idle login and later forgets a finished one.
	timer *time.Timer
}

// qrFlow is one run of the QR login.
type qrFlow struct {
	cancel context.CancelFunc
	// first is closed when the first token is shown.
	first     chan struct{}
	firstOnce sync.Once
	// done is closed when the flow has ended.
	done chan struct{}
}

func (m *Manager) newLogin(acc *account, isNew bool) *login {
	ctx, cancel := context.WithCancel(m.baseCtx)
	l := &login{
		m:      m,
		acc:    acc,
		isNew:  isNew,
		ctx:    ctx,
		cancel: cancel,
		status: core.LoginStatus{AccountID: acc.id, Step: core.LoginStepStart},
	}
	// The idle time starts when the client is connected, see connect.
	l.timer = time.AfterFunc(m.connectTimeout+m.loginIdle, l.expire)
	return l
}

// snapshot returns the current status.
func (l *login) snapshot() core.LoginStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.status
}

// update changes the status unless the login is over, and notifies.
func (l *login) update(fn func(st *core.LoginStatus)) {
	l.mu.Lock()
	if l.over {
		l.mu.Unlock()
		return
	}
	fn(&l.status)
	l.mu.Unlock()
	l.m.notify(core.NotifyLogin, l.acc.id)
}

// enter starts a step of the login: it checks that the login is at one of
// the expected steps, forgets the previous error and restarts the idle timer.
func (l *login) enter(steps ...core.LoginStep) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.over || !slices.Contains(steps, l.status.Step) {
		return fmt.Errorf("%w: the login is at step %q", core.ErrLoginState, l.status.Step)
	}
	l.status.Error, l.status.ErrorCode, l.status.RetryAfter = "", "", 0
	l.timer.Reset(l.m.loginIdle)
	return nil
}

// rpc returns the context for one request of the login: bounded, canceled
// with the login, and never slept on a flood wait.
func (l *login) rpc(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(withDirect(ctx), loginRPCTimeout)
	stop := context.AfterFunc(l.ctx, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

// reject reports a failure that does not end the login.
func (l *login) reject(f *loginFailure) {
	l.update(func(st *core.LoginStatus) {
		f.apply(st)
		if f.restart {
			resetToStart(st)
		}
	})
}

// resetToStart moves the status back to the first step.
func resetToStart(st *core.LoginStatus) {
	st.Step = core.LoginStepStart
	clearCode(st)
	clearQR(st)
	st.PasswordHint = ""
}

func clearCode(st *core.LoginStatus) {
	st.CodeType, st.CodeLength, st.NextCodeType, st.ResendAt = "", 0, "", time.Time{}
}

func clearQR(st *core.LoginStatus) {
	st.QRURL, st.QRExpires = "", time.Time{}
}

// detachQR stops the QR flow, if one runs. The flow goroutine ends on its
// own; it can no longer change the login. l.op must be held.
func (l *login) detachQR() {
	l.mu.Lock()
	flow := l.qr
	l.qr = nil
	l.mu.Unlock()
	if flow != nil {
		flow.cancel()
	}
}

// expire is called by the timer: it cancels an idle login, or forgets a
// finished one.
func (l *login) expire() {
	if !l.m.track() {
		return
	}
	defer l.m.wg.Done()

	l.mu.Lock()
	over := l.over
	l.mu.Unlock()
	if over {
		l.m.forgetLogin(l)
		return
	}
	l.end(codeExpired, "The login timed out after 10 minutes without activity. Start again.")
}

// end fails the login for good: the status moves to LoginStepFailed and the
// client is stopped. The data of a new account is deleted; an existing
// account stays, signed out. It is a no-op if the login is already over.
//
// It waits for the client to stop, so it must not be called from a callback
// of the client. It may be called with or without l.op.
func (l *login) end(code, message string) core.LoginStatus {
	l.mu.Lock()
	if l.over {
		st := l.status
		l.mu.Unlock()
		return st
	}
	l.over = true
	l.status.Step = core.LoginStepFailed
	l.status.Error, l.status.ErrorCode, l.status.RetryAfter = message, code, 0
	clearCode(&l.status)
	clearQR(&l.status)
	l.status.PasswordHint = ""
	l.codeHash = ""
	flow := l.qr
	l.qr = nil
	st := l.status
	l.timer.Reset(loginRetention)
	l.mu.Unlock()

	l.cancel()
	if flow != nil {
		flow.cancel()
	}
	l.release()
	l.m.notify(core.NotifyLogin, l.acc.id)
	return st
}

// release frees what a failed login holds: a new account is deleted, the
// client of an existing account is stopped.
func (l *login) release() {
	if l.isNew {
		l.m.dropPending(l.acc)
		return
	}
	l.acc.life.Lock()
	defer l.acc.life.Unlock()
	// Only stop the client this login runs on: the account may already have
	// been restarted, e.g. by a reload.
	l.mu.Lock()
	rt := l.rt
	l.mu.Unlock()
	if rt != nil && l.acc.current() == rt {
		l.acc.stopLocked()
	}
}

// complete finishes the login successfully.
func (l *login) complete(info core.AccountInfo) {
	l.mu.Lock()
	if l.over {
		l.mu.Unlock()
		return
	}
	l.over = true
	l.status = core.LoginStatus{AccountID: l.acc.id, Step: core.LoginStepDone, Account: &info}
	l.codeHash = ""
	l.qr = nil
	l.timer.Reset(loginRetention)
	l.mu.Unlock()
	l.cancel()
	l.m.notify(core.NotifyLogin, l.acc.id)
}

// dropPending deletes a new account whose login did not succeed.
func (m *Manager) dropPending(acc *account) {
	m.mu.Lock()
	if m.accounts[acc.id] == acc {
		delete(m.accounts, acc.id)
	}
	m.mu.Unlock()
	acc.shutdown(true)
}

// forgetLogin removes a finished login from the manager.
func (m *Manager) forgetLogin(l *login) {
	m.mu.Lock()
	if m.logins[l.acc.id] == l {
		delete(m.logins, l.acc.id)
	}
	m.mu.Unlock()
}

// loginConnectionLost is called when the client of a login stopped by itself.
func (m *Manager) loginConnectionLost(acc *account, rt *runtime) {
	m.mu.Lock()
	l := m.logins[acc.id]
	m.mu.Unlock()
	if l == nil {
		return
	}
	l.mu.Lock()
	mine := l.rt == rt
	l.mu.Unlock()
	if mine {
		l.end(codeConnection, "The connection to Telegram was lost. Start the login again.")
	}
}

func (m *Manager) login(id string) (*login, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.logins[id]
	if l == nil {
		return nil, core.ErrNoLogin
	}
	return l, nil
}

// LoginBegin implements core.Manager.
func (m *Manager) LoginBegin(ctx context.Context, accountID string) (core.LoginStatus, error) {
	if _, ok := m.netConfig(); !ok {
		return core.LoginStatus{}, core.ErrNoCredentials
	}

	m.mu.Lock()
	if m.closed || !m.started {
		m.mu.Unlock()
		return core.LoginStatus{}, errors.New("tgcore: manager is not running")
	}
	var (
		acc   *account
		isNew bool
	)
	if accountID == "" {
		// Pending logins are in m.accounts too, so they count.
		if len(m.accounts) >= core.MaxAccounts {
			m.mu.Unlock()
			return core.LoginStatus{}, core.ErrAccountLimit
		}
		id, err := m.newAccountIDLocked()
		if err != nil {
			m.mu.Unlock()
			return core.LoginStatus{}, err
		}
		acc = newAccount(m, store.AccountRecord{ID: id, CreatedAt: time.Now().UTC()}, true)
		m.accounts[id] = acc
		isNew = true
	} else {
		acc = m.accounts[accountID]
		if acc == nil {
			m.mu.Unlock()
			return core.LoginStatus{}, fmt.Errorf("%w: %q", core.ErrAccountNotFound, accountID)
		}
		isNew = acc.isPending()
		if !isNew {
			// Only a session that Telegram reported as signed out is
			// replaced: signing in over a live one would orphan it.
			if err := reloginAllowed(acc.Info()); err != nil {
				m.mu.Unlock()
				return core.LoginStatus{}, err
			}
		}
	}
	previous := m.logins[acc.id]
	l := m.newLogin(acc, isNew)
	m.logins[acc.id] = l
	m.mu.Unlock()

	if previous != nil {
		previous.supersede()
		// While it was waited for, the previous login may have finished:
		// signed the account in, or deleted the new account it was creating.
		if err := m.stillLoginable(acc, isNew); err != nil {
			l.discard()
			m.forgetLogin(l)
			return core.LoginStatus{}, err
		}
	}
	return l.connect(ctx), nil
}

// stillLoginable checks again what LoginBegin decided on before it waited
// for the login it replaces.
func (m *Manager) stillLoginable(acc *account, isNew bool) error {
	m.mu.Lock()
	registered := m.accounts[acc.id] == acc
	m.mu.Unlock()
	if !registered {
		return fmt.Errorf("%w: %q", core.ErrAccountNotFound, acc.id)
	}
	info := acc.Info()
	if isNew && !acc.isPending() {
		return fmt.Errorf("%w: account %q is already signed in", core.ErrLoginState, info.DisplayName())
	}
	if !isNew {
		return reloginAllowed(info)
	}
	return nil
}

// discard drops a login that never started.
func (l *login) discard() {
	l.mu.Lock()
	l.over = true
	l.timer.Stop()
	l.mu.Unlock()
	l.cancel()
}

// reloginAllowed reports whether an existing account may be signed in again.
func reloginAllowed(info core.AccountInfo) error {
	switch info.State {
	case core.StateAuthRequired:
		return nil
	case core.StateReady:
		return fmt.Errorf("%w: account %q is already signed in", core.ErrLoginState, info.DisplayName())
	case core.StateConnecting:
		return fmt.Errorf("%w: account %q is still connecting to Telegram; a new login is only needed "+
			"when the account is signed out", core.ErrLoginState, info.DisplayName())
	}
	return fmt.Errorf("%w: account %q is not running (%s); fix that first, a new login is only needed "+
		"when the account is signed out", core.ErrLoginState, info.DisplayName(), info.Error)
}

func (m *Manager) newAccountIDLocked() (string, error) {
	for range 16 {
		id, err := store.NewAccountID()
		if err != nil {
			return "", err
		}
		if _, used := m.accounts[id]; used {
			continue
		}
		if _, stored := m.store.Account(id); stored {
			continue
		}
		return id, nil
	}
	return "", errors.New("tgcore: could not allocate an account id")
}

// supersede ends a login that is replaced by a new one for the same account.
// The account and its data are left to the new login.
func (l *login) supersede() {
	l.mu.Lock()
	if l.over {
		l.mu.Unlock()
		return
	}
	l.over = true
	l.status.Step = core.LoginStepFailed
	l.status.Error, l.status.ErrorCode = "The login was restarted.", codeCanceled
	flow := l.qr
	l.qr = nil
	l.timer.Stop()
	l.mu.Unlock()
	l.cancel()
	if flow != nil {
		flow.cancel()
	}
	// Wait for a step in flight, so that it cannot touch the new client.
	l.op.Lock()
	l.op.Unlock() //nolint:staticcheck // the lock is only taken to wait
}

// connect starts a fresh client for the login and waits until it is
// connected. On failure the login ends with LoginStepFailed.
func (l *login) connect(ctx context.Context) core.LoginStatus {
	l.op.Lock()
	defer l.op.Unlock()

	acc := l.acc
	acc.life.Lock()
	acc.stopLocked()
	// A login always starts on a new session: the old one is signed out (an
	// existing account) or belongs to an abandoned attempt.
	err := acc.session.remove()
	var rt *runtime
	if err == nil {
		rt, err = acc.startLocked(true)
	}
	acc.life.Unlock()
	if err != nil {
		acc.log.Warn("start login client", "error", err)
		if info := acc.Info(); info.State == core.StateError && info.Error != "" {
			return l.end(codeInternal, info.Error)
		}
		return l.end(codeInternal, "The login could not be started. See the tgmcp log for details.")
	}
	l.mu.Lock()
	l.rt = rt
	l.mu.Unlock()

	timer := time.NewTimer(l.m.connectTimeout)
	defer timer.Stop()
	const hint = " Check the network and the proxy setting, then try again."
	select {
	case <-rt.connected:
	case <-rt.done:
		return l.end(codeConnection, "Could not connect to Telegram."+hint)
	case <-timer.C:
		return l.end(codeTimeout, "Could not connect to Telegram in time."+hint)
	case <-ctx.Done():
		return l.end(codeCanceled, "The login was canceled before Telegram was reached.")
	case <-l.ctx.Done():
		return l.snapshot()
	}
	l.mu.Lock()
	if !l.over {
		l.timer.Reset(l.m.loginIdle)
	}
	l.mu.Unlock()
	l.m.notify(core.NotifyLogin, acc.id)
	return l.snapshot()
}

// step runs one step of a login under its lock.
func (m *Manager) step(id string, steps []core.LoginStep, fn func(l *login, rt *runtime)) (core.LoginStatus, error) {
	l, err := m.login(id)
	if err != nil {
		return core.LoginStatus{}, err
	}
	l.op.Lock()
	defer l.op.Unlock()
	if err := l.enter(steps...); err != nil {
		return core.LoginStatus{}, err
	}
	l.mu.Lock()
	rt := l.rt
	l.mu.Unlock()
	if rt == nil {
		return core.LoginStatus{}, fmt.Errorf("%w: the login is still connecting to Telegram", core.ErrLoginState)
	}
	fn(l, rt)
	return l.snapshot(), nil
}

// LoginSendCode implements core.Manager.
func (m *Manager) LoginSendCode(ctx context.Context, accountID, phone string) (core.LoginStatus, error) {
	steps := []core.LoginStep{core.LoginStepStart, core.LoginStepCode, core.LoginStepQR}
	return m.step(accountID, steps, func(l *login, rt *runtime) {
		l.detachQR()
		phone := normalizePhone(phone)
		if len(phone) < 5 || len(phone) > 15 {
			f := classifyRPCError(&tgerr.Error{Code: 400, Type: "PHONE_NUMBER_INVALID"})
			f.restart = true
			l.reject(f)
			return
		}
		rctx, done := l.rpc(ctx)
		sent, err := rt.auth().SendCode(rctx, phone, auth.SendCodeOptions{})
		done()
		if err != nil {
			f := classifyLoginError(err)
			// No code is pending anymore, whatever the step was.
			f.restart = true
			l.reject(f)
			return
		}
		l.codeSent(ctx, rt, phone, sent)
	})
}

// LoginResendCode implements core.Manager.
func (m *Manager) LoginResendCode(ctx context.Context, accountID string) (core.LoginStatus, error) {
	return m.step(accountID, []core.LoginStep{core.LoginStepCode}, func(l *login, rt *runtime) {
		l.mu.Lock()
		phone, hash, next := l.status.Phone, l.codeHash, l.status.NextCodeType
		l.mu.Unlock()
		if next == "" {
			l.reject(&loginFailure{
				code:    codeResendUnavailable,
				message: "Telegram offers no other way to send the code. Wait for it, or start again and use the QR login.",
			})
			return
		}
		rctx, done := l.rpc(ctx)
		sent, err := rt.auth().ResendCode(rctx, phone, hash)
		done()
		if err != nil {
			l.reject(classifyLoginError(err))
			return
		}
		l.codeSent(ctx, rt, phone, sent)
	})
}

// codeSent handles the answer to a code request.
func (l *login) codeSent(ctx context.Context, rt *runtime, phone string, sent tg.AuthSentCodeClass) {
	code, authorization, failure := mapSentCode(sent, time.Now())
	switch {
	case failure != nil:
		l.reject(failure)
	case authorization != nil:
		l.finish(ctx, rt, authorization.User)
	default:
		l.mu.Lock()
		l.codeHash, l.emailCode = code.hash, code.email
		l.mu.Unlock()
		l.update(func(st *core.LoginStatus) {
			st.Step, st.Phone = core.LoginStepCode, phone
			code.apply(st)
			clearQR(st)
			st.PasswordHint = ""
		})
	}
}

// LoginSubmitCode implements core.Manager.
func (m *Manager) LoginSubmitCode(ctx context.Context, accountID, code string) (core.LoginStatus, error) {
	return m.step(accountID, []core.LoginStep{core.LoginStepCode}, func(l *login, rt *runtime) {
		code := strings.TrimSpace(code)
		if code == "" {
			l.reject(&loginFailure{code: "PHONE_CODE_EMPTY", message: "Enter the code."})
			return
		}
		l.mu.Lock()
		req := &tg.AuthSignInRequest{PhoneNumber: l.status.Phone, PhoneCodeHash: l.codeHash}
		email := l.emailCode
		l.mu.Unlock()
		if email {
			req.SetEmailVerification(&tg.EmailVerificationCode{Code: code})
		} else {
			req.SetPhoneCode(code)
		}

		rctx, done := l.rpc(ctx)
		res, err := rt.api.AuthSignIn(rctx, req)
		done()
		switch {
		case isPasswordNeeded(err):
			l.passwordNeeded(ctx, rt)
		case err != nil:
			l.reject(classifyLoginError(err))
		default:
			authorization, ok := res.(*tg.AuthAuthorization)
			if !ok {
				l.reject(signUpFailure())
				return
			}
			l.finish(ctx, rt, authorization.User)
		}
	})
}

// passwordNeeded moves the login to the 2FA password step.
func (l *login) passwordNeeded(ctx context.Context, rt *runtime) {
	hint := ""
	rctx, done := l.rpc(ctx)
	if pwd, err := rt.api.AccountGetPassword(rctx); err == nil {
		hint = pwd.Hint
	}
	done()
	l.update(func(st *core.LoginStatus) {
		st.Step, st.PasswordHint = core.LoginStepPassword, hint
		clearCode(st)
		clearQR(st)
	})
}

// LoginSubmitPassword implements core.Manager.
func (m *Manager) LoginSubmitPassword(ctx context.Context, accountID, password string) (core.LoginStatus, error) {
	return m.step(accountID, []core.LoginStep{core.LoginStepPassword}, func(l *login, rt *runtime) {
		if password == "" {
			l.reject(&loginFailure{code: "PASSWORD_HASH_INVALID", message: "Enter the password."})
			return
		}
		rctx, done := l.rpc(ctx)
		authorization, err := rt.auth().Password(rctx, password)
		done()
		if err != nil {
			l.reject(classifyLoginError(err))
			return
		}
		l.finish(ctx, rt, authorization.User)
	})
}

// LoginStartQR implements core.Manager.
func (m *Manager) LoginStartQR(ctx context.Context, accountID string) (core.LoginStatus, error) {
	steps := []core.LoginStep{core.LoginStepStart, core.LoginStepCode, core.LoginStepQR}
	var flow *qrFlow
	st, err := m.step(accountID, steps, func(l *login, rt *runtime) {
		l.detachQR()
		// A signal left over from an earlier flow would end this one early.
		select {
		case <-rt.qrSignal:
		default:
		}
		if !m.track() {
			return
		}
		qctx, cancel := context.WithCancel(withDirect(l.ctx))
		flow = &qrFlow{cancel: cancel, first: make(chan struct{}), done: make(chan struct{})}
		l.mu.Lock()
		l.qr = flow
		l.mu.Unlock()
		go func() {
			defer m.wg.Done()
			defer cancel()
			l.runQR(qctx, rt, flow)
		}()
	})
	if err != nil || flow == nil {
		return st, err
	}

	// Outside the step lock: the flow needs it to finish, which can happen
	// before the first token, e.g. when the token was accepted earlier.
	l, err := m.login(accountID)
	if err != nil {
		return st, nil
	}
	select {
	case <-flow.first:
	case <-flow.done:
	case <-ctx.Done():
	}
	return l.snapshot(), nil
}

// runQR runs one QR flow: it keeps the token in the status fresh until the
// code is scanned, the flow is replaced, or it fails.
func (l *login) runQR(ctx context.Context, rt *runtime, flow *qrFlow) {
	defer close(flow.done)

	qr := qrlogin.NewQR(rt.api, rt.cfg.apiID, rt.cfg.apiHash, qrlogin.Options{Migrate: rt.client.MigrateTo})
	authorization, err := qr.Auth(ctx, rt.qrSignal, func(_ context.Context, token qrlogin.Token) error {
		l.mu.Lock()
		if l.qr != flow || l.over {
			l.mu.Unlock()
			return context.Canceled
		}
		st := &l.status
		st.Step = core.LoginStepQR
		st.QRURL, st.QRExpires = token.URL(), token.Expires()
		clearCode(st)
		st.Phone, st.PasswordHint = "", ""
		l.codeHash = ""
		// A refreshed token is not activity of the user: a QR code that
		// nobody scans still times out.
		l.mu.Unlock()
		flow.firstOnce.Do(func() { close(flow.first) })
		l.m.notify(core.NotifyLogin, l.acc.id)
		return nil
	})

	// The outcome is a step of the login like any other.
	l.op.Lock()
	defer l.op.Unlock()
	l.mu.Lock()
	current := l.qr == flow && !l.over
	if current {
		l.qr = nil
		l.status.Error, l.status.ErrorCode, l.status.RetryAfter = "", "", 0
	}
	l.mu.Unlock()
	if !current {
		return
	}
	switch {
	case err == nil:
		l.finish(l.ctx, rt, authorization.User)
	case isPasswordNeeded(err):
		l.passwordNeeded(l.ctx, rt)
	default:
		f := classifyLoginError(err)
		f.restart = true
		l.reject(f)
	}
}

// finish completes the login after Telegram authorized the session: it
// checks whose account it is, stores it and marks it ready.
func (l *login) finish(ctx context.Context, rt *runtime, user tg.UserClass) {
	self, ok := user.(*tg.User)
	if !ok || self.ID == 0 {
		rctx, done := l.rpc(ctx)
		fetched, err := rt.client.Self(rctx)
		done()
		if err != nil {
			l.acc.log.Warn("load profile after login", "error", err)
			logOut(context.WithoutCancel(ctx), rt)
			l.end(codeInternal, "Signed in, but the profile could not be loaded. Start the login again.")
			return
		}
		self = fetched
	}

	m := l.m
	m.finishMu.Lock()
	defer m.finishMu.Unlock()

	if !l.isNew {
		if rec := l.acc.record(); rec.UserID != 0 && rec.UserID != self.ID {
			logOut(context.WithoutCancel(ctx), rt)
			l.end(codeAccountMismatch, "You signed in as a different Telegram user than this account belongs to. "+
				"To use another Telegram user, remove this account and add a new one.")
			return
		}
	}
	if other := m.accountByUser(self.ID, l.acc); other != nil {
		logOut(context.WithoutCancel(ctx), rt)
		l.end(codeAccountExists, fmt.Sprintf("%s: it is account %q.", capitalize(core.ErrAccountExists.Error()),
			other.Info().DisplayName()))
		return
	}
	if err := l.acc.adopt(rt, self); err != nil {
		l.acc.log.Warn("save account after login", "error", err)
		logOut(context.WithoutCancel(ctx), rt)
		message := "Signed in, but the account could not be saved. See the tgmcp log for details."
		if errors.Is(err, core.ErrAccountLimit) {
			message = capitalize(core.ErrAccountLimit.Error()) + "."
		}
		l.end(codeInternal, message)
		return
	}
	l.complete(l.acc.Info())
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// LoginStatus implements core.Manager.
func (m *Manager) LoginStatus(accountID string) (core.LoginStatus, error) {
	l, err := m.login(accountID)
	if err != nil {
		return core.LoginStatus{}, err
	}
	return l.snapshot(), nil
}

// LoginCancel implements core.Manager.
func (m *Manager) LoginCancel(_ context.Context, accountID string) error {
	l, err := m.login(accountID)
	if err != nil {
		return err
	}
	l.end(codeCanceled, "The login was canceled.")
	l.mu.Lock()
	l.timer.Stop()
	l.mu.Unlock()
	m.forgetLogin(l)
	m.notify(core.NotifyLogin, accountID)
	return nil
}
