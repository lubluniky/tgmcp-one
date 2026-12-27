package tgcore

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/session"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgtest"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/store"
)

// raceUserID and racePhone are the Telegram user of the tests in this file.
const (
	raceUserID = 1001
	racePhone  = "15550000001"
)

// loginPoints runs code of a test at the points of a login: see
// Manager.loginHook.
type loginPoints struct {
	mu  sync.Mutex
	fns map[string]func()
}

// hookLogins installs the hook. It must be called before the manager is
// started, so that no goroutine of the manager reads the hook while it is set.
func hookLogins(m *Manager) *loginPoints {
	p := &loginPoints{fns: map[string]func(){}}
	m.loginHook = func(point string) {
		p.mu.Lock()
		fn := p.fns[point]
		delete(p.fns, point)
		p.mu.Unlock()
		if fn != nil {
			fn()
		}
	}
	return p
}

// at runs fn the next time a login reaches the point.
func (p *loginPoints) at(point string, fn func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fns[point] = fn
}

// logBuffer collects the log of a manager.
type logBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// captureLog makes the manager log into the returned buffer. It must be
// called before the manager is started.
func captureLog(m *Manager) *logBuffer {
	buf := &logBuffer{}
	m.log = slog.New(slog.NewTextHandler(buf, nil))
	return buf
}

// sessionLeftWarning is a part of the warning about a session that could not
// be terminated: it names where the user finds the session.
const sessionLeftWarning = "Telegram > Settings > Devices"

// rawAccount returns the account object, also of a login in progress.
func (e *testEnv) rawAccount(id string) *account {
	e.t.Helper()
	e.m.mu.Lock()
	defer e.m.mu.Unlock()
	acc := e.m.accounts[id]
	require.NotNil(e.t, acc)
	return acc
}

// hasClient reports whether a client of the account runs. Tests assert on
// this instead of on the runtime: a failed assertion would print all of it.
func hasClient(acc *account) bool { return acc.current() != nil }

// signOut terminates the sessions of the user on the server and waits until
// the account has noticed.
func (e *testEnv) signOut(id string, userID int64) {
	e.t.Helper()
	acc, err := e.m.Account(id)
	require.NoError(e.t, err)
	e.tg.revoke(userID)
	_, _ = acc.API().UpdatesGetState(testCtx(e.t))
	eventually(e.t, "the account to need a login", func() bool { return e.accountState(id) == core.StateAuthRequired })
}

// ready waits until the account is ready. gotd reports the connection from a
// goroutine of its own, so the account of a finished login can still be
// connecting for a moment: the answer to the login may arrive first.
func (e *testEnv) ready(id string) {
	e.t.Helper()
	eventually(e.t, "the account to be ready", func() bool { return e.accountState(id) == core.StateReady })
}

// sessionSaved waits until gotd has saved the session of the account, so that
// what a test does next does not depend on when that happens.
func (e *testEnv) sessionSaved(id string) []byte {
	e.t.Helper()
	var data []byte
	eventually(e.t, "the session to be saved", func() bool {
		var err error
		data, err = os.ReadFile(e.paths.SessionFile(id))
		return err == nil && len(data) > 0
	})
	return data
}

// sessionWithoutUser decodes a session file and leaves out the user. gotd
// asks who the user is when it connects, and adds the user to the file only
// if that answer comes after the login: a test cannot wait for it.
func sessionWithoutUser(t *testing.T, file []byte) session.Data {
	t.Helper()
	var saved struct{ Data session.Data }
	require.NoError(t, json.Unmarshal(file, &saved))
	require.NotEmpty(t, saved.Data.AuthKey)
	saved.Data.UserID, saved.Data.Bot = 0, false
	return saved.Data
}

// gone reports whether nothing is left at the path.
func gone(path string) bool {
	_, err := os.Stat(path)
	return os.IsNotExist(err)
}

// impatient runs fn with a manager that gives up on a stopping client almost
// at once. Only fn sees the short timeout: a client that stops normally may
// take longer than that on a loaded machine.
func (e *testEnv) impatient(fn func()) {
	saved := e.m.stopTimeout
	e.m.stopTimeout = 100 * time.Millisecond
	defer func() { e.m.stopTimeout = saved }()
	fn()
}

