// Package coretest provides in-memory fakes of core.Manager and core.Account
// for tests and for the offline development mode of the daemon (TGMCP_FAKE=1).
// It never talks to Telegram.
//
// The fake login flow is scripted: any phone number is accepted, the login
// code is Manager.Code ("12345" by default), and if Manager.Password is set
// the account asks for it as the 2FA password. A QR login completes when
// Manager.ScanQR is called (the development mode calls it after a few
// seconds).
package coretest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/constant"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

// Manager is a fake core.Manager.
type Manager struct {
	// Code is the login code the fake accepts.
	Code string
	// Password, if not empty, makes every login ask for this 2FA password.
	Password string
	// NoCredentials makes logins fail with core.ErrNoCredentials.
	NoCredentials bool

	mu       sync.Mutex
	accounts []*Account
	def      string
	logins   map[string]*core.LoginStatus
	pending  map[string]bool // logins that create a new account
	subs     map[int]chan core.Notification
	nextSub  int
	nextID   int
	nextUser int64
}

var _ core.Manager = (*Manager)(nil)

// NewManager returns an empty fake manager.
func NewManager() *Manager {
	return &Manager{
		Code:     "12345",
		logins:   map[string]*core.LoginStatus{},
		pending:  map[string]bool{},
		subs:     map[int]chan core.Notification{},
		nextUser: 1000,
	}
}

// AddAccount adds a ready account. invoker handles its API requests (see
// github.com/gotd/td/tgmock); nil makes every request fail. Missing ID and
// CreatedAt are filled in.
func (m *Manager) AddAccount(info core.AccountInfo, invoker tg.Invoker) *Account {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.addLocked(info, invoker)
}

func (m *Manager) addLocked(info core.AccountInfo, invoker tg.Invoker) *Account {
	if info.ID == "" {
		m.nextID++
		info.ID = fmt.Sprintf("fake%02d", m.nextID)
	}
	if info.CreatedAt.IsZero() {
		info.CreatedAt = time.Now().UTC()
	}
	if info.State == "" {
		info.State = core.StateReady
	}
	acc := NewAccount(info, invoker)
	m.accounts = append(m.accounts, acc)
	if m.def == "" {
		m.def = info.ID
	}
	m.notifyLocked(core.NotifyAccount, info.ID)
	return acc
}

func (m *Manager) notifyLocked(kind core.NotificationKind, id string) {
	for _, ch := range m.subs {
		select {
		case ch <- core.Notification{Kind: kind, AccountID: id}:
		default:
		}
	}
}

func (m *Manager) Start(context.Context) error  { return nil }
func (m *Manager) Close() error                 { return nil }
func (m *Manager) Reload(context.Context) error { return nil }

func (m *Manager) Accounts() []core.AccountInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]core.AccountInfo, 0, len(m.accounts))
	for _, a := range m.accounts {
		info := a.Info()
		info.IsDefault = info.ID == m.def
		out = append(out, info)
	}
	return out
}

func (m *Manager) Account(ref string) (core.Account, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.accounts) == 0 {
		return nil, core.ErrNoAccounts
	}
	if ref == "" {
		if a := m.findLocked(m.def); a != nil {
			return a, nil
		}
		return m.accounts[0], nil
	}
	want := strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(ref), "@"), "+"))
	var found []*Account
	for _, a := range m.accounts {
		info := a.Info()
		for _, key := range []string{info.ID, info.Label, info.Username, strings.TrimPrefix(info.Phone, "+"), strconv.FormatInt(info.UserID, 10)} {
			if key != "" && strings.ToLower(key) == want {
				found = append(found, a)
				break
			}
		}
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("%w: %q", core.ErrAccountNotFound, ref)
	case 1:
		return found[0], nil
	}
	return nil, fmt.Errorf("%w: %q", core.ErrAmbiguousAccount, ref)
}

func (m *Manager) findLocked(id string) *Account {
	for _, a := range m.accounts {
		if a.ID() == id {
			return a
		}
	}
	return nil
}

func (m *Manager) SetDefault(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.findLocked(id) == nil {
		return fmt.Errorf("%w: %q", core.ErrAccountNotFound, id)
	}
	m.def = id
	m.notifyLocked(core.NotifyAccount, id)
	return nil
}

