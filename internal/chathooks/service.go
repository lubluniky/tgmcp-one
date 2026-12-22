// Package chathooks lets an agent attach itself to a chat: when a message
// arrives there, tgmcp calls a webhook of the application the agent runs in,
// which wakes the agent, so that it need not look at the chat on a schedule.
//
// A hook fires for messages of anybody. So the call carries nothing but the ID
// of the hook, and, because the address comes from an agent that reads other
// people's messages, it can only be an address of that application
// (ValidateURL). The agent reads what is new through the MCP tools (tools.go).
package chathooks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/gotd/td/constant"
	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/chathooks/clock"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/store"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// Limits of chat hooks.
const (
	// DefaultInterval is the shortest time between two calls of a hook
	// unless it says otherwise; MinInterval and MaxInterval bound it.
	DefaultInterval = 30 * time.Second
	MinInterval     = 5 * time.Second
	MaxInterval     = 24 * time.Hour

	// webhookHost is where the webhooks of T3 scheduled tasks live.
	webhookHost = "relay.t3.codes"
	// maxAttempts is how often a call that fails is made before the hook
	// waits for the next message.
	maxAttempts = 8
)

// Options configure the Service.
type Options struct {
	// Manager owns the accounts whose chats are watched.
	Manager core.Manager
	// Store keeps the hooks.
	Store *store.Store
	// Logger is the structured logger. Nil discards logs.
	Logger *slog.Logger
	// Clock is the time source. Nil means the system clock.
	Clock clock.Clock
}

// Service watches the accounts and calls the webhooks of the hooks. It is
// safe for concurrent use.
type Service struct {
	manager core.Manager
	store   *store.Store
	log     *slog.Logger
	clock   clock.Clock
	client  *http.Client

	mu sync.Mutex
	// states is the state of the hooks by ID; wake makes the caller look at
	// them again.
	states map[string]*hookState
	wake   chan struct{}
}

// New returns the service. Nothing runs until Run.
func New(opts Options) (*Service, error) {
	if opts.Manager == nil || opts.Store == nil {
		return nil, errors.New("chathooks: Manager and Store are required")
	}
	s := &Service{
		manager: opts.Manager, store: opts.Store, log: opts.Logger, clock: opts.Clock,
		client: newClient(), states: map[string]*hookState{}, wake: make(chan struct{}, 1),
	}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	if s.clock == nil {
		s.clock = clock.System()
	}
	return s, nil
}

// Run watches the accounts and makes the calls until ctx is done. It returns
// when everything has stopped.
func (s *Service) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { s.watchAccounts(ctx) })
	wg.Go(func() { s.runCalls(ctx) })
	wg.Wait()
}

// ValidateURL accepts the webhook URL of a T3 scheduled task. The error
// never quotes the URL.
func ValidateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != webhookHost || u.User != nil || len(u.Path) < 2 {
		return fmt.Errorf("%w: the webhook URL must be the webhookUrl of a T3 scheduled task (https://%s/…)", store.ErrInvalidInput, webhookHost)
	}
	return nil
}

// hookState is what is known about a hook since the daemon started.
type hookState struct {
	// lastMessageID is the newest message the hook fired for, firedAt when
	// it fired last.
	lastMessageID int
	firedAt       time.Time
	// pending: the hook fired and no successful call covers it yet.
	pending bool
	// attempts counts the failed calls since the last success, lastCall is
	// the time of the last call, lastError what was wrong with it.
	attempts  int
	lastCall  time.Time
	lastError string
}

// due returns when the next call is to be made for a pending hook.
func (st *hookState) due(h store.ChatHook) time.Time {
	switch {
	case st.lastCall.IsZero():
		return st.firedAt
	case st.attempts > 0:
		return st.lastCall.Add(max(retryDelay(st.attempts), interval(h)))
	}
	return st.lastCall.Add(interval(h))
}

func interval(h store.ChatHook) time.Duration {
	return max(time.Duration(h.MinIntervalSeconds)*time.Second, MinInterval)
}

// Hook is a chat hook with its state, without the webhook URL.
type Hook struct {
	ID          string
	AccountID   string
	ChatID      int64
	ChatTitle   string
	Note        string
	IncludeOwn  bool
	MinInterval time.Duration
	CreatedAt   time.Time
	// ReadUpTo is the newest message read through the hook, or that was there
	// when it was set; 0 if the chat was empty.
	ReadUpTo int
	// LastMessageID is the newest message the hook fired for since the
	// daemon started, 0 if there was none.
	LastMessageID int
	// LastCallAt is when the webhook was last called, LastError what went
	// wrong then.
	LastCallAt time.Time
	LastError  string
}