// holdClient makes the client of a runtime refuse to stop: the runtime waits
// for a goroutine that ignores the stop, like a client that hangs while it
// closes. The returned function lets it stop.
func holdClient(t *testing.T, rt *runtime) (release func()) {
	t.Helper()
	require.NotNil(t, rt)
	held, gate := make(chan struct{}), make(chan struct{})
	rt.spawn(func(context.Context) {
		close(held)
		<-gate
	})
	select {
	case <-held:
	case <-time.After(10 * time.Second):
		t.Fatal("the client has stopped already")
	}
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	// Registered after the Close of the manager, so it runs before it.
	t.Cleanup(release)
	return release
}

// A call that ends a login while it is being completed.
type loginEnder func(env *testEnv, id string) error

var (
	endByCancel  loginEnder = func(env *testEnv, id string) error { return env.m.LoginCancel(context.Background(), id) }
	endByRemoval loginEnder = func(env *testEnv, id string) error { return env.m.RemoveAccount(context.Background(), id) }
	endByReload  loginEnder = func(env *testEnv, _ string) error { return env.m.Reload(context.Background()) }
	endByRestart loginEnder = func(env *testEnv, id string) error {
		_, err := env.m.LoginBegin(context.Background(), id)
		return err
	}
)

// codeLogin starts a login of the test user, as a new account or again on an
// existing one that is signed out, and takes it to the step that waits for
// the code.
func codeLogin(t *testing.T, existing bool) (env *testEnv, points *loginPoints, id string) {
	t.Helper()
	env = newTestEnv(t)
	points = hookLogins(env.m)
	env.start()
	ctx := testCtx(t)
	user := testUser(raceUserID, racePhone)
	env.tg.setAccount(racePhone, fakeAccount{code: "12345", user: user})
	if existing {
		id = env.signIn(racePhone, user)
		env.signOut(id, raceUserID)
	}

	st, err := env.m.LoginBegin(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepStart, st.Step, st.Error)
	id = st.AccountID
	st, err = env.m.LoginSendCode(ctx, id, racePhone)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepCode, st.Step, st.Error)
	env.sessionSaved(id)
	return env, points, id
}

// raceLogin signs the test user in, as a new account or again on an existing
// one that is signed out, and makes end arrive exactly when the login has
// reached the point. It returns the status that the last step of the login
// returned and the result of end, after both have returned.
func raceLogin(t *testing.T, existing bool, point string, end loginEnder) (env *testEnv, id string, st core.LoginStatus, endErr error) {
	t.Helper()
	env, points, id := codeLogin(t, existing)
	ctx := testCtx(t)
	l, err := env.m.login(id)
	require.NoError(t, err)

	ended := make(chan error, 1)
	waits := make(chan struct{})
	points.at(hookEndWaits, func() { close(waits) })
	points.at(point, func() {
		go func() { ended <- end(env, id) }()
		switch point {
		case hookAuthorized:
			// The call has marked the login as failed and waits for this step.
			eventually(t, "the login to be ended", func() bool { return l.snapshot().Step == core.LoginStepFailed })
		case hookCommitted:
			// The call has found that it is too late and waits for this step.
			// If it returns instead, it went on beside the step: the test then
			// fails on what it finds afterwards.
			select {
			case <-waits:
			case err := <-ended:
				ended <- err
			case <-time.After(30 * time.Second):
				t.Error("the call that ends the login neither waits nor returns")
			}
		}
	})
	st, err = env.m.LoginSubmitCode(ctx, id, "12345")
	require.NoError(t, err)
	select {
	case endErr = <-ended:
	case <-time.After(30 * time.Second):
		t.Fatal("the call that ends the login did not return")
	}
	return env, id, st, endErr
}

