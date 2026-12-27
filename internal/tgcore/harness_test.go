package tgcore

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/gotd/td/tgtest"
	"github.com/gotd/td/tgtest/cluster"

	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/store"
)

// fakeTelegram is an in-process MTProto server (gotd's tgtest) that plays
// Telegram for the tests: it never touches the network beyond loopback.
//
// Sessions are identified by their auth key, like on the real servers: a key
// is authorized after a successful sign in and until a log out.
type fakeTelegram struct {
	t       *testing.T
	cluster *cluster.Cluster

	mu sync.Mutex
	// users maps authorized auth keys to their user.
	users map[[8]byte]*tg.User
	// sessions remembers the latest session of every key, to push updates.
	sessions map[[8]byte]pushTarget
	// calls counts the requests per method.
	calls map[string]int

	// Scripted behavior, set by tests before the requests are made.
	onSendCode func(phone string) (bin.Encoder, *tgerr.Error)
	// codes maps phone numbers to the expected code and the user to sign in.
	accounts map[string]fakeAccount
	// qrUser is returned by the next auth.exportLoginToken, as if the token
	// was scanned; nil keeps returning tokens.
	qrUser *tg.User
	// qrPassword makes the scanned QR login ask for the 2FA password.
	qrPassword bool
	// qrMigrateTo is the DC of the user who scanned the QR code: the login
	// has to be completed there.
	qrMigrateTo int
	// resolve answers contacts.resolveUsername.
	resolve map[string]*tg.ContactsResolvedPeer
}

// pushTarget is a client session on one of the servers.
type pushTarget struct {
	server  *tgtest.Server
	session tgtest.Session
}

// otherDCID is a second data center of the fake Telegram.
const otherDCID = 3

type fakeAccount struct {
	code string
	user *tg.User
	// password makes the sign in ask for the 2FA password.
	password bool
}

func newFakeTelegram(t *testing.T) *fakeTelegram {
	t.Helper()
	f := &fakeTelegram{
		t:        t,
		cluster:  cluster.NewCluster(cluster.Options{}),
		users:    map[[8]byte]*tg.User{},
		sessions: map[[8]byte]pushTarget{},
		calls:    map[string]int{},
		accounts: map[string]fakeAccount{},
		resolve:  map[string]*tg.ContactsResolvedPeer{},
	}
	// Two data centers with the same handlers.
	f.cluster.DC(testDCID, "dc2")
	f.cluster.DC(otherDCID, "dc3")
	d := f.cluster.Common()
	d.HandleFunc(tg.UsersGetUsersRequestTypeID, f.getUsers)
	d.HandleFunc(tg.AuthSendCodeRequestTypeID, f.sendCode)
	d.HandleFunc(tg.AuthResendCodeRequestTypeID, f.resendCode)
	d.HandleFunc(tg.AuthSignInRequestTypeID, f.signIn)
	d.HandleFunc(tg.AuthLogOutRequestTypeID, f.logOut)
	d.HandleFunc(tg.AuthExportLoginTokenRequestTypeID, f.exportLoginToken)
	d.HandleFunc(tg.AuthImportLoginTokenRequestTypeID, f.importLoginToken)
	d.HandleFunc(tg.AccountGetPasswordRequestTypeID, f.getPassword)
	d.HandleFunc(tg.UpdatesGetStateRequestTypeID, f.getState)
	d.HandleFunc(tg.UpdatesGetDifferenceRequestTypeID, f.getDifference)
	d.HandleFunc(tg.ContactsResolveUsernameRequestTypeID, f.resolveUsername)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = f.cluster.Up(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	select {
	case <-f.cluster.Ready():
	case <-time.After(10 * time.Second):
		t.Fatal("test Telegram server did not start")
	}
	return f
}

func (f *fakeTelegram) transport(netConfig) (transport, error) {
	return transport{
		list:     f.cluster.List(),
		dc:       testDCID,
		resolver: f.cluster.Resolver(),
		keys:     f.cluster.Keys(),
	}, nil
}

// setAccount makes a phone number sign in as the account.
func (f *fakeTelegram) setAccount(phone string, account fakeAccount) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.accounts[phone] = account
}