func (m *Manager) UpdateAccount(id string, patch core.AccountPatch) (core.AccountInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.findLocked(id)
	if a == nil {
		return core.AccountInfo{}, fmt.Errorf("%w: %q", core.ErrAccountNotFound, id)
	}
	a.Update(func(info *core.AccountInfo) {
		if patch.Label != nil {
			info.Label = *patch.Label
		}
		if patch.ReadOnly != nil {
			info.ReadOnly = *patch.ReadOnly
		}
	})
	m.notifyLocked(core.NotifyAccount, id)
	info := a.Info()
	info.IsDefault = id == m.def
	return info, nil
}

func (m *Manager) RemoveAccount(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	idx := slices.IndexFunc(m.accounts, func(a *Account) bool { return a.ID() == id })
	if idx < 0 {
		return fmt.Errorf("%w: %q", core.ErrAccountNotFound, id)
	}
	m.accounts = slices.Delete(m.accounts, idx, idx+1)
	delete(m.logins, id)
	if m.def == id {
		m.def = ""
		if len(m.accounts) > 0 {
			m.def = m.accounts[0].ID()
		}
	}
	m.notifyLocked(core.NotifyAccount, id)
	return nil
}

func (m *Manager) LoginBegin(_ context.Context, accountID string) (core.LoginStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.NoCredentials {
		return core.LoginStatus{}, core.ErrNoCredentials
	}
	if accountID == "" {
		if len(m.accounts)+len(m.pending) >= core.MaxAccounts {
			return core.LoginStatus{}, core.ErrAccountLimit
		}
		m.nextID++
		accountID = fmt.Sprintf("fake%02d", m.nextID)
		m.pending[accountID] = true
	} else if m.findLocked(accountID) == nil && !m.pending[accountID] {
		return core.LoginStatus{}, fmt.Errorf("%w: %q", core.ErrAccountNotFound, accountID)
	}
	st := &core.LoginStatus{AccountID: accountID, Step: core.LoginStepStart}
	m.logins[accountID] = st
	m.notifyLocked(core.NotifyLogin, accountID)
	return *st, nil
}

// login returns the login in the expected step. m.mu must be held.
func (m *Manager) login(id string, steps ...core.LoginStep) (*core.LoginStatus, error) {
	st, ok := m.logins[id]
	if !ok {
		return nil, core.ErrNoLogin
	}
	if !slices.Contains(steps, st.Step) {
		return nil, fmt.Errorf("%w: login is at step %q", core.ErrLoginState, st.Step)
	}
	st.Error, st.ErrorCode, st.RetryAfter = "", "", 0
	return st, nil
}

func digits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (m *Manager) LoginSendCode(_ context.Context, id, phone string) (core.LoginStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := m.login(id, core.LoginStepStart, core.LoginStepCode, core.LoginStepQR)
	if err != nil {
		return core.LoginStatus{}, err
	}
	phone = digits(phone)
	if len(phone) < 7 {
		st.Error, st.ErrorCode = "The phone number is invalid.", "PHONE_NUMBER_INVALID"
		return *st, nil
	}
	st.Step, st.Phone = core.LoginStepCode, phone
	st.QRURL, st.QRExpires = "", time.Time{}
	st.CodeType, st.CodeLength, st.NextCodeType = "app", len(m.Code), "sms"
	st.ResendAt = time.Now().Add(30 * time.Second)
	m.notifyLocked(core.NotifyLogin, id)
	return *st, nil
}

func (m *Manager) LoginResendCode(_ context.Context, id string) (core.LoginStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := m.login(id, core.LoginStepCode)
	if err != nil {
		return core.LoginStatus{}, err
	}
	st.CodeType, st.NextCodeType, st.ResendAt = "sms", "", time.Time{}
	m.notifyLocked(core.NotifyLogin, id)
	return *st, nil
}

