package audit

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNilLogIsUsable(t *testing.T) {
	var l *Log
	l.Record(Entry{Tool: "x"})
	require.Nil(t, l.Recent(10))
	require.NoError(t, l.Close())
}

func TestRecentNewestFirst(t *testing.T) {
	l, err := New("")
	require.NoError(t, err)
	for i := range 5 {
		l.Record(Entry{Tool: fmt.Sprintf("t%d", i), OK: true})
	}
	got := l.Recent(3)
	require.Len(t, got, 3)
	require.Equal(t, []string{"t4", "t3", "t2"}, []string{got[0].Tool, got[1].Tool, got[2].Tool})
	require.False(t, got[0].Time.IsZero())
	require.Len(t, l.Recent(100), 5)
	require.Empty(t, l.Recent(0))
}

func TestRingWraps(t *testing.T) {
	l, err := New("")
	require.NoError(t, err)
	total := ringSize + 7
	for i := range total {
		l.Record(Entry{Tool: fmt.Sprintf("t%d", i)})
	}
	got := l.Recent(total)
	require.Len(t, got, ringSize)
	require.Equal(t, fmt.Sprintf("t%d", total-1), got[0].Tool)
	require.Equal(t, fmt.Sprintf("t%d", total-ringSize), got[len(got)-1].Tool)
}

func TestFileIsJSONLinesAndPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := New(path)
	require.NoError(t, err)
	l.Record(Entry{Tool: "send_message", Class: "write", Account: "abc123", OK: true})
	long := make([]byte, 2000)
	for i := range long {
		long[i] = 'e'
	}
	l.Record(Entry{Tool: "get_messages", Class: "read", Error: string(long)})
	require.NoError(t, l.Close())
	require.NoError(t, l.Close(), "closing twice is fine")

	st, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), st.Mode().Perm())

	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()
	var entries []Entry
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e Entry
		require.NoError(t, json.Unmarshal(sc.Bytes(), &e))
		entries = append(entries, e)
	}
	require.Len(t, entries, 2)
	require.Equal(t, "send_message", entries[0].Tool)
	require.Len(t, entries[1].Error, 500, "long errors are truncated")

	// Appends on reopen.
	l, err = New(path)
	require.NoError(t, err)
	l.Record(Entry{Tool: "third"})
	require.NoError(t, l.Close())
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(data), "send_message")
	require.Contains(t, string(data), "third")
}