// setSendCode scripts the answer to auth.sendCode.
func (f *fakeTelegram) setSendCode(script func(phone string) (bin.Encoder, *tgerr.Error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onSendCode = script
}

// seen records the request and returns the user the session is signed in as.
func (f *fakeTelegram) seen(method string, server *tgtest.Server, req *tgtest.Request) *tg.User {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[method]++
	f.sessions[req.Session.AuthKey.ID] = pushTarget{server: server, session: req.Session}
	return f.users[req.Session.AuthKey.ID]
}

func (f *fakeTelegram) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[method]
}

func (f *fakeTelegram) authorize(req *tgtest.Request, user *tg.User) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.users[req.Session.AuthKey.ID] = user
}

// authorizedSessions returns how many sessions are signed in as the user.
func (f *fakeTelegram) authorizedSessions(userID int64) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, u := range f.users {
		if u.ID == userID {
			n++
		}
	}
	return n
}

// revoke terminates every session of the user, as "Terminate all other
// sessions" in an official app does.
func (f *fakeTelegram) revoke(userID int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for key, u := range f.users {
		if u.ID == userID {
			delete(f.users, key)
		}
	}
}

// push sends updates to every session of the user.
func (f *fakeTelegram) push(userID int64, updates ...tg.UpdateClass) {
	f.mu.Lock()
	var targets []pushTarget
	for key, u := range f.users {
		if u.ID == userID {
			targets = append(targets, f.sessions[key])
		}
	}
	f.mu.Unlock()
	for _, target := range targets {
		require.NoError(f.t, target.server.SendUpdates(context.Background(), target.session, updates...))
	}
}

// pushToAll sends updates to every known session, signed in or not.
func (f *fakeTelegram) pushToAll(updates ...tg.UpdateClass) {
	f.mu.Lock()
	targets := make([]pushTarget, 0, len(f.sessions))
	for _, target := range f.sessions {
		targets = append(targets, target)
	}
	f.mu.Unlock()
	for _, target := range targets {
		// Sessions of clients that are gone fail, which is fine.
		_ = target.server.SendUpdates(context.Background(), target.session, updates...)
	}
}

var errUnauthorized = tgerr.New(401, "AUTH_KEY_UNREGISTERED")

func (f *fakeTelegram) getUsers(server *tgtest.Server, req *tgtest.Request) error {
	user := f.seen("users.getUsers", server, req)
	if user == nil {
		return server.SendErr(req, errUnauthorized)
	}
	return server.SendVector(req, user)
}

func (f *fakeTelegram) sendCode(server *tgtest.Server, req *tgtest.Request) error {
	f.seen("auth.sendCode", server, req)
	var r tg.AuthSendCodeRequest
	if err := r.Decode(req.Buf); err != nil {
		return err
	}
	f.mu.Lock()
	script := f.onSendCode
	_, known := f.accounts[r.PhoneNumber]
	f.mu.Unlock()
	if script != nil {
		res, rpcErr := script(r.PhoneNumber)
		if rpcErr != nil {
			return server.SendErr(req, rpcErr)
		}
		return server.SendResult(req, res)
	}
	if !known {
		return server.SendErr(req, tgerr.New(400, "PHONE_NUMBER_INVALID"))
	}
	sent := &tg.AuthSentCode{Type: &tg.AuthSentCodeTypeApp{Length: 5}, PhoneCodeHash: "hash-" + r.PhoneNumber}
	sent.SetNextType(&tg.AuthCodeTypeSMS{})
	sent.SetTimeout(60)
	return server.SendResult(req, sent)
}

func (f *fakeTelegram) resendCode(server *tgtest.Server, req *tgtest.Request) error {
	f.seen("auth.resendCode", server, req)
	var r tg.AuthResendCodeRequest
	if err := r.Decode(req.Buf); err != nil {
		return err
	}
	if r.PhoneCodeHash != "hash-"+r.PhoneNumber {
		return server.SendErr(req, tgerr.New(400, "PHONE_CODE_HASH_EMPTY"))
	}
	return server.SendResult(req, &tg.AuthSentCode{Type: &tg.AuthSentCodeTypeSMS{Length: 5}, PhoneCodeHash: r.PhoneCodeHash})
}