// signInAgain completes a login of the test user on the account, or on a new
// account with an empty id.
func (e *testEnv) signInAgain(id string) string {
	e.t.Helper()
	ctx := testCtx(e.t)
	st, err := e.m.LoginBegin(ctx, id)
	require.NoError(e.t, err)
	require.Equal(e.t, core.LoginStepStart, st.Step, st.Error)
	st, err = e.m.LoginSendCode(ctx, st.AccountID, racePhone)
	require.NoError(e.t, err)
	require.Equal(e.t, core.LoginStepCode, st.Step, st.Error)
	st, err = e.m.LoginSubmitCode(ctx, st.AccountID, "12345")
	require.NoError(e.t, err)
	require.Equal(e.t, core.LoginStepDone, st.Step, st.Error)
	e.ready(st.AccountID)
	return st.AccountID
}

// A login can be ended from outside at any moment: canceled, timed out,
// replaced, or its account removed. When that happens after Telegram
// authorized the session and before the account is stored, the login fails
// as a whole: nothing is stored for a new account, an existing account stays
// signed out, and the session is logged out again, because it would otherwise
// stay in the list of devices of the user with nothing left of it here.
func TestLoginEndedAfterTelegramAuthorizedIt(t *testing.T) {
	t.Run("new account, canceled", func(t *testing.T) {
		env, id, st, err := raceLogin(t, false, hookAuthorized, endByCancel)
		require.NoError(t, err)
		require.Equal(t, core.LoginStepFailed, st.Step)
		require.Equal(t, codeCanceled, st.ErrorCode)
		require.Nil(t, st.Account)

		_, stored := env.store.Account(id)
		require.False(t, stored, "the record of an account that was never listed stays in the state file")
		require.Empty(t, env.m.Accounts())
		require.NoDirExists(t, env.accountDir(id))
		require.Zero(t, env.tg.authorizedSessions(raceUserID), "the session that Telegram authorized is not logged out")
		require.Equal(t, 1, env.tg.count("auth.logOut"))

		// Nothing is left that would count as an account or as this user.
		env.signInAgain("")
		require.Len(t, env.m.Accounts(), 1)
	})

	t.Run("new account, login restarted", func(t *testing.T) {
		env, id, st, err := raceLogin(t, false, hookAuthorized, endByRestart)
		require.NoError(t, err)
		require.Equal(t, core.LoginStepFailed, st.Step)

		// The new login took over the account, on a session of its own.
		st, err = env.m.LoginStatus(id)
		require.NoError(t, err)
		require.Equal(t, core.LoginStepStart, st.Step, st.Error)
		_, stored := env.store.Account(id)
		require.False(t, stored)
		require.Zero(t, env.tg.authorizedSessions(raceUserID), "the session of the replaced login is not logged out")
		require.NoError(t, env.m.LoginCancel(context.Background(), id))
		require.NoDirExists(t, env.accountDir(id))
	})

	t.Run("existing account, canceled", func(t *testing.T) {
		env, id, st, err := raceLogin(t, true, hookAuthorized, endByCancel)
		require.NoError(t, err)
		require.Equal(t, core.LoginStepFailed, st.Step)

		acc := env.rawAccount(id)
		info := acc.Info()
		require.Equal(t, core.StateAuthRequired, info.State, "the account stays, signed out")
		require.NotEmpty(t, info.Error)
		require.ErrorIs(t, acc.Ready(), core.ErrNotReady)
		require.False(t, hasClient(acc))
		require.Zero(t, env.tg.authorizedSessions(raceUserID), "the session that Telegram authorized is not logged out")
		rec, stored := env.store.Account(id)
		require.True(t, stored)
		require.Equal(t, int64(raceUserID), rec.UserID)

		require.Equal(t, id, env.signInAgain(id))
		require.Equal(t, 1, env.tg.authorizedSessions(raceUserID))
	})

	t.Run("existing account, removed", func(t *testing.T) {
		env, id, st, err := raceLogin(t, true, hookAuthorized, endByRemoval)
		require.NoError(t, err)
		require.Equal(t, core.LoginStepFailed, st.Step)

		require.Empty(t, env.m.Accounts())
		_, stored := env.store.Account(id)
		require.False(t, stored)
		require.NoDirExists(t, env.accountDir(id))
		require.Zero(t, env.tg.authorizedSessions(raceUserID), "the session that Telegram authorized is not logged out")
	})
}

