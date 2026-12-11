package coretest

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

func TestPhoneLoginWithPassword(t *testing.T) {
	ctx := context.Background()
	m := NewManager()
	m.Password = "secret"
	events, cancel := m.Subscribe()
	defer cancel()

	st, err := m.LoginBegin(ctx, "")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepStart, st.Step)
	id := st.AccountID
	require.Empty(t, m.Accounts(), "an account being added is not listed yet")

	st, err = m.LoginSendCode(ctx, id, "12")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepStart, st.Step)
	require.Equal(t, "PHONE_NUMBER_INVALID", st.ErrorCode)

	st, err = m.LoginSendCode(ctx, id, "+1 (555) 000-1111")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepCode, st.Step)
	require.Equal(t, "15550001111", st.Phone)
	require.Empty(t, st.Error, "a successful step clears the previous error")

	st, err = m.LoginSubmitCode(ctx, id, "00000")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepCode, st.Step, "a wrong code keeps the step")
	require.Equal(t, "PHONE_CODE_INVALID", st.ErrorCode)

	_, err = m.LoginSubmitPassword(ctx, id, "secret")
	require.ErrorIs(t, err, core.ErrLoginState)

	st, err = m.LoginSubmitCode(ctx, id, "12345")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepPassword, st.Step)

	st, err = m.LoginSubmitPassword(ctx, id, "nope")
	require.NoError(t, err)
	require.Equal(t, "PASSWORD_HASH_INVALID", st.ErrorCode)

	st, err = m.LoginSubmitPassword(ctx, id, "secret")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepDone, st.Step)
	require.NotNil(t, st.Account)
	require.True(t, st.Account.IsDefault)

	accounts := m.Accounts()
	require.Len(t, accounts, 1)
	require.Equal(t, core.StateReady, accounts[0].State)

	select {
	case n := <-events:
		require.Equal(t, id, n.AccountID)
	case <-time.After(time.Second):
		t.Fatal("no notification")
	}
}

func TestQRLoginAndLimit(t *testing.T) {
	ctx := context.Background()
	m := NewManager()
	for range core.MaxAccounts - 1 {
		m.AddAccount(core.AccountInfo{FirstName: "A"}, nil)
	}

	st, err := m.LoginBegin(ctx, "")
	require.NoError(t, err)
	// The login in progress takes the last slot.
	_, err = m.LoginBegin(ctx, "")
	require.ErrorIs(t, err, core.ErrAccountLimit)

	st, err = m.LoginStartQR(ctx, st.AccountID)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepQR, st.Step)
	require.NotEmpty(t, st.QRURL)

	require.NoError(t, m.ScanQR(st.AccountID))
	st, err = m.LoginStatus(st.AccountID)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepDone, st.Step)
	require.Len(t, m.Accounts(), core.MaxAccounts)

	_, err = m.LoginBegin(ctx, "")
	require.ErrorIs(t, err, core.ErrAccountLimit)
}

func TestCancelFreesSlot(t *testing.T) {
	ctx := context.Background()
	m := NewManager()
	m.AddAccount(core.AccountInfo{}, nil)
	m.AddAccount(core.AccountInfo{}, nil)

	st, err := m.LoginBegin(ctx, "")
	require.NoError(t, err)
	require.NoError(t, m.LoginCancel(ctx, st.AccountID))
	_, err = m.LoginStatus(st.AccountID)
	require.ErrorIs(t, err, core.ErrNoLogin)

	_, err = m.LoginBegin(ctx, "")
	require.NoError(t, err, "a canceled login must free its slot")
}

func TestAccountLookup(t *testing.T) {
	m := NewManager()
	_, err := m.Account("")
	require.ErrorIs(t, err, core.ErrNoAccounts)

	a := m.AddAccount(core.AccountInfo{Label: "Work", Username: "ada", Phone: "15550001", UserID: 77}, nil)
	b := m.AddAccount(core.AccountInfo{Label: "home", Username: "bob", Phone: "15550002", UserID: 78}, nil)

	for _, ref := range []string{"", a.ID(), "work", "WORK", "@ada", "ada", "+15550001", "15550001", "77"} {
		got, err := m.Account(ref)
		require.NoError(t, err, ref)
		require.Equal(t, a.ID(), got.ID(), ref)
	}
	_, err = m.Account("nobody")
	require.ErrorIs(t, err, core.ErrAccountNotFound)

	require.NoError(t, m.SetDefault(b.ID()))
	got, err := m.Account("")
	require.NoError(t, err)
	require.Equal(t, b.ID(), got.ID())

	a.Update(func(i *core.AccountInfo) { i.State = core.StateAuthRequired })
	require.ErrorIs(t, a.Ready(), core.ErrNotReady)
	require.NoError(t, b.Ready())
}

func TestFeed(t *testing.T) {
	f := NewFeed(3)
	events, latest := f.Since(0, 10)
	require.Empty(t, events)
	require.Zero(t, latest)

	for range 5 {
		f.Push(core.Event{Kind: core.EventNewMessage})
	}
	events, latest = f.Since(0, 10)
	require.Len(t, events, 3, "only the newest events are kept")
	require.Equal(t, uint64(5), latest)
	require.Equal(t, uint64(3), events[0].Seq)

	events, _ = f.Since(4, 10)
	require.Len(t, events, 1)
	events, _ = f.Since(0, 2)
	require.Len(t, events, 2)

	// Wait returns at once when there is something newer.
	seq, err := f.Wait(context.Background(), 4)
	require.NoError(t, err)
	require.Equal(t, uint64(5), seq)

	// Wait blocks until a push.
	done := make(chan uint64, 1)
	go func() {
		seq, _ := f.Wait(context.Background(), 5)
		done <- seq
	}()
	select {
	case <-done:
		t.Fatal("Wait returned before a new event")
	case <-time.After(50 * time.Millisecond):
	}
	f.Push(core.Event{Kind: core.EventNewMessage})
	select {
	case seq := <-done:
		require.Equal(t, uint64(6), seq)
	case <-time.After(time.Second):
		t.Fatal("Wait did not wake up")
	}

	// Wait honors the context.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err = f.Wait(ctx, 6)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}
