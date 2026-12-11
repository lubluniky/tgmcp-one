package tgcore

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

func TestLoginWithCode(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	ctx := testCtx(t)
	user := testUser(1001, "15550000001")
	user.Premium = true
	user.LastName = "Tester"
	env.tg.setAccount("15550000001", fakeAccount{code: "12345", user: user})
	events, cancel := env.m.Subscribe()
	defer cancel()

	_, err := env.m.LoginStatus("nope00")
	require.ErrorIs(t, err, core.ErrNoLogin)
	_, err = env.m.LoginSendCode(ctx, "nope00", "1")
	require.ErrorIs(t, err, core.ErrNoLogin)
	_, err = env.m.LoginBegin(ctx, "nope00")
	require.ErrorIs(t, err, core.ErrAccountNotFound)

	st, err := env.m.LoginBegin(ctx, "")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepStart, st.Step, st.Error)
	id := st.AccountID
	require.NotEmpty(t, id)
	require.Empty(t, env.m.Accounts(), "the account is not listed until the login succeeds")
	_, ok := env.store.Account(id)
	require.False(t, ok, "and not stored")
	_, err = env.m.Account(id)
	require.ErrorIs(t, err, core.ErrNoAccounts)

	// Calls that do not fit the step are refused without changing it.
	_, err = env.m.LoginSubmitCode(ctx, id, "12345")
	require.ErrorIs(t, err, core.ErrLoginState)
	_, err = env.m.LoginSubmitPassword(ctx, id, "secret")
	require.ErrorIs(t, err, core.ErrLoginState)
	_, err = env.m.LoginResendCode(ctx, id)
	require.ErrorIs(t, err, core.ErrLoginState)

	// A number that cannot be valid is refused without asking Telegram.
	st, err = env.m.LoginSendCode(ctx, id, "12")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepStart, st.Step)
	require.Equal(t, "PHONE_NUMBER_INVALID", st.ErrorCode)
	require.Zero(t, env.tg.count("auth.sendCode"))
	// Telegram's verdict is a recoverable mistake too.
	st, err = env.m.LoginSendCode(ctx, id, "+1 999 000 0000")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepStart, st.Step)
	require.Equal(t, "PHONE_NUMBER_INVALID", st.ErrorCode)
	require.NotEmpty(t, st.Error)

	st, err = env.m.LoginSendCode(ctx, id, "+1 (555) 000-0001")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepCode, st.Step, st.Error)
	require.Empty(t, st.Error, "the previous error is gone")
	require.Empty(t, st.ErrorCode)
	require.Equal(t, "15550000001", st.Phone, "digits, international format")
	require.Equal(t, "app", st.CodeType)
	require.Equal(t, 5, st.CodeLength)
	require.Equal(t, "sms", st.NextCodeType)
	require.WithinDuration(t, time.Now().Add(time.Minute), st.ResendAt, 10*time.Second)

	st, err = env.m.LoginSubmitCode(ctx, id, "00000")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepCode, st.Step, "a wrong code keeps the step")
	require.Equal(t, "PHONE_CODE_INVALID", st.ErrorCode)
	require.Equal(t, "app", st.CodeType)

	st, err = env.m.LoginSubmitCode(ctx, id, "  ")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepCode, st.Step)
	require.NotEmpty(t, st.Error)

	st, err = env.m.LoginResendCode(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepCode, st.Step, st.Error)
	require.Equal(t, "sms", st.CodeType)
	require.Empty(t, st.NextCodeType, "no further resend")
	require.True(t, st.ResendAt.IsZero())
	st, err = env.m.LoginResendCode(ctx, id)
	require.NoError(t, err)
	require.Equal(t, codeResendUnavailable, st.ErrorCode)
	require.Equal(t, core.LoginStepCode, st.Step)

	st, err = env.m.LoginSubmitCode(ctx, id, " 12345 ")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepDone, st.Step, st.Error)
	require.Empty(t, st.Error)
	require.NotNil(t, st.Account)
	require.Equal(t, id, st.Account.ID)
	require.Equal(t, core.StateReady, st.Account.State)
	require.Equal(t, int64(1001), st.Account.UserID)
	require.Equal(t, "User1001", st.Account.FirstName)
	require.Equal(t, "Tester", st.Account.LastName)
	require.Equal(t, "user1001", st.Account.Username)
	require.Equal(t, "15550000001", st.Account.Phone)
	require.True(t, st.Account.Premium)
	require.True(t, st.Account.IsDefault)
	require.False(t, st.Account.CreatedAt.IsZero())

	// The account is stored, with a private session file.
	rec, ok := env.store.Account(id)
	require.True(t, ok)
	require.Equal(t, int64(1001), rec.UserID)
	require.Equal(t, "user1001", rec.Username)
	// gotd saves the session in the background after connecting.
	eventually(t, "the session to be saved", func() bool {
		_, err := os.Stat(env.paths.SessionFile(id))
		return err == nil
	})
	for path, mode := range map[string]os.FileMode{
		env.accountDir(id):        0o700,
		env.paths.SessionFile(id): 0o600,
		env.paths.PeersDB(id):     0o600,
	} {
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, mode, info.Mode().Perm(), path)
	}

	acc, err := env.m.Account(id)
	require.NoError(t, err)
	require.NoError(t, acc.Ready())
	require.Equal(t, int64(1001), acc.Self().ID)
	require.NotNil(t, acc.Client())
	self, err := acc.API().UsersGetUsers(ctx, []tg.InputUserClass{&tg.InputUserSelf{}})
	require.NoError(t, err)
	require.Len(t, self, 1)
	eventually(t, "the updates manager to start", func() bool { return env.tg.count("updates.getState") > 0 })

	// The finished login stays readable, and no step can be repeated.
	st, err = env.m.LoginStatus(id)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepDone, st.Step)
	_, err = env.m.LoginSubmitCode(ctx, id, "12345")
	require.ErrorIs(t, err, core.ErrLoginState)
	_, err = env.m.LoginBegin(ctx, id)
	require.ErrorIs(t, err, core.ErrLoginState, "a signed-in account needs no login")
	require.NoError(t, env.m.LoginCancel(ctx, id))
	_, err = env.m.LoginStatus(id)
	require.ErrorIs(t, err, core.ErrNoLogin)
	require.Equal(t, core.StateReady, env.accountState(id), "canceling a finished login changes nothing")

	var logins, accounts int
	for len(events) > 0 {
		switch n := <-events; n.Kind {
		case core.NotifyLogin:
			require.Equal(t, id, n.AccountID)
			logins++
		case core.NotifyAccount:
			accounts++
		}
	}
	require.GreaterOrEqual(t, logins, 6, "every status change is announced")
	require.Positive(t, accounts)
}