// loseAnswers makes the fake Telegram authorize the session on a request
// that signs in, and never answer it, as when the answer gets lost on the
// way. The channel is closed when the first session is authorized like that;
// restore brings the usual answers back.
func (e *testEnv) loseAnswers(typeID uint32, usual func(*tgtest.Server, *tgtest.Request) error, user *tg.User) (authorized <-chan struct{}, restore func()) {
	first := make(chan struct{})
	var once sync.Once
	handlers := e.tg.cluster.Common()
	handlers.HandleFunc(typeID, func(_ *tgtest.Server, req *tgtest.Request) error {
		e.tg.authorize(req, user)
		once.Do(func() { close(first) })
		return nil
	})
	return first, func() { handlers.HandleFunc(typeID, usual) }
}

// wait fails the test unless the channel is closed soon.
func wait(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(30 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// The answer to a sign-in can get lost: the login is ended while the request
// is on its way, and Telegram has authorized the session all the same. Nobody
// would ever learn of that session, so a login that is ended from outside
// after it sent such a request, and before it saw the answer, logs out.
func TestLoginEndedWhileTheSignInIsOnItsWay(t *testing.T) {
	// cutOff ends the login when Telegram has authorized the session and the
	// login does not know. It returns the status the sign-in step returned.
	cutOff := func(t *testing.T, existing bool, end loginEnder) (*testEnv, string, core.LoginStatus) {
		t.Helper()
		env, _, id := codeLogin(t, existing)
		authorized, restore := env.loseAnswers(tg.AuthSignInRequestTypeID, env.tg.signIn, testUser(raceUserID, racePhone))
		var st core.LoginStatus
		submitted := make(chan struct{})
		go func() {
			defer close(submitted)
			st, _ = env.m.LoginSubmitCode(context.Background(), id, "12345")
		}()
		wait(t, "the sign-in to reach Telegram", authorized)
		require.Equal(t, 1, env.tg.authorizedSessions(raceUserID))

		require.NoError(t, end(env, id))
		restore()
		wait(t, "the sign-in step to return", submitted)
		require.Equal(t, 1, env.tg.count("auth.logOut"))
		require.Zero(t, env.tg.authorizedSessions(raceUserID), "the session that Telegram authorized is not logged out")
		return env, id, st
	}

	t.Run("new account, canceled", func(t *testing.T) {
		env, id, st := cutOff(t, false, endByCancel)
		require.Equal(t, core.LoginStepFailed, st.Step)
		require.Equal(t, codeCanceled, st.ErrorCode)
		_, stored := env.store.Account(id)
		require.False(t, stored)
		require.Empty(t, env.m.Accounts())
		require.NoDirExists(t, env.accountDir(id))

		env.signInAgain("")
		require.Len(t, env.m.Accounts(), 1)
	})

	t.Run("new account, login restarted", func(t *testing.T) {
		env, id, _ := cutOff(t, false, endByRestart)
		st, err := env.m.LoginStatus(id)
		require.NoError(t, err)
		require.Equal(t, core.LoginStepStart, st.Step, st.Error)
		require.NoError(t, env.m.LoginCancel(context.Background(), id))
		require.NoDirExists(t, env.accountDir(id))
		require.Equal(t, 1, env.tg.count("auth.logOut"), "the new login sent no sign-in and has nothing to log out")
	})

	t.Run("existing account, removed", func(t *testing.T) {
		env, id, _ := cutOff(t, true, endByRemoval)
		require.Empty(t, env.m.Accounts())
		_, stored := env.store.Account(id)
		require.False(t, stored)
		require.NoDirExists(t, env.accountDir(id))
	})

	// The same with the QR login: the code is scanned, and the login is
	// canceled before it has asked Telegram about it and got the answer.
	t.Run("QR code scanned, canceled", func(t *testing.T) {
		env := newTestEnv(t)
		env.start()
		ctx := testCtx(t)
		st, err := env.m.LoginBegin(ctx, "")
		require.NoError(t, err)
		require.Equal(t, core.LoginStepStart, st.Step, st.Error)
		id := st.AccountID
		st, err = env.m.LoginStartQR(ctx, id)
		require.NoError(t, err)
		require.Equal(t, core.LoginStepQR, st.Step, st.Error)

		authorized, _ := env.loseAnswers(tg.AuthExportLoginTokenRequestTypeID, env.tg.exportLoginToken, testUser(raceUserID, racePhone))
		env.tg.pushToAll(&tg.UpdateLoginToken{})
		wait(t, "the login to ask for the scanned token", authorized)
		require.NoError(t, env.m.LoginCancel(ctx, id))

		require.Equal(t, 1, env.tg.count("auth.logOut"))
		require.Zero(t, env.tg.authorizedSessions(raceUserID), "the session that Telegram authorized is not logged out")
		require.Empty(t, env.m.Accounts())
		require.NoDirExists(t, env.accountDir(id))
	})
}

// A login that never asked Telegram to sign it in has no session to log out,
// whatever ends it.
func TestLoginEndedBeforeASignInLogsNothingOut(t *testing.T) {
	env, _, id := codeLogin(t, false)
	require.NoError(t, env.m.LoginCancel(context.Background(), id))
	require.NoDirExists(t, env.accountDir(id))
	require.Zero(t, env.tg.count("auth.logOut"))
}

// Once a login has begun to store its account it is too late to end it: the
// login completes, the account stays and its client keeps running. A call
// that would end the login waits for that and then deals with the account
// that exists now.
func TestLoginEndedWhileItStoresTheAccount(t *testing.T) {
	// signedIn checks that the account is there and usable.
	signedIn := func(t *testing.T, env *testEnv, id string) {
		t.Helper()
		rec, stored := env.store.Account(id)
		require.True(t, stored)
		require.Equal(t, int64(raceUserID), rec.UserID)
		require.DirExists(t, env.accountDir(id))
		eventually(t, "the account to be ready", func() bool { return env.accountState(id) == core.StateReady })
		acc := env.rawAccount(id)
		require.NoError(t, acc.Ready())
		require.True(t, hasClient(acc), "the account is ready without a client")
		users, err := acc.API().UsersGetUsers(testCtx(t), []tg.InputUserClass{&tg.InputUserSelf{}})
		require.NoError(t, err)
		require.Len(t, users, 1)
		require.Equal(t, 1, env.tg.authorizedSessions(raceUserID))
		require.Zero(t, env.tg.count("auth.logOut"))
	}

	t.Run("new account, canceled", func(t *testing.T) {
		env, id, st, err := raceLogin(t, false, hookCommitted, endByCancel)
		require.NoError(t, err)
		require.Equal(t, core.LoginStepDone, st.Step, st.Error)
		require.NotNil(t, st.Account)
		require.Equal(t, int64(raceUserID), st.Account.UserID)
		signedIn(t, env, id)
		require.Len(t, env.m.Accounts(), 1)
		_, err = env.m.LoginStatus(id)
		require.ErrorIs(t, err, core.ErrNoLogin, "the canceled login is forgotten")
	})

	t.Run("new account, login restarted", func(t *testing.T) {
		env, id, st, err := raceLogin(t, false, hookCommitted, endByRestart)
		require.ErrorIs(t, err, core.ErrLoginState, "a signed-in account needs no login")
		require.Equal(t, core.LoginStepDone, st.Step, st.Error)
		signedIn(t, env, id)
	})

	t.Run("new account, settings reloaded", func(t *testing.T) {
		env, id, st, err := raceLogin(t, false, hookCommitted, endByReload)
		require.NoError(t, err)
		require.Equal(t, core.LoginStepDone, st.Step, st.Error)
		// The reload restarted the account like any other.
		signedIn(t, env, id)
	})

	t.Run("existing account, canceled", func(t *testing.T) {
		env, id, st, err := raceLogin(t, true, hookCommitted, endByCancel)
		require.NoError(t, err)
		require.Equal(t, core.LoginStepDone, st.Step, st.Error)
		signedIn(t, env, id)
	})

	t.Run("existing account, removed", func(t *testing.T) {
		env, id, st, err := raceLogin(t, true, hookCommitted, endByRemoval)
		require.NoError(t, err)
		require.Equal(t, core.LoginStepDone, st.Step, st.Error)

		// The removal found a signed-in account and removed it as such.
		require.Empty(t, env.m.Accounts())
		_, stored := env.store.Account(id)
		require.False(t, stored)
		require.NoDirExists(t, env.accountDir(id))
		require.Zero(t, env.tg.authorizedSessions(raceUserID))
		require.Equal(t, 1, env.tg.count("auth.logOut"))
	})
}

// A client that does not stop in time keeps running for a while. A settings
// reload must not start the next client beside it: both would use the same
// authorization key. The account says so and starts by itself when the
// client has exited.
func TestReloadWaitsForAClientThatDoesNotStop(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	ctx := testCtx(t)
	id := env.signIn(racePhone, testUser(raceUserID, racePhone))
	acc := env.rawAccount(id)
	before := env.sessionSaved(id)
	rt := acc.current()
	release := holdClient(t, rt)

	env.impatient(func() { require.NoError(t, env.m.Reload(ctx)) })
	require.False(t, hasClient(acc), "a second client was started beside the one that still stops")
	info := acc.Info()
	require.Equal(t, core.StateConnecting, info.State)
	require.Equal(t, msgStillStopping, info.Error)
	require.ErrorIs(t, acc.Ready(), core.ErrNotReady)

	// Another reload does not wait for the same client again.
	start := time.Now()
	require.NoError(t, env.m.Reload(ctx))
	require.Less(t, time.Since(start), stopTimeout/2)
	require.False(t, hasClient(acc))
	require.Equal(t, msgStillStopping, acc.Info().Error)
	now, err := os.ReadFile(env.paths.SessionFile(id))
	require.NoError(t, err)
	require.Equal(t, sessionWithoutUser(t, before), sessionWithoutUser(t, now), "the session was touched")

	release()
	eventually(t, "the account to start again", func() bool { return env.accountState(id) == core.StateReady })
	require.True(t, hasClient(acc))
	require.NotSame(t, rt, acc.current())
	require.Empty(t, acc.Info().Error)
	require.Equal(t, 1, env.tg.authorizedSessions(raceUserID))
	require.Zero(t, env.tg.count("auth.logOut"))
}

// A login starts on a new session and a new client. While the previous
// client of the account has not stopped, the login is refused and nothing is
// touched: the session file may still be written by that client.
func TestLoginIsRefusedWhileThePreviousClientStops(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	ctx := testCtx(t)
	user := testUser(raceUserID, racePhone)
	env.tg.setAccount(racePhone, fakeAccount{code: "12345", user: user})
	id := env.signIn(racePhone, user)
	env.signOut(id, raceUserID)
	acc := env.rawAccount(id)

	st, err := env.m.LoginBegin(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepStart, st.Step, st.Error)
	session := env.sessionSaved(id)
	rt := acc.current()
	release := holdClient(t, rt)

	// Starting the login again needs the client of the first attempt to stop.
	env.impatient(func() { st, err = env.m.LoginBegin(ctx, id) })
	require.NoError(t, err, "the reason is in the status")
	require.Equal(t, core.LoginStepFailed, st.Step)
	require.Equal(t, msgLoginStillStopping, st.Error)
	require.False(t, hasClient(acc), "a second client was started beside the one that still stops")
	now, err := os.ReadFile(env.paths.SessionFile(id))
	require.NoError(t, err)
	require.Equal(t, session, now, "the session was touched")
	require.Equal(t, core.StateAuthRequired, env.accountState(id))

	// Still refused, and without waiting for the same client again.
	start := time.Now()
	st, err = env.m.LoginBegin(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepFailed, st.Step)
	require.Less(t, time.Since(start), stopTimeout/2)

	release()
	<-rt.done
	require.Equal(t, id, env.signInAgain(id))
	require.Equal(t, 1, env.tg.authorizedSessions(raceUserID))
}

// The files of a removed account are not deleted under a client that still
// runs: it could write the session again into a directory that nothing
// cleans up anymore. They are deleted when the client has exited, or by the
// next start of the daemon.
func TestRemovalWaitsForAClientThatDoesNotStop(t *testing.T) {
	// left checks what remains of the removed account while its client runs,
	// lets the client stop and waits for the rest to go.
	left := func(t *testing.T, env *testEnv, id, downloads string, release func()) {
		t.Helper()
		require.Empty(t, env.m.Accounts(), "for the user the account is gone at once")
		_, stored := env.store.Account(id)
		require.False(t, stored)
		require.DirExists(t, env.accountDir(id), "deleted under a client that still runs")
		require.DirExists(t, downloads)
		require.FileExists(t, pendingMarker(env.accountDir(id)), "a restart of the daemon must delete what is left")

		release()
		eventually(t, "the files of the removed account to be deleted", func() bool {
			return gone(env.accountDir(id)) && gone(downloads)
		})
	}

	t.Run("ready", func(t *testing.T) {
		env := newTestEnv(t)
		env.start()
		id := env.signIn(racePhone, testUser(raceUserID, racePhone))
		acc := env.rawAccount(id)
		downloads := acc.DownloadDir()
		release := holdClient(t, acc.current())

		env.impatient(func() { require.NoError(t, env.m.RemoveAccount(testCtx(t), id)) })
		require.Zero(t, env.tg.authorizedSessions(raceUserID), "the running client still logs out")
		left(t, env, id, downloads, release)
	})

	// The account waits for its client since a reload. No client may be
	// started to log out either: the user is told that the session is left.
	t.Run("already stopping", func(t *testing.T) {
		env := newTestEnv(t)
		log := captureLog(env.m)
		env.start()
		id := env.signIn(racePhone, testUser(raceUserID, racePhone))
		acc := env.rawAccount(id)
		downloads := acc.DownloadDir()
		env.sessionSaved(id)
		release := holdClient(t, acc.current())
		env.impatient(func() { require.NoError(t, env.m.Reload(testCtx(t))) })
		require.Equal(t, msgStillStopping, acc.Info().Error)

		require.NoError(t, env.m.RemoveAccount(testCtx(t), id))
		require.Zero(t, env.tg.count("auth.logOut"))
		require.Contains(t, log.String(), sessionLeftWarning)
		left(t, env, id, downloads, release)
		require.False(t, hasClient(acc), "the removed account was started again")
	})
}

// Close gives up on clients that do not stop, as before, and what it could
// not finish is done when they have exited.
func TestCloseIsBoundedWhenClientsDoNotStop(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	ctx := testCtx(t)
	ready := env.signIn(racePhone, testUser(raceUserID, racePhone))
	st, err := env.m.LoginBegin(ctx, "")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepStart, st.Step, st.Error)
	pending := st.AccountID
	releaseReady := holdClient(t, env.rawAccount(ready).current())
	releasePending := holdClient(t, env.rawAccount(pending).current())

	env.m.stopTimeout, env.m.closeTimeout = 100*time.Millisecond, 300*time.Millisecond
	start := time.Now()
	require.ErrorContains(t, env.m.Close(), "did not stop in time")
	require.Less(t, time.Since(start), 10*time.Second, "Close is bounded")
	require.DirExists(t, env.accountDir(pending), "deleted under a client that still runs")

	releaseReady()
	releasePending()
	eventually(t, "the data of the unfinished login to be deleted", func() bool { return gone(env.accountDir(pending)) })
	require.DirExists(t, env.accountDir(ready))
}

// unreachable is a transport hook that reaches the fake Telegram until the
// switch is set, and nothing afterwards: a proxy nobody listens on.
func unreachable(env *testEnv, off *atomic.Bool) func(netConfig) (transport, error) {
	return func(cfg netConfig) (transport, error) {
		tr, err := env.tg.transport(cfg)
		if err != nil || !off.Load() {
			return tr, err
		}
		blocked, err := buildTransport(netConfig{proxy: "socks5://127.0.0.1:1"})
		tr.resolver = blocked.resolver
		return tr, err
	}
}

// Removing an account ends its session on Telegram's side also when the
// account has no ready client: tgmcp then connects once more, only to log
// out. When that is not possible the account is removed all the same, and
// the log says what is left for the user to do.
func TestRemoveAccountLogsOutWithoutAReadyClient(t *testing.T) {
	removed := func(t *testing.T, env *testEnv, id string) {
		t.Helper()
		require.Empty(t, env.m.Accounts())
		_, stored := env.store.Account(id)
		require.False(t, stored)
		require.NoDirExists(t, env.accountDir(id))
	}

	// Not started: the session belongs to other servers than test_dc selects.
	t.Run("not started", func(t *testing.T) {
		env := newTestEnv(t)
		env.start()
		id := env.signIn(racePhone, testUser(raceUserID, racePhone))
		env.sessionSaved(id)
		require.NoError(t, env.m.Close())
		_, err := env.store.UpdateSettings(func(s *store.Settings) error {
			s.TestDC = true
			return nil
		})
		require.NoError(t, err)
		env.m = env.newManager()
		log := captureLog(env.m)
		env.start()
		require.Equal(t, core.StateError, env.accountState(id))

		require.NoError(t, env.m.RemoveAccount(testCtx(t), id))
		require.Zero(t, env.tg.authorizedSessions(raceUserID), "the session stays in the list of devices of the user")
		require.Equal(t, 1, env.tg.count("auth.logOut"))
		require.NotContains(t, log.String(), sessionLeftWarning)
		removed(t, env, id)
	})

	// Connecting: the client of the account does not get through, while
	// Telegram can be reached by now.
	t.Run("connecting", func(t *testing.T) {
		env := newTestEnv(t)
		var off atomic.Bool
		env.m.transportHook = unreachable(env, &off)
		env.start()
		id := env.signIn(racePhone, testUser(raceUserID, racePhone))
		env.sessionSaved(id)
		require.NoError(t, env.m.Close())
		off.Store(true)
		env.m = env.newManager()
		env.m.transportHook = unreachable(env, &off)
		env.start()
		require.Equal(t, core.StateConnecting, env.accountState(id))
		off.Store(false)

		require.NoError(t, env.m.RemoveAccount(testCtx(t), id))
		require.Zero(t, env.tg.authorizedSessions(raceUserID), "the session stays in the list of devices of the user")
		require.Equal(t, 1, env.tg.count("auth.logOut"))
		removed(t, env, id)
	})

	t.Run("Telegram unreachable", func(t *testing.T) {
		env := newTestEnv(t)
		var off atomic.Bool
		env.m.transportHook = unreachable(env, &off)
		env.start()
		id := env.signIn(racePhone, testUser(raceUserID, racePhone))
		env.sessionSaved(id)
		require.NoError(t, env.m.Close())
		off.Store(true)
		env.m = env.newManager()
		env.m.transportHook = unreachable(env, &off)
		env.m.removeLogoutTimeout = 500 * time.Millisecond
		log := captureLog(env.m)
		env.start()

		start := time.Now()
		require.NoError(t, env.m.RemoveAccount(testCtx(t), id), "the removal does not depend on the log out")
		require.Less(t, time.Since(start), removeLogoutTimeout, "the attempt is bounded")
		require.Equal(t, 1, env.tg.authorizedSessions(raceUserID))
		require.Contains(t, log.String(), sessionLeftWarning)
		removed(t, env, id)
	})

	// Telegram said that the session is terminated: nothing to log out, and
	// nothing to warn about.
	t.Run("signed out", func(t *testing.T) {
		env := newTestEnv(t)
		log := captureLog(env.m)
		env.start()
		id := env.signIn(racePhone, testUser(raceUserID, racePhone))
		env.signOut(id, raceUserID)

		require.NoError(t, env.m.RemoveAccount(testCtx(t), id))
		require.Zero(t, env.tg.count("auth.logOut"))
		require.NotContains(t, log.String(), sessionLeftWarning)
		removed(t, env, id)
	})
}