func (f *fakeTelegram) signIn(server *tgtest.Server, req *tgtest.Request) error {
	f.seen("auth.signIn", server, req)
	var r tg.AuthSignInRequest
	if err := r.Decode(req.Buf); err != nil {
		return err
	}
	f.mu.Lock()
	account, known := f.accounts[r.PhoneNumber]
	f.mu.Unlock()
	switch {
	case !known || r.PhoneCodeHash != "hash-"+r.PhoneNumber:
		return server.SendErr(req, tgerr.New(400, "PHONE_CODE_EXPIRED"))
	case r.PhoneCode != account.code:
		return server.SendErr(req, tgerr.New(400, "PHONE_CODE_INVALID"))
	case account.password:
		return server.SendErr(req, tgerr.New(401, "SESSION_PASSWORD_NEEDED"))
	}
	f.authorize(req, account.user)
	return server.SendResult(req, &tg.AuthAuthorization{User: account.user})
}

func (f *fakeTelegram) logOut(server *tgtest.Server, req *tgtest.Request) error {
	f.seen("auth.logOut", server, req)
	f.mu.Lock()
	delete(f.users, req.Session.AuthKey.ID)
	f.mu.Unlock()
	return server.SendResult(req, &tg.AuthLoggedOut{})
}

func (f *fakeTelegram) exportLoginToken(server *tgtest.Server, req *tgtest.Request) error {
	f.seen("auth.exportLoginToken", server, req)
	f.mu.Lock()
	user, password, migrateTo := f.qrUser, f.qrPassword, f.qrMigrateTo
	n := f.calls["auth.exportLoginToken"]
	f.mu.Unlock()
	switch {
	case user != nil && migrateTo != 0 && req.DC != migrateTo:
		return server.SendResult(req, &tg.AuthLoginTokenMigrateTo{DCID: migrateTo, Token: []byte("migrate")})
	case user != nil && password:
		return server.SendErr(req, tgerr.New(401, "SESSION_PASSWORD_NEEDED"))
	case user != nil:
		f.authorize(req, user)
		return server.SendResult(req, &tg.AuthLoginTokenSuccess{Authorization: &tg.AuthAuthorization{User: user}})
	}
	return server.SendResult(req, &tg.AuthLoginToken{
		Expires: int(time.Now().Add(30 * time.Second).Unix()),
		Token:   []byte(fmt.Sprintf("token-%d", n)),
	})
}

func (f *fakeTelegram) importLoginToken(server *tgtest.Server, req *tgtest.Request) error {
	f.seen("auth.importLoginToken", server, req)
	var r tg.AuthImportLoginTokenRequest
	if err := r.Decode(req.Buf); err != nil {
		return err
	}
	f.mu.Lock()
	user, migrateTo := f.qrUser, f.qrMigrateTo
	f.mu.Unlock()
	if user == nil || req.DC != migrateTo || string(r.Token) != "migrate" {
		return server.SendErr(req, tgerr.New(400, "AUTH_TOKEN_INVALID"))
	}
	f.authorize(req, user)
	return server.SendResult(req, &tg.AuthLoginTokenSuccess{Authorization: &tg.AuthAuthorization{User: user}})
}

func (f *fakeTelegram) getPassword(server *tgtest.Server, req *tgtest.Request) error {
	f.seen("account.getPassword", server, req)
	// No SRP parameters: the fake cannot check a password, only ask for one.
	pwd := &tg.AccountPassword{NewAlgo: &tg.PasswordKdfAlgoUnknown{}, NewSecureAlgo: &tg.SecurePasswordKdfAlgoUnknown{}, SecureRandom: []byte{1}}
	pwd.SetHint("first pet")
	return server.SendResult(req, pwd)
}

func (f *fakeTelegram) getState(server *tgtest.Server, req *tgtest.Request) error {
	if f.seen("updates.getState", server, req) == nil {
		return server.SendErr(req, errUnauthorized)
	}
	return server.SendResult(req, &tg.UpdatesState{Pts: 1, Qts: 1, Date: int(time.Now().Unix()), Seq: 1})
}

func (f *fakeTelegram) getDifference(server *tgtest.Server, req *tgtest.Request) error {
	if f.seen("updates.getDifference", server, req) == nil {
		return server.SendErr(req, errUnauthorized)
	}
	return server.SendResult(req, &tg.UpdatesDifferenceEmpty{Date: int(time.Now().Unix()), Seq: 1})
}