func TestLoginAccountLimitCountsPendingLogins(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	ctx := testCtx(t)
	env.signIn("15550000001", testUser(1001, "15550000001"))

	// One stored account and two logins in progress fill the three slots.
	second, err := env.m.LoginBegin(ctx, "")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepStart, second.Step, second.Error)
	third, err := env.m.LoginBegin(ctx, "")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepStart, third.Step, third.Error)
	require.NotEqual(t, second.AccountID, third.AccountID)
	require.DirExists(t, env.accountDir(third.AccountID))

	_, err = env.m.LoginBegin(ctx, "")
	require.ErrorIs(t, err, core.ErrAccountLimit)
	require.Len(t, env.m.Accounts(), 1, "pending logins are not listed")

	// Restarting a login in progress keeps its slot and its ID.
	again, err := env.m.LoginBegin(ctx, third.AccountID)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepStart, again.Step, again.Error)
	require.Equal(t, third.AccountID, again.AccountID)
	_, err = env.m.LoginBegin(ctx, "")
	require.ErrorIs(t, err, core.ErrAccountLimit)

	// Canceling frees the slot and deletes the data of the new account.
	require.NoError(t, env.m.LoginCancel(ctx, third.AccountID))
	require.NoDirExists(t, env.accountDir(third.AccountID))
	_, err = env.m.LoginStatus(third.AccountID)
	require.ErrorIs(t, err, core.ErrNoLogin)
	require.ErrorIs(t, env.m.LoginCancel(ctx, third.AccountID), core.ErrNoLogin)
	_, err = env.m.LoginBegin(ctx, third.AccountID)
	require.ErrorIs(t, err, core.ErrAccountNotFound, "a canceled new account is gone")

	fourth, err := env.m.LoginBegin(ctx, "")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepStart, fourth.Step, fourth.Error)
	_, err = env.m.LoginBegin(ctx, "")
	require.ErrorIs(t, err, core.ErrAccountLimit)
}

