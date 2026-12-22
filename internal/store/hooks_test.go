package store

import (
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChatHooks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s, err := Open(path)
	require.NoError(t, err)
	require.NoError(t, s.PutAccount(AccountRecord{ID: "main"}))

	_, err = s.PutChatHook(ChatHook{AccountID: "gone", ChatID: 10, WebhookURL: "https://example.com/a"})
	require.ErrorIs(t, err, ErrNotFound)
	hook := ChatHook{AccountID: "main", ChatID: 10, WebhookURL: "https://example.com/a"}
	first, err := s.PutChatHook(hook)
	require.NoError(t, err)
	require.NotEmpty(t, first.ID)

	require.NoError(t, s.AdvanceChatHook(first.ID, 50))
	require.NoError(t, s.AdvanceChatHook(first.ID, 40), "the position never moves back")
	assert.ErrorIs(t, s.AdvanceChatHook("nope", 1), ErrNotFound)

	hook.Note = "again"
	again, err := s.PutChatHook(hook)
	require.NoError(t, err)
	assert.Equal(t, first.ID, again.ID, "the same webhook on the same chat is one hook")
	assert.Equal(t, 50, again.ReadUpTo, "and keeps its position")
	hook.WebhookURL = "https://example.com/b"
	second, err := s.PutChatHook(hook)
	require.NoError(t, err)
	assert.NotEqual(t, first.ID, second.ID, "two agents may watch one chat")

	hook.WebhookURL = "http://example.com/s3cr3t"
	_, err = s.PutChatHook(hook)
	require.ErrorIs(t, err, ErrInvalidInput)
	assert.NotContains(t, err.Error(), "s3cr3t")

	require.NoError(t, s.SetChatHookPending(first.ID, true))
	again.Pending = true
	kept, err := s.PutChatHook(again)
	require.NoError(t, err)
	assert.True(t, kept.Pending, "a call that is due stays due when the hook is set again")
	require.NoError(t, s.SetChatHookPending("nope", true))

	// The hooks survive a restart.
	s, err = Open(path)
	require.NoError(t, err)
	assert.Equal(t, []ChatHook{again, second}, s.ChatHooks())

	require.NoError(t, s.DeleteChatHook(first.ID))
	assert.ErrorIs(t, s.DeleteChatHook(first.ID), ErrNotFound)
	assert.Len(t, s.ChatHooks(), 1)

	for i := range MaxChatHooks - 1 {
		_, err = s.PutChatHook(ChatHook{AccountID: "main", ChatID: 100, WebhookURL: "https://example.com/" + strconv.Itoa(i)})
		require.NoError(t, err)
	}
	_, err = s.PutChatHook(ChatHook{AccountID: "main", ChatID: 101, WebhookURL: "https://example.com/x"})
	require.ErrorIs(t, err, ErrInvalidInput)

	// Hooks go with their account.
	require.NoError(t, s.DeleteAccount("main"))
	assert.Empty(t, s.ChatHooks())
}
