package commands

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

type Task struct {
	ID      string  `json:"id"`
	Account string  `json:"account"`
	Chat    int64   `json:"chat"`
	Message int     `json:"message"`
	Reply   int     `json:"reply,omitempty"`
	Topic   int     `json:"topic,omitempty"`
	Request Request `json:"request"`
}
type job struct {
	Task
	claimed  bool
	attempts int
	retry    time.Time
	expires  time.Time
}
type Service struct {
	lastClaim map[string]time.Time
	cfg       *Config
	log       *slog.Logger
	start     time.Time
	mu        sync.Mutex
	jobs      []*job
	wake      chan struct{}
	edits     [32]sync.Mutex
}

func Open(dir string, log *slog.Logger) (*Service, error) {
	cfg, err := load(dir)
	if err != nil || cfg == nil {
		return nil, err
	}
	return &Service{lastClaim: make(map[string]time.Time), cfg: cfg, log: log, start: time.Now(), wake: make(chan struct{}, 1)}, nil
}

func (s *Service) Run(ctx context.Context, m core.Manager) {
	var wg sync.WaitGroup
	for id := range s.cfg.Owners {
		wg.Go(func() {
			warned := false
			for ctx.Err() == nil {
				acc, err := m.Account(id)
				if err == nil && acc.ID() == id && acc.Info().UserID == s.cfg.Owners[id] {
					warned = false
					s.watch(ctx, acc)
				} else if !warned {
					s.log.Warn("commands: configured account missing or identity changed, retrying", "account", id)
					warned = true
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(15 * time.Second):
				}
			}
		})
	}
	wg.Go(func() { s.notify(ctx, m) })
	wg.Wait()
}

func (s *Service) owner(i core.AccountInfo) bool {
	return i.UserID > 0 && s.cfg.Owners[i.ID] == i.UserID && !i.ReadOnly && !i.Frozen
}

func (s *Service) watch(ctx context.Context, acc core.Account) {
	var seq uint64
	feed := acc.Events()
	// Suppress replay from a reconnect without retaining message texts.
	seen := make(map[[2]int64]int64)
	for ctx.Err() == nil {
		events, last := feed.Since(seq, 128)
		for _, ev := range events {
			seq = ev.Seq
			if ev.Kind != core.EventNewMessage || ev.Local {
				continue
			}
			msg, ok := ev.Message.(*tg.Message)
			if !ok || msg.Message == "" {
				continue
			}
			key, body := split(msg.Message)
			rule, ok := s.cfg.Commands[key]
			if !ok {
				continue
			}
			info := acc.Info()
			if !s.owner(info) || !eligible(msg, info.UserID, ev.Entities, s.start, time.Now()) {
				continue
			}
			chat := toolkit.PeerID(msg.PeerID)
			k := [2]int64{chat, int64(msg.ID)}
			if _, ok := seen[k]; ok {
				continue
			}
			for id, date := range seen {
				if date < time.Now().Unix()-120 {
					delete(seen, id)
				}
			}
			seen[k] = int64(msg.Date)
			t := Task{ID: rand.Text(), Account: acc.ID(), Chat: chat, Message: msg.ID}
			if h, ok := msg.ReplyTo.(*tg.MessageReplyHeader); ok && h.ReplyToPeerID == nil {
				t.Reply = h.ReplyToMsgID
				if h.ForumTopic {
					t.Topic = h.ReplyToTopID
					if t.Topic == 0 {
						t.Topic = t.Reply
						t.Reply = 0
					}
				}
			}
			s.handle(ctx, acc, t, key, body, rule)
		}
		if seq < last {
			continue
		}
		if _, err := feed.Wait(ctx, seq); err != nil {
			return
		}
	}
}

func eligible(m *tg.Message, self int64, ents tg.Entities, start, now time.Time) bool {
	date := time.Unix(int64(m.Date), 0)
	if self <= 0 || m.ID <= 0 || !date.After(start) || now.Sub(date) > time.Minute || date.After(now.Add(5*time.Second)) || m.EditDate != 0 || m.FromScheduled || m.Offline || m.Post || m.ViaBotID != 0 || m.ViaBusinessBotID != 0 {
		return false
	}
	if _, ok := m.GetFwdFrom(); ok {
		return false
	}
	if m.FromID != nil {
		user, ok := m.FromID.(*tg.PeerUser)
		if !ok || user.UserID != self {
			return false
		}
	}
	switch p := m.PeerID.(type) {
	case *tg.PeerUser:
		// Only the owner can write to Saved Messages; Telegram sets neither
		// the out flag nor from_id there. Forwards are rejected above.
		return m.Out || p.UserID == self
	case *tg.PeerChat:
		return m.Out
	case *tg.PeerChannel:
		ch := ents.Channels[p.ChannelID]
		return m.Out && m.FromID != nil && ch != nil && ch.Megagroup && !ch.Broadcast
	}
	return false
}

func (c *Config) help() string {
	var rows []string
	for k, r := range c.Commands {
		rows = append(rows, k+"  "+r.Help)
	}
	slices.Sort(rows)
	var profiles []string
	for k := range c.Profiles {
		profiles = append(profiles, "-"+k)
	}
	slices.Sort(profiles)
	if len(profiles) > 0 {
		rows = append(rows, "", strings.Join(profiles, "  "))
	}
	return strings.Join(rows, "\n")
}