func TestLoginRejectsConnectedUser(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	ctx := testCtx(t)
	user := testUser(1001, "15550000001")
	first := env.signIn("15550000001", user)

	st, err := env.m.LoginBegin(ctx, "")
	require.NoError(t, err)
	id := st.AccountID
	_, err = env.m.LoginSendCode(ctx, id, "15550000001")
	require.NoError(t, err)
	st, err = env.m.LoginSubmitCode(ctx, id, "12345")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepFailed, st.Step)
	require.Equal(t, codeAccountExists, st.ErrorCode)
	require.Contains(t, st.Error, "already connected")
	require.Nil(t, st.Account)

	// The duplicate session is terminated and its data deleted.
	require.Equal(t, 1, env.tg.count("auth.logOut"))
	require.Equal(t, 1, env.tg.authorizedSessions(1001), "the first account stays signed in")
	require.NoDirExists(t, env.accountDir(id))
	require.Len(t, env.m.Accounts(), 1)
	require.Equal(t, core.StateReady, env.accountState(first))

	// The failed status stays readable until it is dismissed.
	st, err = env.m.LoginStatus(id)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepFailed, st.Step)
	_, err = env.m.LoginSendCode(ctx, id, "15550000001")
	require.ErrorIs(t, err, core.ErrLoginState)
}

func TestReloginRejectsOtherUser(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	ctx := testCtx(t)
	id := env.signIn("15550000001", testUser(1001, "15550000001"))
	env.tg.setAccount("15550000002", fakeAccount{code: "12345", user: testUser(1002, "15550000002")})
	acc, err := env.m.Account(id)
	require.NoError(t, err)

	env.tg.revoke(1001)
	_, _ = acc.API().UpdatesGetState(ctx)
	eventually(t, "the account to need a login", func() bool { return env.accountState(id) == core.StateAuthRequired })

	st, err := env.m.LoginBegin(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepStart, st.Step, st.Error)
	_, err = env.m.LoginSendCode(ctx, id, "15550000002")
	require.NoError(t, err)
	st, err = env.m.LoginSubmitCode(ctx, id, "12345")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepFailed, st.Step)
	require.Equal(t, codeAccountMismatch, st.ErrorCode)
	require.Contains(t, st.Error, "remove this account and add a new one")

	require.Zero(t, env.tg.authorizedSessions(1002), "the wrong session is terminated")
	require.Equal(t, core.StateAuthRequired, env.accountState(id), "the account stays, signed out")
	rec, ok := env.store.Account(id)
	require.True(t, ok)
	require.Equal(t, int64(1001), rec.UserID, "the identity of the account is unchanged")
	require.DirExists(t, env.accountDir(id))
}

