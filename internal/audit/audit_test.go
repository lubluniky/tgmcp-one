package audit

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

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

// rotationEntry is an entry whose line in the file has the same length for
// every i below 10000, so that a test knows how many fit into a file.
func rotationEntry(i int) Entry {
	return Entry{
		Time: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Tool: fmt.Sprintf("t%04d", i), Class: "read", Token: "stdio", OK: true,
	}
}

// newRotating opens a log on path that holds perFile entries of rotationEntry
// in a file.
func newRotating(t *testing.T, path string, perFile int) *Log {
	t.Helper()
	l, err := New(path)
	require.NoError(t, err)
	line, err := json.Marshal(rotationEntry(0))
	require.NoError(t, err)
	// Half a line more: a file takes perFile entries and not one more.
	l.limit = int64(perFile*(len(line)+1) + len(line)/2)
	return l
}

// fileTools returns the tools of the entries in a file, in order. Every line
// must be a whole entry.
func fileTools(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()
	var tools []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e Entry
		require.NoError(t, json.Unmarshal(sc.Bytes(), &e), "line %q of %s", sc.Text(), path)
		require.Equal(t, rotationEntry(0).Time, e.Time)
		tools = append(tools, e.Tool)
	}
	require.NoError(t, sc.Err())
	return tools
}

// rotationTools are the tools of rotationEntry(from) … rotationEntry(to-1).
func rotationTools(from, to int) []string {
	var tools []string
	for i := from; i < to; i++ {
		tools = append(tools, rotationEntry(i).Tool)
	}
	return tools
}

// The daemon runs for months and records every call, rejected ones too, so
// the file must be rotated while the log is in use, not only when it is
// opened.
func TestRecordRotatesFile(t *testing.T) {
	const perFile, total = 10, 47 // four rotations, seven entries in the fifth file
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	l := newRotating(t, path, perFile)
	for i := range total {
		if i == 25 {
			// The entries of an earlier run count: the size is taken from
			// the file when it is opened.
			require.NoError(t, l.Close())
			l = newRotating(t, path, perFile)
		}
		l.Record(rotationEntry(i))

		// After every entry: the current file holds the entries since the
		// last rotation, <path>.1 the perFile entries before them, whole and
		// in order.
		start := i / perFile * perFile
		require.Equal(t, rotationTools(start, i+1), fileTools(t, path), "audit.jsonl after entry %d", i)
		if start == 0 {
			require.NoFileExists(t, path+".1")
			continue
		}
		require.Equal(t, rotationTools(start-perFile, start), fileTools(t, path+".1"), "audit.jsonl.1 after entry %d", i)
	}
	require.NoError(t, l.Close())

	for _, name := range []string{path, path + ".1"} {
		st, err := os.Stat(name)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), st.Mode().Perm(), name)
		require.LessOrEqual(t, st.Size(), l.limit, name)
	}
	// Each rotation replaces the older file: there are never more than two.
	files, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, files, 2)

	// A closed log does not open the file again.
	l.Record(rotationEntry(total))
	require.Equal(t, rotationTools(40, total), fileTools(t, path))
	require.Equal(t, rotationEntry(total).Tool, l.Recent(1)[0].Tool)
}

// Calls that arrive together rotate the file once between them, and every
// line stays whole.
func TestRecordRotatesUnderConcurrentCalls(t *testing.T) {
	const perFile, callers, each = 10, 8, 100
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l := newRotating(t, path, perFile)
	var wg sync.WaitGroup
	for c := range callers {
		wg.Go(func() {
			for i := range each {
				l.Record(rotationEntry(c*each + i))
			}
		})
	}
	wg.Wait()
	require.NoError(t, l.Close())
	// 800 entries of one length, ten to a file: both files are full.
	require.Len(t, fileTools(t, path), perFile)
	require.Len(t, fileTools(t, path+".1"), perFile)
}

// New gives the log the real limit. The file starts just below it, as a
// sparse file, so that the test does not write ten megabytes.
func TestNewLimitsFileSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	require.NoError(t, os.Truncate(path, maxFileSize-10))
	l, err := New(path)
	require.NoError(t, err)
	l.Record(rotationEntry(1))
	l.Record(rotationEntry(2))
	require.NoError(t, l.Close())

	st, err := os.Stat(path + ".1")
	require.NoError(t, err, "the full file is moved aside")
	require.EqualValues(t, maxFileSize-10, st.Size())
	require.Equal(t, rotationTools(1, 3), fileTools(t, path))
}

// A file that cannot be moved aside keeps receiving entries, and is rotated
// once it can be.
func TestRecordSurvivesFailedRotation(t *testing.T) {
	const perFile = 10
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	// A directory that is not empty in the place of the older file: the
	// rename fails.
	require.NoError(t, os.MkdirAll(filepath.Join(path+".1", "in the way"), 0o700))
	l := newRotating(t, path, perFile)
	for i := range perFile + 5 {
		l.Record(rotationEntry(i))
	}
	require.Equal(t, rotationTools(0, perFile+5), fileTools(t, path), "nothing is lost")

	// The next attempt comes a full file after the failed one (entry 10),
	// not with every entry.
	require.NoError(t, os.RemoveAll(path+".1"))
	for i := perFile + 5; i < 2*perFile; i++ {
		l.Record(rotationEntry(i))
	}
	require.NoFileExists(t, path+".1")
	l.Record(rotationEntry(2 * perFile))
	require.NoError(t, l.Close())
	require.Equal(t, rotationTools(0, 2*perFile), fileTools(t, path+".1"))
	require.Equal(t, rotationTools(2*perFile, 2*perFile+1), fileTools(t, path))
}

// While no file can be opened, entries are kept in memory only; the file is
// written again as soon as it can be.
func TestRecordReopensFile(t *testing.T) {
	const perFile = 3
	dir := filepath.Join(t.TempDir(), "data")
	require.NoError(t, os.Mkdir(dir, 0o700))
	path := filepath.Join(dir, "audit.jsonl")
	l := newRotating(t, path, perFile)
	for i := range perFile {
		l.Record(rotationEntry(i))
	}
	// The rotation that entry 3 asks for finds no directory.
	require.NoError(t, os.RemoveAll(dir))
	l.Record(rotationEntry(perFile))
	l.Record(rotationEntry(perFile + 1))
	require.Len(t, l.Recent(100), perFile+2)
	require.NoDirExists(t, dir)

	require.NoError(t, os.Mkdir(dir, 0o700))
	l.Record(rotationEntry(perFile + 2))
	l.Record(rotationEntry(perFile + 3))
	require.NoError(t, l.Close())
	require.Equal(t, rotationTools(perFile+2, perFile+4), fileTools(t, path))
	st, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), st.Mode().Perm())
}