func (m *Manager) LoginSubmitCode(_ context.Context, id, code string) (core.LoginStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := m.login(id, core.LoginStepCode)
	if err != nil {
		return core.LoginStatus{}, err
	}
	if strings.TrimSpace(code) != m.Code {
		st.Error, st.ErrorCode = "The code is invalid.", "PHONE_CODE_INVALID"
		return *st, nil
	}
	if m.Password != "" {
		st.Step, st.PasswordHint = core.LoginStepPassword, "fake hint"
		m.notifyLocked(core.NotifyLogin, id)
		return *st, nil
	}
	return m.finishLocked(st), nil
}

func (m *Manager) LoginSubmitPassword(_ context.Context, id, password string) (core.LoginStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := m.login(id, core.LoginStepPassword)
	if err != nil {
		return core.LoginStatus{}, err
	}
	if password != m.Password {
		st.Error, st.ErrorCode = "The password is incorrect.", "PASSWORD_HASH_INVALID"
		return *st, nil
	}
	return m.finishLocked(st), nil
}

func (m *Manager) LoginStartQR(_ context.Context, id string) (core.LoginStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := m.login(id, core.LoginStepStart, core.LoginStepCode, core.LoginStepQR)
	if err != nil {
		return core.LoginStatus{}, err
	}
	st.Step = core.LoginStepQR
	st.QRURL = "tg://login?token=ZmFrZS10b2tlbi0" + strconv.FormatInt(time.Now().UnixNano(), 36)
	st.QRExpires = time.Now().Add(30 * time.Second)
	m.notifyLocked(core.NotifyLogin, id)
	return *st, nil
}

// ScanQR simulates scanning the QR code of a login in LoginStepQR.
func (m *Manager) ScanQR(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := m.login(id, core.LoginStepQR)
	if err != nil {
		return err
	}
	if m.Password != "" {
		st.Step, st.PasswordHint = core.LoginStepPassword, "fake hint"
		st.QRURL, st.QRExpires = "", time.Time{}
		m.notifyLocked(core.NotifyLogin, id)
		return nil
	}
	m.finishLocked(st)
	return nil
}

func (m *Manager) finishLocked(st *core.LoginStatus) core.LoginStatus {
	id := st.AccountID
	var info core.AccountInfo
	if existing := m.findLocked(id); existing != nil {
		existing.Update(func(i *core.AccountInfo) { i.State, i.Error = core.StateReady, "" })
		info = existing.Info()
	} else {
		m.nextUser++
		phone := st.Phone
		if phone == "" {
			phone = "1555000" + strconv.FormatInt(m.nextUser, 10)
		}
		info = m.addLocked(core.AccountInfo{
			ID:        id,
			UserID:    m.nextUser,
			FirstName: "Fake",
			LastName:  "User " + strconv.FormatInt(m.nextUser, 10),
			Username:  "fake" + strconv.FormatInt(m.nextUser, 10),
			Phone:     phone,
		}, nil).Info()
	}
	delete(m.pending, id)
	info.IsDefault = id == m.def
	*st = core.LoginStatus{AccountID: id, Step: core.LoginStepDone, Account: &info}
	m.notifyLocked(core.NotifyLogin, id)
	return *st
}

func (m *Manager) LoginStatus(id string) (core.LoginStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.logins[id]
	if !ok {
		return core.LoginStatus{}, core.ErrNoLogin
	}
	return *st, nil
}

func (m *Manager) LoginCancel(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.logins[id]; !ok {
		return core.ErrNoLogin
	}
	delete(m.logins, id)
	delete(m.pending, id)
	m.notifyLocked(core.NotifyLogin, id)
	return nil
}

func (m *Manager) Subscribe() (<-chan core.Notification, func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch := make(chan core.Notification, 32)
	id := m.nextSub
	m.nextSub++
	m.subs[id] = ch
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			delete(m.subs, id)
			close(ch)
		})
	}
}

// Account is a fake core.Account.
type Account struct {
	mu      sync.Mutex
	info    core.AccountInfo
	api     *tg.Client
	peers   *peers.Manager
	feed    *Feed
	dir     string
	dirOnce sync.Once
}

var _ core.Account = (*Account)(nil)

// NewAccount returns a fake account whose API requests are handled by invoker
// (nil: every request fails).
func NewAccount(info core.AccountInfo, invoker tg.Invoker) *Account {
	if invoker == nil {
		invoker = noInvoker{}
	}
	api := tg.NewClient(invoker)
	return &Account{
		info:  info,
		api:   api,
		peers: peers.Options{}.Build(api),
		feed:  NewFeed(1000),
	}
}