func TestLoginPasswordStep(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	ctx := testCtx(t)
	env.tg.setAccount("15550000001", fakeAccount{code: "12345", user: testUser(1001, "15550000001"), password: true})

	st, err := env.m.LoginBegin(ctx, "")
	require.NoError(t, err)
	id := st.AccountID
	_, err = env.m.LoginSendCode(ctx, id, "15550000001")
	require.NoError(t, err)
	st, err = env.m.LoginSubmitCode(ctx, id, "12345")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepPassword, st.Step, st.Error)
	require.Equal(t, "first pet", st.PasswordHint)
	require.Empty(t, st.CodeType, "the code details are gone")
	require.Empty(t, st.Error)

	st, err = env.m.LoginSubmitPassword(ctx, id, "")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepPassword, st.Step)
	require.Equal(t, "PASSWORD_HASH_INVALID", st.ErrorCode)

	// The fake server offers no usable SRP parameters, so the check itself
	// fails; what matters is that a failed check keeps the step.
	st, err = env.m.LoginSubmitPassword(ctx, id, "hunter2")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepPassword, st.Step)
	require.NotEmpty(t, st.Error)
	require.NotContains(t, st.Error, "hunter2")
	require.Equal(t, "first pet", st.PasswordHint)
}

func TestLoginFloodWaitIsNotSleptOn(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	ctx := testCtx(t)
	env.tg.setSendCode(func(string) (bin.Encoder, *tgerr.Error) { return nil, tgerr.New(420, "FLOOD_WAIT_5") })

	st, err := env.m.LoginBegin(ctx, "")
	require.NoError(t, err)
	start := time.Now()
	st, err = env.m.LoginSendCode(ctx, st.AccountID, "15550000001")
	require.NoError(t, err)
	require.Less(t, time.Since(start), 3*time.Second, "a flood wait is reported, not waited out")
	require.Equal(t, 1, env.tg.count("auth.sendCode"), "and not retried")
	require.Equal(t, core.LoginStepStart, st.Step)
	require.Equal(t, codeFloodWait, st.ErrorCode)
	require.Equal(t, 5, st.RetryAfter)
	require.Contains(t, st.Error, "5 seconds")

	// A second attempt is sent at once as well: nothing is queued behind
	// the flood wait of the first one.
	start = time.Now()
	st, err = env.m.LoginSendCode(ctx, st.AccountID, "15550000001")
	require.NoError(t, err)
	require.Less(t, time.Since(start), 3*time.Second)
	require.Equal(t, 2, env.tg.count("auth.sendCode"))
	require.Equal(t, codeFloodWait, st.ErrorCode)
}

func TestLoginUnsupportedDelivery(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	ctx := testCtx(t)
	st, err := env.m.LoginBegin(ctx, "")
	require.NoError(t, err)
	id := st.AccountID

	for code, answer := range map[string]bin.Encoder{
		codeEmailSetup:      &tg.AuthSentCode{Type: &tg.AuthSentCodeTypeSetUpEmailRequired{}, PhoneCodeHash: "h"},
		codePaymentRequired: &tg.AuthSentCodePaymentRequired{StoreProduct: "p", PhoneCodeHash: "h", SupportEmailAddress: "a", SupportEmailSubject: "s", Currency: "USD"},
		codeSignUpRequired:  &tg.AuthSentCodeSuccess{Authorization: &tg.AuthAuthorizationSignUpRequired{}},
	} {
		env.tg.setSendCode(func(string) (bin.Encoder, *tgerr.Error) { return answer, nil })
		st, err = env.m.LoginSendCode(ctx, id, "15550000001")
		require.NoError(t, err)
		require.Equal(t, core.LoginStepStart, st.Step, "the user can choose another way: %s", code)
		require.Equal(t, code, st.ErrorCode)
		require.True(t, strings.Contains(st.Error, "QR login") || strings.Contains(st.Error, "official Telegram app"), st.Error)
	}
}

