// Package audit records MCP tool calls: a JSON-lines file for the record and
// an in-memory ring buffer for the admin UI.
//
// Entries never contain message texts or other tool arguments in full: tools
// pass a short, already redacted summary.
package audit

import (
	"encoding/json"
	"os"
	"sync"
	"time"
)

// Entry is one tool call.
type Entry struct {
	Time time.Time `json:"time"`
	// Tool is the MCP tool name.
	Tool string `json:"tool"`
	// Class is the tool class: read, write or destructive.
	Class string `json:"class"`
	// Token is the name of the access token that made the call ("stdio" for
	// the local bridge), TokenID its ID.
	Token   string `json:"token,omitempty"`
	TokenID string `json:"token_id,omitempty"`
	// Account is the ID of the Telegram account the call acted on.
	Account string `json:"account,omitempty"`
	// Target is a short description of what was acted on, e.g. a chat ID.
	Target string `json:"target,omitempty"`
	// OK is false if the tool returned an error; Error is its message.
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
	DurationMS int64  `json:"duration_ms"`
}

// Log is an audit log. The zero value is not usable: use New. A nil *Log is
// valid and discards everything.
type Log struct {
	mu   sync.Mutex
	file *os.File
	ring []Entry
	next int
	full bool
}

const ringSize = 500

// maxFileSize is the size after which the file is rotated to <path>.1.
const maxFileSize = 10 << 20

// New opens the audit log, appending to path. An empty path keeps entries in
// memory only.
func New(path string) (*Log, error) {
	l := &Log{ring: make([]Entry, ringSize)}
	if path == "" {
		return l, nil
	}
	if st, err := os.Stat(path); err == nil && st.Size() > maxFileSize {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	l.file = f
	return l, nil
}

// Record adds an entry. It never fails: a write error only loses the file
// copy.
func (l *Log) Record(e Entry) {
	if l == nil {
		return
	}
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	if len(e.Error) > 500 {
		e.Error = e.Error[:500]
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ring[l.next] = e
	l.next = (l.next + 1) % len(l.ring)
	if l.next == 0 {
		l.full = true
	}
	if l.file != nil {
		if data, err := json.Marshal(e); err == nil {
			_, _ = l.file.Write(append(data, '\n'))
		}
	}
}

// Recent returns up to n latest entries, newest first.
func (l *Log) Recent(n int) []Entry {
	if l == nil || n <= 0 {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	count := l.next
	if l.full {
		count = len(l.ring)
	}
	if n > count {
		n = count
	}
	out := make([]Entry, 0, n)
	for i := 1; i <= n; i++ {
		idx := (l.next - i + len(l.ring)) % len(l.ring)
		out = append(out, l.ring[idx])
	}
	return out
}

// Close closes the file.
func (l *Log) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}
