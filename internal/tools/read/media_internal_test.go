package readtools

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

func TestCappedWriterStopsAtItsBudget(t *testing.T) {
	var sink bytes.Buffer
	w := &cappedWriter{w: &sink, left: 10}
	if n, err := w.Write([]byte("123456")); n != 6 || err != nil {
		t.Fatalf("first write = %d, %v", n, err)
	}
	// A write that would cross the budget is refused as a whole.
	if n, err := w.Write([]byte("78901")); n != 0 || !errors.Is(err, errTooLarge) {
		t.Fatalf("write over the budget = %d, %v; want errTooLarge", n, err)
	}
	if n, err := w.Write([]byte("7890")); n != 4 || err != nil {
		t.Fatalf("write up to the budget = %d, %v", n, err)
	}
	if w.written != 10 || sink.String() != "1234567890" {
		t.Errorf("written = %d, content %q", w.written, sink.String())
	}
}

// File systems limit a file name to 255 bytes, not characters: a long name
// in a script of three or four bytes per letter must still fit, together
// with the chat and message prefix and the ".part" suffix of a download.
func TestSavedFileNameFitsTheFileSystem(t *testing.T) {
	for _, letter := range []string{"文", "𠀀", "я", "a"} {
		f := &toolkit.File{Name: strings.Repeat(letter, 300) + ".pdf"}
		name := savedFileName(-1002147483647123, 2147483647, f) + ".part"
		if len(name) > 255 {
			t.Errorf("name of %d bytes for letter %q exceeds the limit of 255", len(name), letter)
		}
		if !strings.HasSuffix(name, ".pdf.part") || !utf8.ValidString(name) {
			t.Errorf("name %q lost its extension or is not valid UTF-8", name)
		}
	}
}

func TestSafeBaseName(t *testing.T) {
	long := strings.Repeat("a", 300) + ".tar.gz"
	for _, tt := range []struct {
		file toolkit.File
		want string
	}{
		{toolkit.File{Name: "report.pdf"}, "report.pdf"},
		{toolkit.File{Name: "dir/sub/../x.txt"}, "x.txt"},
		{toolkit.File{Name: "...hidden"}, "hidden"},
		{toolkit.File{Name: "///"}, "file"},
		{toolkit.File{Name: "", Photo: true}, "photo.jpg"},
		{toolkit.File{Name: "", MimeType: "audio/ogg; codecs=opus"}, "file.ogg"},
		{toolkit.File{Name: "", MimeType: "application/x-unknown"}, "file"},
		{toolkit.File{Name: long}, strings.Repeat("a", 93) + ".tar.gz"},
	} {
		got := safeBaseName(&tt.file)
		if got != tt.want {
			t.Errorf("safeBaseName(%q) = %q, want %q", tt.file.Name, got, tt.want)
		}
		if strings.ContainsAny(got, `/\`) || got == "." || got == ".." || got == "" {
			t.Errorf("safeBaseName(%q) = %q is not a plain file name", tt.file.Name, got)
		}
	}
}