func TestLoginQR(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	ctx := testCtx(t)
	events, cancel := env.m.Subscribe()
	defer cancel()

	st, err := env.m.LoginBegin(ctx, "")
	require.NoError(t, err)
	id := st.AccountID

	st, err = env.m.LoginStartQR(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepQR, st.Step, st.Error)
	require.True(t, strings.HasPrefix(st.QRURL, "tg://login?token="), st.QRURL)
	require.WithinDuration(t, time.Now().Add(30*time.Second), st.QRExpires, 10*time.Second)
	firstURL := st.QRURL

	// Switching to the phone login and back restarts the QR flow.
	env.tg.setAccount("15550000001", fakeAccount{code: "12345", user: testUser(1001, "15550000001")})
	st, err = env.m.LoginSendCode(ctx, id, "15550000001")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepCode, st.Step, st.Error)
	require.Empty(t, st.QRURL)
	st, err = env.m.LoginStartQR(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepQR, st.Step, st.Error)
	require.NotEqual(t, firstURL, st.QRURL, "a new token")
	require.Empty(t, st.CodeType)
	require.Empty(t, st.Phone)

	// The code is scanned: Telegram announces it with updateLoginToken.
	user := testUser(1002, "15550000002")
	env.tg.mu.Lock()
	env.tg.qrUser = user
	env.tg.mu.Unlock()
	env.tg.pushToAll(&tg.UpdateLoginToken{})

	eventually(t, "the QR login to finish", func() bool {
		st, err := env.m.LoginStatus(id)
		return err == nil && st.Step == core.LoginStepDone
	})
	st, err = env.m.LoginStatus(id)
	require.NoError(t, err)
	require.Equal(t, int64(1002), st.Account.UserID)
	require.Empty(t, st.QRURL)
	require.Equal(t, core.StateReady, env.accountState(id))
	rec, ok := env.store.Account(id)
	require.True(t, ok)
	require.Equal(t, "15550000002", rec.Phone)

	sawLogin := false
	for len(events) > 0 {
		if n := <-events; n.Kind == core.NotifyLogin && n.AccountID == id {
			sawLogin = true
		}
	}
	require.True(t, sawLogin)
}

func TestLoginQRMigratesToAnotherDC(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	ctx := testCtx(t)
	st, err := env.m.LoginBegin(ctx, "")
	require.NoError(t, err)
	id := st.AccountID
	st, err = env.m.LoginStartQR(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepQR, st.Step, st.Error)

	// The user who scans the code lives on another data center: the client
	// has to move there and import the token.
	env.tg.mu.Lock()
	env.tg.qrUser, env.tg.qrMigrateTo = testUser(1001, "15550000001"), otherDCID
	env.tg.mu.Unlock()
	env.tg.pushToAll(&tg.UpdateLoginToken{})

	eventually(t, "the QR login to finish on the other DC", func() bool {
		st, err := env.m.LoginStatus(id)
		require.NoError(t, err)
		require.NotEqual(t, core.LoginStepFailed, st.Step, st.Error)
		return st.Step == core.LoginStepDone
	})
	require.Equal(t, 1, env.tg.count("auth.importLoginToken"))
	eventually(t, "the account to be ready", func() bool { return env.accountState(id) == core.StateReady })
	acc, err := env.m.Account(id)
	require.NoError(t, err)
	_, err = acc.API().UsersGetUsers(ctx, []tg.InputUserClass{&tg.InputUserSelf{}})
	require.NoError(t, err, "requests work on the new DC")

	// The session remembers the DC: after a restart the account comes back
	// without a login.
	eventually(t, "the session to be saved", func() bool {
		_, err := os.Stat(env.paths.SessionFile(id))
		return err == nil
	})
	env.restart()
	eventually(t, "the account to reconnect", func() bool { return env.accountState(id) == core.StateReady })
	require.Equal(t, 1, env.tg.count("auth.importLoginToken"))
}