// Webhook returns the webhook URL of a hook, to attach another chat to it.
// It must not be shown to anybody.
func (s *Service) Webhook(id string) (string, bool) {
	for _, h := range s.store.ChatHooks() {
		if h.ID == id {
			return h.WebhookURL, true
		}
	}
	return "", false
}

// Advance records that the messages of a hook were read up to one.
func (s *Service) Advance(id string, readUpTo int) error {
	return s.store.AdvanceChatHook(id, readUpTo)
}

// Set attaches a webhook to a chat. The same webhook on the same chat
// replaces the earlier hook.
func (s *Service) Set(h store.ChatHook) (Hook, error) {
	if err := ValidateURL(h.WebhookURL); err != nil {
		return Hook{}, err
	}
	h.CreatedAt = s.clock.Now().UTC()
	saved, err := s.store.PutChatHook(h)
	if err != nil {
		return Hook{}, err
	}
	s.log.Info("chat hooks: hook set", "hook", saved.ID, "account", saved.AccountID, "chat", saved.ChatID)
	s.nudge()
	return s.view(saved), nil
}

// Remove detaches a hook. shared is how many other hooks call the same
// webhook.
func (s *Service) Remove(id string) (shared int, err error) {
	webhook, _ := s.Webhook(id)
	if err := s.store.DeleteChatHook(id); err != nil {
		return 0, err
	}
	for _, h := range s.store.ChatHooks() {
		if h.WebhookURL == webhook {
			shared++
		}
	}
	s.mu.Lock()
	delete(s.states, id)
	s.mu.Unlock()
	s.log.Info("chat hooks: hook removed", "hook", id)
	s.nudge()
	return shared, nil
}

// Hooks lists the hooks of the accounts allow accepts, oldest first.
func (s *Service) Hooks(allow func(accountID string) bool) []Hook {
	out := []Hook{}
	for _, h := range s.store.ChatHooks() {
		if allow(h.AccountID) {
			out = append(out, s.view(h))
		}
	}
	return out
}

