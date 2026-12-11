package tgcore

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
)

func TestEntitiesOf(t *testing.T) {
	user := &tg.User{ID: 1, AccessHash: 11}
	chat := &tg.Chat{ID: 2}
	channel := &tg.Channel{ID: 3, AccessHash: 33}
	users := []tg.UserClass{user}
	chats := []tg.ChatClass{chat, channel}

	// The shapes the generated client really decodes responses into.
	cases := map[string]struct {
		output    any
		wantUsers int
		wantChats int
	}{
		"messages.getDialogs (box)": {&tg.MessagesDialogsBox{Dialogs: &tg.MessagesDialogsSlice{Users: users, Chats: chats}}, 1, 2},
		"messages.getHistory (box)": {&tg.MessagesMessagesBox{Messages: &tg.MessagesChannelMessages{Users: users, Chats: chats}}, 1, 2},
		"users.getUsers (vector)":   {&tg.UserClassVector{Elems: users}, 1, 0},
		"contacts.resolveUsername":  {&tg.ContactsResolvedPeer{Peer: &tg.PeerUser{UserID: 1}, Users: users, Chats: chats}, 1, 2},
		"messages.getChats (box)":   {&tg.MessagesChatsBox{Chats: &tg.MessagesChats{Chats: chats}}, 0, 2},
		"sent message (box)":        {&tg.UpdatesBox{Updates: &tg.Updates{Users: users, Chats: chats}}, 1, 2},
		"users.getFullUser":         {&tg.UsersUserFull{Users: users, Chats: chats}, 1, 2},
		"auth.signIn (box)":         {&tg.AuthAuthorizationBox{Authorization: &tg.AuthAuthorization{User: user}}, 1, 0},
		"account.updateProfile":     {&tg.UserBox{User: user}, 1, 0},
		"no entities (box)":         {&tg.MessagesDialogsBox{Dialogs: &tg.MessagesDialogsNotModified{Count: 1}}, 0, 0},
		"no entities (struct)":      {&tg.Config{}, 0, 0},
		"bool":                      {&tg.BoolBox{Bool: &tg.BoolTrue{}}, 0, 0},
		"empty box":                 {&tg.MessagesDialogsBox{}, 0, 0},
		"nil":                       {nil, 0, 0},
		"nil pointer":               {(*tg.MessagesDialogsBox)(nil), 0, 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gotUsers, gotChats := entitiesOf(tc.output)
			require.Len(t, gotUsers, tc.wantUsers)
			require.Len(t, gotChats, tc.wantChats)
		})
	}
}

func TestHarvestMiddleware(t *testing.T) {
	var gotUsers []tg.UserClass
	calls := 0
	mw := harvestMiddleware{sink: func(_ context.Context, users []tg.UserClass, _ []tg.ChatClass) {
		calls++
		gotUsers = users
	}}

	fill := tg.Invoker(invokerFunc(func(_ context.Context, _ bin.Encoder, output bin.Decoder) error {
		if v, ok := output.(*tg.UserClassVector); ok {
			v.Elems = []tg.UserClass{&tg.User{ID: 5}}
		}
		return nil
	}))
	require.NoError(t, mw.Handle(fill)(context.Background(), &tg.UsersGetUsersRequest{}, &tg.UserClassVector{}))
	require.Equal(t, 1, calls)
	require.Len(t, gotUsers, 1)

	require.NoError(t, mw.Handle(fill)(context.Background(), &tg.HelpGetConfigRequest{}, &tg.Config{}))
	require.Equal(t, 1, calls, "responses without entities are skipped")

	failed := errors.New("boom")
	fail := tg.Invoker(invokerFunc(func(context.Context, bin.Encoder, bin.Decoder) error { return failed }))
	require.ErrorIs(t, mw.Handle(fail)(context.Background(), &tg.UsersGetUsersRequest{}, &tg.UserClassVector{}), failed)
	require.Equal(t, 1, calls, "failed requests are skipped")
}

func TestIsFileTransfer(t *testing.T) {
	require.True(t, isFileTransfer(&tg.UploadGetFileRequest{}))
	require.True(t, isFileTransfer(&tg.UploadSaveBigFilePartRequest{}))
	require.True(t, isFileTransfer(&tg.InvokeWithoutUpdatesRequest{Query: &tg.UploadSaveFilePartRequest{}}))
	require.False(t, isFileTransfer(&tg.MessagesSendMessageRequest{}))
	require.False(t, isFileTransfer(&tg.InvokeWithoutUpdatesRequest{}))
}

func TestRateMiddlewareBypass(t *testing.T) {
	calls := 0
	next := tg.Invoker(invokerFunc(func(context.Context, bin.Encoder, bin.Decoder) error {
		calls++
		return nil
	}))
	invoke := newRateMiddleware().Handle(next)

	// An expired context is refused by the limiter, so it shows which
	// requests are limited at all.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.Error(t, invoke(ctx, &tg.MessagesGetDialogsRequest{}, &tg.MessagesDialogsBox{}))
	require.Zero(t, calls)
	require.NoError(t, invoke(ctx, &tg.UploadGetFileRequest{}, &tg.UploadFileBox{}), "file parts are not limited")
	require.NoError(t, invoke(withDirect(ctx), &tg.AuthSendCodeRequest{}, &tg.AuthSentCodeBox{}), "logins are not limited")
	require.Equal(t, 2, calls)

	// The burst passes at once.
	for range requestBurst {
		require.NoError(t, invoke(context.Background(), &tg.MessagesGetDialogsRequest{}, &tg.MessagesDialogsBox{}))
	}
	require.Equal(t, 2+requestBurst, calls)
}

func TestIndexedUsernames(t *testing.T) {
	list := []tg.Username{{Username: "Extra_One", Active: true}, {Username: "disabled", Active: false}, {Active: true}}
	require.Equal(t, []string{"main", "extra_one"}, activeUsernames("Main", list))
	require.Empty(t, activeUsernames("", nil))
}