type noInvoker struct{}

func (noInvoker) Invoke(context.Context, bin.Encoder, bin.Decoder) error {
	return errors.New("coretest: fake account has no invoker")
}

// Update changes the account info.
func (a *Account) Update(fn func(*core.AccountInfo)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	fn(&a.info)
}

// Feed returns the event feed to push fake events to.
func (a *Account) Feed() *Feed { return a.feed }

func (a *Account) ID() string { return a.Info().ID }

func (a *Account) Info() core.AccountInfo {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.info
}

func (a *Account) Ready() error {
	if info := a.Info(); info.State != core.StateReady {
		return fmt.Errorf("%w: account %q is %s", core.ErrNotReady, info.DisplayName(), info.State)
	}
	return nil
}

func (a *Account) API() *tg.Client          { return a.api }
func (a *Account) Client() *telegram.Client { return nil }
func (a *Account) Peers() *peers.Manager    { return a.peers }
func (a *Account) Sender() *message.Sender  { return message.NewSender(a.api) }
func (a *Account) Events() core.EventFeed   { return a.feed }

func (a *Account) Self() *tg.User {
	info := a.Info()
	if info.UserID == 0 {
		return nil
	}
	return &tg.User{
		ID: info.UserID, Self: true, FirstName: info.FirstName, LastName: info.LastName,
		Username: info.Username, Phone: info.Phone, Premium: info.Premium,
	}
}

// ResolvePeer supports "me"/"self", numeric chat IDs and usernames, through
// the in-memory peer manager of the fake (fill it with Peers().Apply).
func (a *Account) ResolvePeer(ctx context.Context, ref string) (peers.Peer, error) {
	ref = strings.TrimSpace(ref)
	switch strings.ToLower(ref) {
	case "me", "self":
		if self := a.Self(); self != nil {
			return a.peers.User(self), nil
		}
		return nil, core.ErrNotReady
	}
	// "+15551234567" is a phone number, not a numeric chat ID: ParseInt would
	// accept the leading plus sign.
	if strings.HasPrefix(ref, "+") {
		user, err := a.peers.ResolvePhone(ctx, ref)
		if err != nil {
			return nil, err
		}
		return user, nil
	}
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		return a.peers.ResolveTDLibID(ctx, constant.TDLibPeerID(id))
	}
	return a.peers.Resolve(ctx, ref)
}

func (a *Account) DownloadDir() string {
	a.dirOnce.Do(func() {
		dir, err := os.MkdirTemp("", "tgmcp-fake-downloads-")
		if err != nil {
			dir = os.TempDir()
		}
		a.dir = dir
	})
	return a.dir
}

// Feed is an in-memory core.EventFeed.
type Feed struct {
	mu     sync.Mutex
	events []core.Event
	limit  int
	seq    uint64
	wake   chan struct{}
}

var _ core.EventFeed = (*Feed)(nil)

// NewFeed returns a feed that keeps the latest limit events.
func NewFeed(limit int) *Feed {
	return &Feed{limit: limit, wake: make(chan struct{})}
}

// Push appends an event, assigning Seq and, if zero, Time.
func (f *Feed) Push(e core.Event) uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	e.Seq = f.seq
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	f.events = append(f.events, e)
	if len(f.events) > f.limit {
		f.events = slices.Delete(f.events, 0, len(f.events)-f.limit)
	}
	close(f.wake)
	f.wake = make(chan struct{})
	return e.Seq
}

func (f *Feed) Since(after uint64, limit int) ([]core.Event, uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.Event
	for _, e := range f.events {
		if e.Seq > after {
			out = append(out, e)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, f.seq
}

func (f *Feed) Wait(ctx context.Context, after uint64) (uint64, error) {
	for {
		f.mu.Lock()
		seq, wake := f.seq, f.wake
		f.mu.Unlock()
		if seq > after {
			return seq, nil
		}
		select {
		case <-ctx.Done():
			return seq, ctx.Err()
		case <-wake:
		}
	}
}