func (s *Service) handle(ctx context.Context, acc core.Account, t Task, key, body string, r Rule) {
	switch r.Action {
	case "help":
		if body == "" {
			s.mu.Lock()
			last := s.lastClaim[t.Account]
			s.mu.Unlock()
			state := "No claim since startup"
			if !last.IsZero() {
				state = "Last claim " + time.Since(last).Round(time.Second).String() + " ago"
			}
			text := fmt.Sprintf("Telegram · online / MCP ↑ %s\n%s\n\n%s\n\n-model NAME · -agents 1…%d · -look 30m", time.Since(s.start).Round(time.Second), state, s.cfg.help(), s.cfg.MaxAgents)
			s.show(ctx, acc, t, text)
		}
		return
	case "cancel":
		if body != "" {
			return
		}
		target := s.cancel(t)
		if target != nil {
			s.show(ctx, acc, *target, "⏹ Cancelled")
			s.show(ctx, acc, t, "⏹ Cancelled")
		} else {
			s.show(ctx, acc, t, "No active command")
		}
		return
	}
	req, err := s.cfg.parse(key, body, time.Now())
	if err != nil || req.Text == "" && (req.Instruction == "" || r.NeedsInput) && t.Reply == 0 && req.WatchUntil == "" {
		// Preserve the original text so the owner can correct it.
		return
	}
	t.Request = req
	s.mu.Lock()
	s.prune()
	if len(s.jobs) >= 128 {
		s.mu.Unlock()
		s.show(ctx, acc, t, "Queue full")
		return
	}
	s.jobs = append(s.jobs, &job{Task: t, expires: time.Now().Add(30 * time.Minute)})
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Call under mu. Completed jobs are removed immediately.
func (s *Service) prune() {
	now := time.Now()
	s.jobs = slices.DeleteFunc(s.jobs, func(j *job) bool { return !now.Before(j.expires) })
}

func (s *Service) cancel(t Task) *Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	for i, j := range slices.Backward(s.jobs) {
		if j.Account == t.Account && j.Chat == t.Chat && j.Topic == t.Topic && (t.Reply == 0 || j.Message == t.Reply) {
			s.jobs = slices.Delete(s.jobs, i, i+1)
			return &j.Task
		}
	}
	return nil
}

func (s *Service) show(ctx context.Context, acc core.Account, t Task, text string) {
	mu := &s.edits[t.Message%len(s.edits)]
	mu.Lock()
	defer mu.Unlock()
	if err := s.edit(ctx, acc, t, text); err != nil {
		s.log.Warn("commands: Telegram edit failed")
	}
}

func (s *Service) edit(ctx context.Context, acc core.Account, t Task, text string) error {
	if acc.ID() != t.Account || !s.owner(acc.Info()) {
		return errors.New("command account unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	p, err := acc.ResolvePeer(ctx, strconv.FormatInt(t.Chat, 10))
	if err != nil {
		return err
	}
	_, err = acc.API().MessagesEditMessage(ctx, &tg.MessagesEditMessageRequest{ID: t.Message, Peer: p.InputPeer(), Message: text, NoWebpage: true})
	if tgerr.Is(err, "MESSAGE_NOT_MODIFIED") {
		return nil
	}
	return err
}

// Webhook credentials and Telegram data never appear in the request body or logs.
func (s *Service) notify(ctx context.Context, m core.Manager) {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.wake:
		}
		for route, batch := range s.due(m, time.Now()) {
			endpoint := "http://127.0.0.1:" + strconv.Itoa(s.cfg.Port) + "/wake/" + route
			req, err := signedRequest(ctx, endpoint, route, s.cfg.Key, time.Now())
			if err != nil {
				continue
			}
			res, err := client.Do(req)
			if err != nil {
				s.log.Warn("commands: webhook unavailable")
				continue
			}
			res.Body.Close()
			if res.StatusCode/100 == 2 {
				s.mu.Lock()
				for _, j := range batch {
					j.attempts = maxAttempts
				}
				s.mu.Unlock()
			} else {
				s.log.Warn("commands: webhook rejected", "status", res.StatusCode)
			}
		}
	}
}

const maxAttempts = 4

// A successful handoff needs no retry even when the thread is busy.
// Coalesce pending commands per route and bound failed deliveries.
func (s *Service) due(m core.Manager, now time.Time) map[string][]*job {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	batch := make(map[string][]*job)
	for _, j := range s.jobs {
		route := j.Request.Profile.Route
		if j.claimed || !s.cfg.Routes[route] || j.attempts >= maxAttempts || now.Before(j.retry) {
			continue
		}
		acc, err := m.Account(j.Account)
		if err != nil || acc.ID() != j.Account || !s.owner(acc.Info()) || acc.Ready() != nil {
			continue
		}
		j.retry = now.Add(30 * time.Second << j.attempts)
		j.attempts++
		batch[route] = append(batch[route], j)
	}
	return batch
}