func (f *fakeTelegram) resolveUsername(server *tgtest.Server, req *tgtest.Request) error {
	if f.seen("contacts.resolveUsername", server, req) == nil {
		return server.SendErr(req, errUnauthorized)
	}
	var r tg.ContactsResolveUsernameRequest
	if err := r.Decode(req.Buf); err != nil {
		return err
	}
	f.mu.Lock()
	res := f.resolve[r.Username]
	f.mu.Unlock()
	if res == nil {
		return server.SendErr(req, tgerr.New(400, "USERNAME_NOT_OCCUPIED"))
	}
	return server.SendResult(req, res)
}

// testEnv is a Manager on a temporary data directory, talking to the fake
// Telegram.
type testEnv struct {
	t     *testing.T
	tg    *fakeTelegram
	m     *Manager
	store *store.Store
	paths config.Paths
}

// newTestEnv builds a manager with API credentials set. The manager is not
// started: tests that pre-populate the store call env.start.
func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	// The environment must not provide credentials behind the test's back.
	t.Setenv(config.EnvAPIID, "")
	t.Setenv(config.EnvAPIHash, "")

	paths, err := config.Resolve(t.TempDir())
	require.NoError(t, err)
	st, err := store.Open(paths.StateFile())
	require.NoError(t, err)
	_, err = st.UpdateSettings(func(s *store.Settings) error {
		s.APIID, s.APIHash = 12345, "0123456789abcdef0123456789abcdef"
		return nil
	})
	require.NoError(t, err)

	env := &testEnv{t: t, tg: newFakeTelegram(t), store: st, paths: paths}
	env.m = env.newManager()
	return env
}

func (e *testEnv) newManager() *Manager {
	e.t.Helper()
	m, err := newManager(Options{Store: e.store, Paths: e.paths, Version: "test"})
	require.NoError(e.t, err)
	m.transportHook = e.tg.transport
	e.t.Cleanup(func() { require.NoError(e.t, m.Close()) })
	return m
}

func (e *testEnv) start() {
	e.t.Helper()
	require.NoError(e.t, e.m.Start(context.Background()))
}

// restart closes the manager and starts a new one on the same data
// directory, like a daemon restart.
func (e *testEnv) restart() {
	e.t.Helper()
	require.NoError(e.t, e.m.Close())
	e.m = e.newManager()
	e.start()
}

// testCtx bounds the calls of one test. The budget is generous: a test that
// connects several clients pays for a key exchange each time, which takes
// seconds under the race detector on a slow machine.
func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func testUser(id int64, phone string) *tg.User {
	u := &tg.User{ID: id, Self: true, FirstName: fmt.Sprintf("User%d", id), Phone: phone, AccessHash: id * 7}
	u.SetUsername(fmt.Sprintf("user%d", id))
	u.SetFlags()
	return u
}

// signIn adds an account through the phone login and returns its ID.
func (e *testEnv) signIn(phone string, user *tg.User) string {
	e.t.Helper()
	ctx := testCtx(e.t)
	e.tg.setAccount(phone, fakeAccount{code: "12345", user: user})

	st, err := e.m.LoginBegin(ctx, "")
	require.NoError(e.t, err)
	require.Equal(e.t, core.LoginStepStart, st.Step, st.Error)
	st, err = e.m.LoginSendCode(ctx, st.AccountID, phone)
	require.NoError(e.t, err)
	require.Equal(e.t, core.LoginStepCode, st.Step, st.Error)
	st, err = e.m.LoginSubmitCode(ctx, st.AccountID, "12345")
	require.NoError(e.t, err)
	require.Equal(e.t, core.LoginStepDone, st.Step, st.Error)
	e.ready(st.AccountID)
	return st.AccountID
}

// eventually waits until cond holds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (e *testEnv) accountState(id string) core.AccountState {
	for _, info := range e.m.Accounts() {
		if info.ID == id {
			return info.State
		}
	}
	return ""
}

func (e *testEnv) accountDir(id string) string {
	return filepath.Join(e.paths.AccountsDir(), id)
}
