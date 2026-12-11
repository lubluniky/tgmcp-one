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
	mu sync.Mutex
	// path is the file entries are appended to. It is empty for a log that
	// has none: one that keeps entries in memory only, or a closed one.
	path string
	// file is nil without a path, and for as long as the file cannot be
	// opened after a rotation.
	file *os.File
	// size is the size of the file, counted here so that Record does not ask
	// the file system on every entry. limit is the size it must stay within.
	size, limit int64
	ring        []Entry
	next        int
	full        bool
}

const ringSize = 500

// maxFileSize is the size the file is kept within: an entry that would take
// it past that goes to a new file, and the full one becomes <path>.1.
const maxFileSize = 10 << 20

// New opens the audit log, appending to path. An empty path keeps entries in
// memory only.
//
// The file is rotated while the log is in use and not only when it is opened:
// every call is recorded, rejected ones too, so a client that calls a cheap
// tool in a loop would otherwise fill the disk. There is one older file,
// <path>.1, and each rotation replaces it, so the log takes at most twice
// maxFileSize.
func New(path string) (*Log, error) {
	l := &Log{ring: make([]Entry, ringSize), limit: maxFileSize}
	if path == "" {
		return l, nil
	}
	l.path = path
	if err := l.open(); err != nil {
		return nil, err
	}
	return l, nil
}

// open opens the file for appending and takes its size.
func (l *Log) open() error {
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	l.file, l.size = f, 0
	if st, err := f.Stat(); err == nil {
		l.size = st.Size()
	}
	return nil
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
	if l.path == "" {
		return
	}
	data, err := json.Marshal(e)
	if err != nil {
		return
	}
	data = append(data, '\n')
	// An entry larger than the limit still goes to a file of its own rather
	// than rotating an empty one.
	if l.file != nil && l.size > 0 && l.size+int64(len(data)) > l.limit {
		l.rotate()
	}
	if l.file == nil && l.open() != nil {
		return
	}
	n, _ := l.file.Write(data)
	l.size += int64(n)
}

// rotate moves the file to <path>.1, replacing an older one, and starts a new
// file. The file is closed first, because Windows does not rename a file that
// is open.
//
// A step that fails must not stop the log. If the file cannot be moved, it is
// opened again and keeps growing: the entries are worth more than the limit.
// Its size is then counted from zero, so that the next attempt comes after
// another limit bytes and not with every entry. If no file can be opened at
// all, Record tries again with the next entry.
func (l *Log) rotate() {
	_ = l.file.Close()
	l.file = nil
	moved := os.Rename(l.path, l.path+".1") == nil
	if l.open() == nil && !moved {
		l.size = 0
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
	// Without a path Record leaves the file alone and does not open it again.
	l.path = ""
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}
