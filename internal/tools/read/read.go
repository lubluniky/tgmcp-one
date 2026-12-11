// Package readtools contains the MCP tools that only read from Telegram:
// accounts, chats, messages, search, users, contacts, updates and media
// downloads. All of them are of class core.ClassRead.
//
// The tools follow the conventions of package toolkit. Each one makes a
// small, bounded number of Telegram requests and never retries.
package readtools

import (
	"unicode/utf8"

	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// Register adds the read tools to the registry.
//
// FROZEN SIGNATURE: called by internal/mcpserver.
func Register(r *toolkit.Registry) {
	registerAccountTools(r)
	registerChatTools(r)
	registerMessageTools(r)
	registerSearchTools(r)
	registerPeopleTools(r)
	registerLiveTools(r)
	registerMediaTools(r)
}

// readSpec returns the spec of a read tool. All read tools are idempotent.
func readSpec(name, title, description string) toolkit.Spec {
	return toolkit.Spec{
		Name:        name,
		Title:       title,
		Description: description,
		Class:       core.ClassRead,
		Idempotent:  true,
	}
}

const (
	// defaultPage and maxPage size the pages of message and chat lists.
	defaultPage = 30
	maxPage     = 100

	// textBudget caps the total length of message texts in one result, in
	// characters. A page that would exceed it is cut short and continued by
	// its cursor, so nothing is lost.
	textBudget = 60000
)

// messagePage is the content of a messages.Messages response.
type messagePage struct {
	messages []tg.MessageClass
	entities tg.Entities
	// total is the number of messages that match on the server, when
	// Telegram tells; otherwise the number of messages in the page.
	total int
	// nextRate is the paging value of a global search.
	nextRate int
	// complete: Telegram sent the whole list (messages.messages), so nothing
	// lies beyond the page in either direction.
	complete bool
	// inexact: total is only an estimate.
	inexact bool
}

// unpackMessages reads a messages.Messages response of any kind.
func unpackMessages(res tg.MessagesMessagesClass) messagePage {
	modified, ok := res.AsModified()
	if !ok {
		return messagePage{}
	}
	page := messagePage{
		messages: modified.GetMessages(),
		entities: toolkit.EntitiesFrom(modified.GetUsers(), modified.GetChats()),
	}
	page.total = len(page.messages)
	switch v := res.(type) {
	case *tg.MessagesMessages:
		page.complete = true
	case *tg.MessagesMessagesSlice:
		page.total, page.nextRate, page.inexact = v.Count, v.NextRate, v.Inexact
	case *tg.MessagesChannelMessages:
		page.total, page.inexact = v.Count, v.Inexact
	}
	return page
}

// hasMore reports whether more results may follow the page; first tells that
// the page is the first one of its list.
//
// A page shorter than the limit is not the end: Telegram may return fewer
// results than requested (messages it does not show, a page size of its own
// choice). Only the complete list, an empty page, or — for the first page —
// a page that holds everything Telegram counted ends a list. The price is
// one more call that comes back empty.
func (p messagePage) hasMore(first bool) bool {
	// Empty messages are placeholders, not results: they neither show that
	// more follows nor count towards the total.
	n := 0
	for _, m := range p.messages {
		if _, empty := m.(*tg.MessageEmpty); !empty && m != nil {
			n++
		}
	}
	switch {
	case n == 0 || p.complete:
		return false
	case first && !p.inexact && p.total > 0 && n >= p.total:
		return false
	}
	return true
}

// messageID returns the ID of a message of any kind, 0 for nil.
func messageID(m tg.MessageClass) int {
	if m == nil {
		return 0
	}
	return m.GetID()
}

// messageDate returns the send date of a message, 0 if it has none.
func messageDate(m tg.MessageClass) int {
	switch v := m.(type) {
	case *tg.Message:
		return v.Date
	case *tg.MessageService:
		return v.Date
	}
	return 0
}

// messagePeer returns the chat of a message, nil if it has none.
func messagePeer(m tg.MessageClass) tg.PeerClass {
	switch v := m.(type) {
	case *tg.Message:
		return v.PeerID
	case *tg.MessageService:
		return v.PeerID
	case *tg.MessageEmpty:
		return v.PeerID
	}
	return nil
}

// fitAround keeps the messages around the one with the given ID whose texts
// fit into textBudget, at least one, growing the window to both sides: it
// returns the range [from, to) of msgs, which are sorted by ID.
func fitAround(msgs []*toolkit.Message, id int) (from, to int) {
	if len(msgs) == 0 {
		return 0, 0
	}
	size := func(m *toolkit.Message) int {
		return utf8.RuneCountInString(m.Text) + utf8.RuneCountInString(m.Action)
	}
	center := len(msgs) - 1
	for i, m := range msgs {
		if m.ID >= id {
			center = i
			break
		}
	}
	from, to = center, center+1
	used := size(msgs[center])
	older, newer := true, true
	for older || newer {
		if newer = newer && to < len(msgs) && used+size(msgs[to]) <= textBudget; newer {
			used += size(msgs[to])
			to++
		}
		if older = older && from > 0 && used+size(msgs[from-1]) <= textBudget; older {
			used += size(msgs[from-1])
			from--
		}
	}
	return from, to
}

// fitBudget keeps the leading messages whose texts fit into textBudget, at
// least one, and reports how many were kept.
func fitBudget(msgs []*toolkit.Message) int {
	used := 0
	for i, m := range msgs {
		used += utf8.RuneCountInString(m.Text) + utf8.RuneCountInString(m.Action)
		if used > textBudget && i > 0 {
			return i
		}
	}
	return len(msgs)
}