func TestLoginQRAsksForPassword(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	ctx := testCtx(t)
	st, err := env.m.LoginBegin(ctx, "")
	require.NoError(t, err)
	id := st.AccountID
	st, err = env.m.LoginStartQR(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepQR, st.Step, st.Error)

	env.tg.mu.Lock()
	env.tg.qrUser, env.tg.qrPassword = testUser(1001, "15550000001"), true
	env.tg.mu.Unlock()
	env.tg.pushToAll(&tg.UpdateLoginToken{})

	eventually(t, "the login to ask for the password", func() bool {
		st, err := env.m.LoginStatus(id)
		return err == nil && st.Step == core.LoginStepPassword
	})
	st, err = env.m.LoginStatus(id)
	require.NoError(t, err)
	require.Equal(t, "first pet", st.PasswordHint)
	require.Empty(t, st.QRURL)
	require.Empty(t, st.Error)
}

func TestLoginIdleTimeout(t *testing.T) {
	env := newTestEnv(t)
	env.m.loginIdle = time.Second
	env.start()
	ctx := testCtx(t)

	st, err := env.m.LoginBegin(ctx, "")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepStart, st.Step, st.Error)
	id := st.AccountID
	require.DirExists(t, env.accountDir(id))

	eventually(t, "the idle login to be canceled", func() bool {
		st, err := env.m.LoginStatus(id)
		return err == nil && st.Step == core.LoginStepFailed
	})
	st, err = env.m.LoginStatus(id)
	require.NoError(t, err)
	require.Equal(t, codeExpired, st.ErrorCode)
	require.NotEmpty(t, st.Error)
	// The status changes before the client has stopped and its data is gone.
	eventually(t, "the data of the new account to be deleted", func() bool {
		_, err := os.Stat(env.accountDir(id))
		return os.IsNotExist(err)
	})
	_, err = env.m.LoginSendCode(ctx, id, "15550000001")
	require.ErrorIs(t, err, core.ErrLoginState)

	// The slot is free again.
	for range core.MaxAccounts {
		st, err := env.m.LoginBegin(ctx, "")
		require.NoError(t, err)
		require.NoError(t, env.m.LoginCancel(ctx, st.AccountID))
	}
}

func TestLoginCannotConnect(t *testing.T) {
	env := newTestEnv(t)
	env.m.connectTimeout = 500 * time.Millisecond
	env.start()
	// A proxy nobody listens on: Telegram is unreachable.
	env.m.transportHook = func(cfg netConfig) (transport, error) {
		tr, err := env.tg.transport(cfg)
		if err != nil {
			return tr, err
		}
		blocked, err := buildTransport(netConfig{proxy: "socks5://127.0.0.1:1"})
		tr.resolver = blocked.resolver
		return tr, err
	}

	st, err := env.m.LoginBegin(testCtx(t), "")
	require.NoError(t, err, "the reason is in the status")
	require.Equal(t, core.LoginStepFailed, st.Step)
	require.Equal(t, codeTimeout, st.ErrorCode)
	require.Contains(t, st.Error, "proxy")
	require.NoDirExists(t, env.accountDir(st.AccountID))
	require.Empty(t, env.m.Accounts())
}

func TestCloseDuringLogin(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	ctx := testCtx(t)
	ready := env.signIn("15550000001", testUser(1001, "15550000001"))
	st, err := env.m.LoginBegin(ctx, "")
	require.NoError(t, err)
	pending := st.AccountID
	st, err = env.m.LoginStartQR(ctx, pending)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepQR, st.Step, st.Error)

	require.NoError(t, env.m.Close())
	require.NoError(t, env.m.Close(), "Close is idempotent")
	require.NoDirExists(t, env.accountDir(pending), "an unfinished login leaves nothing behind")
	require.DirExists(t, env.accountDir(ready))
	_, err = env.m.LoginBegin(context.Background(), "")
	require.Error(t, err)
	_, err = env.m.LoginStatus(pending)
	require.ErrorIs(t, err, core.ErrNoLogin)
}