func (s *Service) view(h store.ChatHook) Hook {
	v := Hook{
		ID: h.ID, AccountID: h.AccountID, ChatID: h.ChatID, ChatTitle: h.ChatTitle, Note: h.Note,
		IncludeOwn: h.IncludeOwn, MinInterval: interval(h), CreatedAt: h.CreatedAt,
		ReadUpTo: h.ReadUpTo,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.states[h.ID]; st != nil {
		v.LastMessageID, v.LastCallAt, v.LastError = st.lastMessageID, st.lastCall, st.lastError
	}
	return v
}

func (s *Service) nudge() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// fire marks the hooks an event of an account is about: those of the chat a
// new message arrived in, or, when Telegram skipped updates, those of the
// chats whose messages may be missing.
func (s *Service) fire(acc core.Account, e core.Event) {
	var matches func(h store.ChatHook) bool
	messageID := 0
	switch e.Kind {
	case core.EventNewMessage:
		msg, ok := e.Message.(*tg.Message)
		if !ok {
			return
		}
		chatID := toolkit.PeerID(msg.PeerID)
		own := msg.Out || (chatID > 0 && chatID == acc.Info().UserID)
		messageID = msg.ID
		matches = func(h store.ChatHook) bool {
			// What this daemon sent never counts: an agent that answers in
			// the chat would wake itself forever. Nor does what was written
			// before the hook was set: the feed is read from its beginning,
			// and Telegram delivers what was missed while offline.
			return h.ChatID == chatID && (!own || h.IncludeOwn && !e.Local) && int64(msg.Date) >= h.CreatedAt.Unix()
		}
	case core.EventGap:
		// Nobody knows whether a message was among what is missing. The
		// agent looks: read_hook reads on from its position.
		matches = func(h store.ChatHook) bool {
			if e.Time.Before(h.CreatedAt) {
				return false
			}
			if e.ChannelID != 0 {
				return h.ChatID == toolkit.ChannelChatID(e.ChannelID)
			}
			return !isChannel(h.ChatID)
		}
	default:
		return
	}
	s.mark(acc, messageID, matches)
}

// fireAll marks every hook of an account: events were lost before anybody
// looked at them, so nobody knows which chats they belong to.
func (s *Service) fireAll(acc core.Account) {
	s.mark(acc, 0, func(store.ChatHook) bool { return true })
}

// mark makes the hooks of an account that match pending. messageID is the
// message they fire for, 0 if it is not known.
func (s *Service) mark(acc core.Account, messageID int, matches func(h store.ChatHook) bool) {
	fired := false
	for _, h := range s.store.ChatHooks() {
		if h.AccountID != acc.ID() || !matches(h) {
			continue
		}
		s.mu.Lock()
		st := s.states[h.ID]
		if st == nil {
			st = &hookState{}
			s.states[h.ID] = st
		}
		if messageID == 0 || messageID > st.lastMessageID {
			if !st.pending && st.attempts > 0 {
				// The calls were given up: a new event starts them again.
				st.attempts = 0
			}
			st.lastMessageID, st.firedAt, st.pending = max(st.lastMessageID, messageID), s.clock.Now(), true
			s.savePending(h.ID, true)
			fired = true
		}
		s.mu.Unlock()
	}
	if fired {
		s.nudge()
	}
}

// isChannel tells whether a chat ID is one of a channel or supergroup, which
// have a sequence of updates of their own.
func isChannel(chatID int64) bool { return constant.TDLibPeerID(chatID).IsChannel() }

// next returns the pending hook whose call is due first.
func (s *Service) next() (hook store.ChatHook, at time.Time, ok bool) {
	hooks := s.store.ChatHooks()
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.states {
		// The hook went away with its account.
		if !slices.ContainsFunc(hooks, func(h store.ChatHook) bool { return h.ID == id }) {
			delete(s.states, id)
		}
	}
	for _, h := range hooks {
		st := s.states[h.ID]
		if st == nil || !st.pending {
			continue
		}
		if due := st.due(h); !ok || due.Before(at) {
			hook, at, ok = h, due, true
		}
	}
	return hook, at, ok
}

// call makes one call of a hook and records how it went.
func (s *Service) call(ctx context.Context, h store.ChatHook) {
	s.mu.Lock()
	st := s.states[h.ID]
	if st == nil {
		s.mu.Unlock()
		return
	}
	// Cleared before the call: a message that arrives during it asks for
	// another one.
	st.pending, st.lastCall = false, s.clock.Now()
	s.mu.Unlock()

	status, failure := s.post(ctx, h.WebhookURL, `{"event":"tgmcp_chat_hook","hook_id":"`+h.ID+`"}`)
	if ctx.Err() != nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if failure == "" {
		st.attempts, st.lastError = 0, ""
		s.savePending(h.ID, st.pending)
		s.log.Debug("chat hooks: the agent was called", "hook", h.ID)
		return
	}
	st.attempts++
	st.lastError = failure
	// An address that does not exist will not come back.
	gone := status == http.StatusNotFound || status == http.StatusGone
	if !gone && st.attempts < maxAttempts {
		st.pending = true
	}
	s.savePending(h.ID, st.pending)
	s.log.Warn("chat hooks: the call failed", "hook", h.ID, "reason", failure, "attempt", st.attempts, "retry", st.pending)
}

// savePending keeps in the store whether a call of a hook is still to be
// made. A failure costs at most a wake-up if the daemon ends right now.
func (s *Service) savePending(id string, pending bool) {
	if err := s.store.SetChatHookPending(id, pending); err != nil {
		s.log.Warn("chat hooks: save the state of a hook", "hook", id, "error", err)
	}
}

// resumePending takes up the calls that did not get through before the daemon
// ended.
func (s *Service) resumePending() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range s.store.ChatHooks() {
		if h.Pending && s.states[h.ID] == nil {
			s.states[h.ID] = &hookState{pending: true, firedAt: s.clock.Now()}
		}
	}
}

// runCalls makes the calls of the chat hooks until ctx is done.
func (s *Service) runCalls(ctx context.Context) {
	s.resumePending()
	for ctx.Err() == nil {
		var timer clock.Timer
		var due <-chan time.Time
		if h, at, ok := s.next(); ok {
			if !at.After(s.clock.Now()) {
				s.call(ctx, h)
				continue
			}
			timer = s.clock.NewTimerAt(at)
			due = timer.C()
		}
		select {
		case <-ctx.Done():
		case <-s.wake:
		case <-due:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}
