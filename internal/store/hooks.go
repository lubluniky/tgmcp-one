package store

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
)

// MaxChatHooks bounds the chat hooks of the installation.
const MaxChatHooks = 50

// maxWebhookURLLength bounds the webhook URL of a hook.
const maxWebhookURLLength = 2048

// ChatHook wakes an agent when a message arrives in a chat (see
// internal/chathooks). Agents set and remove hooks themselves, through MCP
// tools.
//
// WebhookURL is a secret: whoever has it can wake the agent. It is never
// returned by a tool or an API, logged or put into an error message.
type ChatHook struct {
	ID        string `json:"id"`
	AccountID string `json:"account_id"`
	// ChatID is the chat in the Bot API / TDLib format; ChatTitle is what it
	// was called when the hook was set.
	ChatID     int64  `json:"chat_id"`
	ChatTitle  string `json:"chat_title,omitempty"`
	WebhookURL string `json:"webhook_url"`
	// Note is what the agent wrote down about the purpose of the hook.
	Note string `json:"note,omitempty"`
	// IncludeOwn makes messages the owner writes in another app count too.
	IncludeOwn bool `json:"include_own,omitempty"`
	// MinIntervalSeconds is the shortest time between two calls.
	MinIntervalSeconds int `json:"min_interval_seconds"`
	// ReadUpTo is the newest message the agent has read through the hook, or
	// that was there when the hook was set; 0 if the chat was empty.
	ReadUpTo  int       `json:"read_up_to,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// Pending: the hook fired and its call has not got through yet. It is
	// kept so that the call is made even if the daemon ends before.
	Pending bool `json:"pending,omitempty"`
}

// ChatHooks returns the hooks, oldest first.
func (s *Store) ChatHooks() []ChatHook {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.st.ChatHooks)
}

// PutChatHook saves a hook and returns it as stored. A hook of the same
// account and chat with the same webhook is replaced and keeps its ID,
// creation time and read position: setting a hook twice does not make two calls.
func (s *Store) PutChatHook(h ChatHook) (ChatHook, error) {
	if h.AccountID == "" || h.ChatID == 0 || h.WebhookURL == "" {
		return ChatHook{}, fmt.Errorf("%w: a hook needs an account, a chat and a webhook URL", ErrInvalidInput)
	}
	if err := validateWebhookURL(h.WebhookURL); err != nil {
		return ChatHook{}, err
	}
	id, err := randomID(8)
	if err != nil {
		return ChatHook{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// The account may have been removed, with its hooks, since the caller
	// looked it up.
	if !slices.ContainsFunc(s.st.Accounts, func(a AccountRecord) bool { return a.ID == h.AccountID }) {
		return ChatHook{}, fmt.Errorf("account %q: %w", h.AccountID, ErrNotFound)
	}
	prev := s.st.ChatHooks
	next := slices.Clone(prev)
	idx := slices.IndexFunc(next, func(have ChatHook) bool {
		return have.AccountID == h.AccountID && have.ChatID == h.ChatID && have.WebhookURL == h.WebhookURL
	})
	if idx >= 0 {
		h.ID, h.CreatedAt = next[idx].ID, next[idx].CreatedAt
		h.ReadUpTo, h.Pending = next[idx].ReadUpTo, next[idx].Pending
		next[idx] = h
	} else {
		if len(next) >= MaxChatHooks {
			return ChatHook{}, fmt.Errorf("%w: at most %d chat hooks are allowed: remove one first", ErrInvalidInput, MaxChatHooks)
		}
		h.ID = id
		next = append(next, h)
	}
	s.st.ChatHooks = next
	if err := s.saveLocked(); err != nil {
		s.st.ChatHooks = prev
		return ChatHook{}, err
	}
	return h, nil
}

// AdvanceChatHook records that the messages of a hook were read up to one. The
// position never moves back.
func (s *Store) AdvanceChatHook(id string, readUpTo int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := slices.IndexFunc(s.st.ChatHooks, func(h ChatHook) bool { return h.ID == id })
	if idx < 0 {
		return fmt.Errorf("chat hook %q: %w", id, ErrNotFound)
	}
	if readUpTo <= s.st.ChatHooks[idx].ReadUpTo {
		return nil
	}
	prev := s.st.ChatHooks
	s.st.ChatHooks = slices.Clone(prev)
	s.st.ChatHooks[idx].ReadUpTo = readUpTo
	if err := s.saveLocked(); err != nil {
		s.st.ChatHooks = prev
		return err
	}
	return nil
}

// SetChatHookPending records whether a call of a hook is still to be made. A
// hook that is gone is ignored.
func (s *Store) SetChatHookPending(id string, pending bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := slices.IndexFunc(s.st.ChatHooks, func(h ChatHook) bool { return h.ID == id })
	if idx < 0 || s.st.ChatHooks[idx].Pending == pending {
		return nil
	}
	prev := s.st.ChatHooks
	s.st.ChatHooks = slices.Clone(prev)
	s.st.ChatHooks[idx].Pending = pending
	if err := s.saveLocked(); err != nil {
		s.st.ChatHooks = prev
		return err
	}
	return nil
}

// DeleteChatHook removes a hook.
func (s *Store) DeleteChatHook(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := slices.IndexFunc(s.st.ChatHooks, func(h ChatHook) bool { return h.ID == id })
	if idx < 0 {
		return fmt.Errorf("chat hook %q: %w", id, ErrNotFound)
	}
	prev := s.st.ChatHooks
	s.st.ChatHooks = slices.Delete(slices.Clone(prev), idx, idx+1)
	if err := s.saveLocked(); err != nil {
		s.st.ChatHooks = prev
		return err
	}
	return nil
}

// validateWebhookURL accepts an https URL, or plain http to this machine only,
// as the URL is a secret that must not cross a network in the clear. Which
// hosts are called at all is decided in internal/chathooks. The error never
// quotes the URL.
func validateWebhookURL(raw string) error {
	invalid := fmt.Errorf("%w: the webhook URL must be an https:// address", ErrInvalidInput)
	if len(raw) > maxWebhookURLLength || strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return invalid
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.Fragment != "" {
		return invalid
	}
	if u.Scheme == "https" || u.Scheme == "http" && u.Hostname() == "127.0.0.1" {
		return nil
	}
	return invalid
}
