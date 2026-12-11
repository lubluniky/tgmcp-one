package writetools

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"unicode"
	"unicode/utf16"

	"github.com/gotd/td/tg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// formatted runs a text through formatText, which must accept it.
func formatted(t *testing.T, acc core.Account, text, format string) (string, []tg.MessageEntityClass) {
	t.Helper()
	out, entities, err := formatText(context.Background(), acc, text, format)
	require.NoError(t, err)
	return out, entities
}

// entityText returns the part of a text an entity covers, counting as
// Telegram does: in UTF-16 code units.
func entityText(t *testing.T, text string, e tg.MessageEntityClass) string {
	t.Helper()
	units := utf16.Encode([]rune(text))
	start, end := e.GetOffset(), e.GetOffset()+e.GetLength()
	require.Truef(t, 0 <= start && start < end && end <= len(units),
		"%s at %d+%d is outside a text of %d units", e.TypeName(), e.GetOffset(), e.GetLength(), len(units))
	return string(utf16.Decode(units[start:end]))
}

type formatCase struct {
	name     string
	in       string
	want     string
	entities []tg.MessageEntityClass // nil: the text has none
}

func runFormatCases(t *testing.T, format string, cases []formatCase) {
	t.Helper()
	acc := newEnv(t).Account
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, entities := formatted(t, acc, tc.in, format)
			assert.Equal(t, tc.want, out)
			assert.Equal(t, tc.entities, entities)
		})
	}
}

const (
	linkA = "https://example.com/a"
	linkB = "https://example.com/b"
)

// A nested list and code indented with a tab: without the handling of
// formatText, the nested item arrives without its indentation, and the tab of
// the code as one space.
func TestMarkdownKeepsNestedListAndTabbedCode(t *testing.T) {
	runFormatCases(t, formatMarkdown, []formatCase{{
		name: "nested list and Go code",
		in:   "- item one\n  - nested item\n- item two\n\n```go\nfunc main() {\n\tfmt.Println(\"hi\")\n}\n```",
		want: "- item one\n  - nested item\n- item two\n\nfunc main() {\n    fmt.Println(\"hi\")\n}",
		entities: []tg.MessageEntityClass{
			&tg.MessageEntityPre{Offset: 39, Length: 37, Language: "go"},
		},
	}})
}

func TestMarkdownKeepsIndentation(t *testing.T) {
	runFormatCases(t, formatMarkdown, []formatCase{
		{
			name: "list nested by two, four and six spaces",
			in: "- top\n  - **bold** at two\n    - _italic_ at four\n      - `code` at six\n" +
				"  - [link](" + linkA + ") at two\n    - mid **b**, _i_, `c` and [l](" + linkB + ") here",
			want: "- top\n  - bold at two\n    - italic at four\n      - code at six\n" +
				"  - link at two\n    - mid b, i, c and l here",
			entities: []tg.MessageEntityClass{
				&tg.MessageEntityBold{Offset: 10, Length: 4},
				&tg.MessageEntityItalic{Offset: 28, Length: 6},
				&tg.MessageEntityCode{Offset: 51, Length: 4},
				&tg.MessageEntityTextURL{Offset: 67, Length: 4, URL: linkA},
				&tg.MessageEntityBold{Offset: 89, Length: 1},
				&tg.MessageEntityItalic{Offset: 92, Length: 1},
				&tg.MessageEntityCode{Offset: 95, Length: 1},
				&tg.MessageEntityTextURL{Offset: 101, Length: 1, URL: linkB},
			},
		},
		{
			name: "list nested by four and eight spaces",
			in: "1. top\n    - **bold** at four\n        - _italic_ at eight\n        `code` at eight\n" +
				"    [link](" + linkA + ") at four\n2. next",
			want: "1. top\n    - bold at four\n        - italic at eight\n        code at eight\n" +
				"    link at four\n2. next",
			entities: []tg.MessageEntityClass{
				&tg.MessageEntityBold{Offset: 13, Length: 4},
				&tg.MessageEntityItalic{Offset: 36, Length: 6},
				&tg.MessageEntityCode{Offset: 60, Length: 4},
				&tg.MessageEntityTextURL{Offset: 78, Length: 4, URL: linkA},
			},
		},
		{
			// The entity starts after the indentation, not inside it.
			name: "markup right after the indentation",
			in: "start\n  **bold** x\n    _italic_ x\n      `code` x\n        [link](" + linkA + ") x\n" +
				"  ~~strike~~ ||spoiler|| x",
			want: "start\n  bold x\n    italic x\n      code x\n        link x\n  strike spoiler x",
			entities: []tg.MessageEntityClass{
				&tg.MessageEntityBold{Offset: 8, Length: 4},
				&tg.MessageEntityItalic{Offset: 19, Length: 6},
				&tg.MessageEntityCode{Offset: 34, Length: 4},
				&tg.MessageEntityTextURL{Offset: 49, Length: 4, URL: linkA},
				&tg.MessageEntityStrike{Offset: 58, Length: 6},
				&tg.MessageEntitySpoiler{Offset: 65, Length: 7},
			},
		},
		{
			name: "markup that spans an indented line break",
			in:   "*a\n  b* and `c\n    d`",
			want: "a\n  b and c\n    d",
			entities: []tg.MessageEntityClass{
				&tg.MessageEntityItalic{Offset: 0, Length: 5},
				&tg.MessageEntityCode{Offset: 10, Length: 7},
			},
		},
		{name: "after a paragraph line", in: "para\n  indented", want: "para\n  indented"},
		{name: "after a blank line", in: "para\n\n  indented\n\nend", want: "para\n\n  indented\n\nend"},
		{name: "first line", in: "   first\nsecond", want: "   first\nsecond"},
		{name: "last line", in: "first\n     last", want: "first\n     last"},
		{name: "only line", in: "  only", want: "  only"},
		{
			name:     "first line with markup",
			in:       "  **b** first\n\n      _i_",
			want:     "  b first\n\n      i",
			entities: []tg.MessageEntityClass{&tg.MessageEntityBold{Offset: 2, Length: 1}, &tg.MessageEntityItalic{Offset: 17, Length: 1}},
		},
		{name: "nine spaces", in: "a\n         nine", want: "a\n         nine"},
		{name: "headings and numbers", in: "# Title\n  ## Sub\n    3. three", want: "# Title\n  ## Sub\n    3. three"},
		{
			// Offsets are UTF-16 code units: an emoji is two of them.
			name: "emoji before the indented lines",
			in:   "😀😀 **b**\n  - 😀 nested _i_ 😀\n    - `c`",
			want: "😀😀 b\n  - 😀 nested i 😀\n    - c",
			entities: []tg.MessageEntityClass{
				&tg.MessageEntityBold{Offset: 5, Length: 1},
				&tg.MessageEntityItalic{Offset: 21, Length: 1},
				&tg.MessageEntityCode{Offset: 32, Length: 1},
			},
		},
		// Nothing changes about blank lines and trailing white space: a line of
		// spaces is a blank line, two spaces before a line break only break
		// the line, the spaces at the end of a paragraph are dropped.
		{name: "blank lines and trailing spaces", in: "a  \n  b\n   \n  c   \n\n\n  d", want: "a\n  b\n\n  c\n\n  d"},
		{name: "line of spaces after an indented line", in: "  a\n      \n  b", want: "  a\n\n  b"},
		{name: "CRLF", in: "line1\r\n  line2\r\n    \r\n  line3\r\n", want: "line1\n  line2\n\n  line3"},
		{name: "tab outside code", in: "Config:\n\n\tkey = value\n\nend", want: "Config:\n\n    key = value\n\nend"},
		{name: "tab inside a line", in: "a\tb", want: "a    b"},
	})
}

// The lines whose indentation is Markdown keep their meaning: a fence opens a
// code block and a quote marker a quote, however far they are indented.
func TestMarkdownIndentedFencesAndQuotes(t *testing.T) {
	runFormatCases(t, formatMarkdown, []formatCase{
		{
			name:     "fence indented by one",
			in:       " ```go\n code\n ```",
			want:     "code",
			entities: []tg.MessageEntityClass{&tg.MessageEntityPre{Offset: 0, Length: 4, Language: "go"}},
		},
		{
			name:     "fence indented by two",
			in:       "  ```\n  a\n    b\n  ```\nafter",
			want:     "a\n  b\n\nafter",
			entities: []tg.MessageEntityClass{&tg.MessageEntityPre{Offset: 0, Length: 5}},
		},
		{
			name:     "fence indented by three",
			in:       "   ~~~\n   code\n   ~~~\n  after",
			want:     "code\n\n  after",
			entities: []tg.MessageEntityClass{&tg.MessageEntityPre{Offset: 0, Length: 4}},
		},
		{
			name:     "code block of a list item",
			in:       "- item\n  ```sh\n  ls -la\n  ```\n  - nested",
			want:     "- item\n\nls -la\n\n  - nested",
			entities: []tg.MessageEntityClass{&tg.MessageEntityPre{Offset: 8, Length: 6, Language: "sh"}},
		},
		{
			name:     "code block of a list item, indented by four",
			in:       "1. Run:\n\n    ```bash\n    ls\n      -la\n    ```\n\n    then wait\n2. Done",
			want:     "1. Run:\n\nls\n  -la\n\n    then wait\n2. Done",
			entities: []tg.MessageEntityClass{&tg.MessageEntityPre{Offset: 9, Length: 8, Language: "bash"}},
		},
		{
			name:     "tabs in a code block",
			in:       "```\nif x {\n\ty()\n\t\tz()\n}\n```",
			want:     "if x {\n    y()\n        z()\n}",
			entities: []tg.MessageEntityClass{&tg.MessageEntityPre{Offset: 0, Length: 28}},
		},
		{
			name:     "quote indented by two",
			in:       "  > quoted\n  > more\n\nafter",
			want:     "quoted\nmore\n\nafter",
			entities: []tg.MessageEntityClass{&tg.MessageEntityBlockquote{Offset: 0, Length: 11}},
		},
		{
			name:     "quote indented by four",
			in:       "- item\n\n    > quoted\n\n- next",
			want:     "- item\n\nquoted\n\n- next",
			entities: []tg.MessageEntityClass{&tg.MessageEntityBlockquote{Offset: 8, Length: 6}},
		},
		{
			name: "quote with an indented list",
			in:   "> - a\n>   - b\n>     - c **x**\n\nafter",
			want: "- a\n  - b\n    - c x\n\nafter",
			entities: []tg.MessageEntityClass{
				&tg.MessageEntityBlockquote{Offset: 0, Length: 19},
				&tg.MessageEntityBold{Offset: 18, Length: 1},
			},
		},
		{
			// The quote covers its indentation: it starts at the line start.
			name:     "quote that starts with an indented line",
			in:       ">   first\n> second",
			want:     "  first\nsecond",
			entities: []tg.MessageEntityClass{&tg.MessageEntityBlockquote{Offset: 0, Length: 14}},
		},
		{
			name: "line that continues a quote without a marker",
			in:   "> quote\n  lazy **b**",
			want: "quote\n  lazy b",
			entities: []tg.MessageEntityClass{
				&tg.MessageEntityBlockquote{Offset: 0, Length: 14},
				&tg.MessageEntityBold{Offset: 13, Length: 1},
			},
		},
		{
			// The fence is found behind the dedented quote marker: its language
			// is not text that lostLine could miss.
			name: "quoted code block of a list item",
			in:   "- item\n\n    > ```go\n    > x := 1\n    > ```\n\nend",
			want: "- item\n\nx := 1\n\nend",
			entities: []tg.MessageEntityClass{
				&tg.MessageEntityBlockquote{Offset: 8, Length: 6},
				&tg.MessageEntityPre{Offset: 8, Length: 6, Language: "go"},
			},
		},
		{
			name: "code block in a quote",
			in:   "> ```\n>     code\n> ```\n>   tail\n\nafter",
			want: "    code\n\n  tail\n\nafter",
			entities: []tg.MessageEntityClass{
				&tg.MessageEntityBlockquote{Offset: 0, Length: 16},
				&tg.MessageEntityPre{Offset: 0, Length: 8},
			},
		},
	})
}

// The lines indented by four or more columns, which the parser of gotd cannot
// place: each of these texts once lost the indented line and, at the top
// level, everything after it. Now the line is kept with its indentation.
func TestMarkdownKeepsIndentedText(t *testing.T) {
	acc := newEnv(t).Account
	for _, tc := range []struct{ name, in, want string }{
		{"indented block after a paragraph", "intro:\n\n    indented line\n\nmore text", "intro:\n\n    indented line\n\nmore text"},
		{"indented first line", "    first\nsecond\n\nthird", "    first\nsecond\n\nthird"},
		{"tab", "Config:\n\n\tkey = value\n\nend", "Config:\n\n    key = value\n\nend"},
		{"space, tab, space", "para\n\n \t tab mix\n\nend", "para\n\n      tab mix\n\nend"},
		{"nested list after a blank line", "- a\n\n    - nested\n\n- b", "- a\n\n    - nested\n\n- b"},
		{"list item with deep content", "1. step\n\n   continued\n\n       deep\n2. next", "1. step\n\n   continued\n\n       deep\n2. next"},
		{"after a code block", "```\ncode\n```\n    indented\nnext line\n\nlast", "code\n\n    indented\nnext line\n\nlast"},
		{"in a quote", "> q1\n>\n>     indented in quote\n> more\n\nafter", "q1\n\n    indented in quote\nmore\n\nafter"},
		{"quote that starts indented", ">     starts indented\n\nafter", "    starts indented\n\nafter"},
		{"indented quote with indented text", "    >     quoted\n\nafter", "    quoted\n\nafter"},
		{"nested quote after a tab", "> \t>     nested\n\nafter", "    nested\n\nafter"},
		{"three spaces", "para\n\n   three spaces\n\nend", "para\n\n   three spaces\n\nend"},
		{"lazy continuation line", "def f():\n    return 1\n\nprint(f())", "def f():\n    return 1\n\nprint(f())"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, _ := formatted(t, acc, tc.in, formatMarkdown)
			assert.Equal(t, tc.want, out)
		})
	}
}

func TestMarkdownKeepsCodeBlocks(t *testing.T) {
	acc := newEnv(t).Account
	for _, tc := range []struct{ name, in, want string }{
		{"indentation inside a block is code", "```python\nx = 1\n    y = 2\n```\nafter", "x = 1\n    y = 2\n\nafter"},
		{"tilde fence", "~~~\ncode\n    keep\n~~~\nafter", "code\n    keep\n\nafter"},
		{"unclosed fence", "text\n```\ncode\n    keep", "text\n\ncode\n    keep"},
		{"fence indented by three", "   ```\n   code\n   ```\nafter", "code\n\nafter"},
		{"fence in a quote", "> ```\n>     code\n> ```\n> tail\n\nafter", "    code\n\ntail\n\nafter"},
		{"a quoted fence ends with its quote", "> ```\n> code\n\n    indented\n\nend", "code\n\n    indented\n\nend"},
		// An indented fence (a code block of a list item) is dedented as a
		// whole: its closing fence must still close it.
		{"indented fence", "1. Run:\n\n    ```bash\n    ls\n      -la\n    ```\n\n2. Done", "1. Run:\n\nls\n  -la\n\n2. Done"},
		{"longer fence holds a shorter one", "````\n```\n    x\n````\nafter", "```\n    x\n\nafter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, entities := formatted(t, acc, tc.in, formatMarkdown)
			assert.Equal(t, tc.want, out)
			pre := 0
			for _, e := range entities {
				if _, ok := e.(*tg.MessageEntityPre); ok {
					pre++
				}
			}
			assert.Equal(t, 1, pre, "the text has one code block")
		})
	}
}

// What stands for the indentation while a text is parsed must be white space
// to the inline parser and to firstWord, must not be the white space the block
// parser strips, and must take one UTF-16 code unit, as a space does.
func TestIndentPlaceholders(t *testing.T) {
	require.NotEmpty(t, indentPlaceholders)
	seen := map[rune]bool{}
	for _, r := range indentPlaceholders {
		assert.Falsef(t, seen[r], "%U is listed twice", r)
		seen[r] = true
		assert.Truef(t, unicode.IsSpace(r), "%U is not white space", r)
		assert.Greaterf(t, r, rune(0xFF), "%U must be outside ASCII and Latin-1", r)
		assert.Equalf(t, 1, utf16.RuneLen(r), "%U is not one UTF-16 code unit", r)
	}
	assert.Equal(t, ' ', indentPlaceholder("plain text"))
	assert.Equal(t, ' ', indentPlaceholder("figure space"))
	assert.Equal(t, rune(0), indentPlaceholder(string(indentPlaceholders)))
}

// A text that contains a placeholder character is parsed with the next one,
// and its own character arrives untouched; this also runs every candidate
// through the parser.
func TestMarkdownTextWithPlaceholderCharacters(t *testing.T) {
	acc := newEnv(t).Account
	for i := range indentPlaceholders {
		taken := string(indentPlaceholders[:i])
		t.Run(fmt.Sprintf("%d taken", i), func(t *testing.T) {
			prefix := "own" + taken + "chars"
			out, entities := formatted(t, acc, prefix+"\n  - nested **b**\n      _deep_ "+taken+"end\n```\n  "+taken+"code\n```", formatMarkdown)
			assert.Equal(t, prefix+"\n  - nested b\n      deep "+taken+"end\n\n  "+taken+"code", out)
			at := len(utf16.Encode([]rune(prefix)))
			assert.Equal(t, []tg.MessageEntityClass{
				&tg.MessageEntityBold{Offset: at + 12, Length: 1},
				&tg.MessageEntityItalic{Offset: at + 20, Length: 4},
				&tg.MessageEntityPre{Offset: at + 30 + i, Length: 6 + i},
			}, entities)
		})
	}

	// With every candidate in the text there is nothing to stand for the
	// indentation: the text is sent as it was before, without it.
	all := string(indentPlaceholders)
	out, entities := formatted(t, acc, "all "+all+" taken\n  - nested **b**\n      deep\n```\n  code\n```", formatMarkdown)
	assert.Equal(t, "all "+all+" taken\n- nested b\ndeep\n\n  code", out)
	at := len(utf16.Encode([]rune("all " + all + " taken\n")))
	assert.Equal(t, []tg.MessageEntityClass{
		&tg.MessageEntityBold{Offset: at + 9, Length: 1},
		&tg.MessageEntityPre{Offset: at + 17, Length: 6},
	}, entities)
}

// The parser skips the spaces between the lines of a link whose address or
// title continues on an indented line, but not a placeholder, which would turn
// the link into literal markup. Such a text is sent as before: with the link
// and without the indentation.
func TestMarkdownLinkContinuedOnAnIndentedLine(t *testing.T) {
	runFormatCases(t, formatMarkdown, []formatCase{
		{
			name:     "closing parenthesis on the next line",
			in:       "see [a](" + linkA + "\n  ) x\n  - nested",
			want:     "see a x\n- nested",
			entities: []tg.MessageEntityClass{&tg.MessageEntityTextURL{Offset: 4, Length: 1, URL: linkA}},
		},
		{
			name:     "title on the next line",
			in:       "see [a](" + linkA + "\n  \"title\") title\n  - nested",
			want:     "see a title\n- nested",
			entities: []tg.MessageEntityClass{&tg.MessageEntityTextURL{Offset: 4, Length: 1, URL: linkA}},
		},
	})
}

func TestSameMarkup(t *testing.T) {
	const p = ' '
	bold := func(offset, length int) []tg.MessageEntityClass {
		return []tg.MessageEntityClass{&tg.MessageEntityBold{Offset: offset, Length: length}}
	}
	assert.True(t, sameMarkup("a\n  b", nil, "a\nb", nil, p))
	assert.True(t, sameMarkup("😀\n  b c", bold(5, 1), "😀\nb c", bold(3, 1), p))
	assert.True(t, sameMarkup("a\n  b", bold(0, 5), "a\nb", bold(0, 3), p), "an entity over the indentation")
	assert.False(t, sameMarkup("a\n  [b]", nil, "a\nb", nil, p), "another text")
	assert.False(t, sameMarkup("a\n  b", nil, "a\nb", bold(2, 1), p), "a lost entity")
	assert.False(t, sameMarkup("a\n  b c", bold(4, 3), "a\nb c", bold(2, 1), p), "another length")
	assert.False(t, sameMarkup("a\n  b c", bold(6, 1), "a\nb c", bold(2, 1), p), "another offset")
	assert.False(t, sameMarkup("a\n  b", bold(4, 9), "a\nb", bold(2, 1), p), "an entity outside the text")
	assert.False(t, sameMarkup("a\n  b", []tg.MessageEntityClass{&tg.MessageEntityItalic{Offset: 4, Length: 1}}, "a\nb", bold(2, 1), p), "another kind")
	assert.False(t, sameMarkup("b",
		[]tg.MessageEntityClass{&tg.MessageEntityTextURL{Length: 1, URL: " /x"}}, "b",
		[]tg.MessageEntityClass{&tg.MessageEntityTextURL{Length: 1, URL: "/x"}}, p), "a placeholder in an address")
}

// A text is parsed twice, but a mentioned user is looked up once.
func TestMarkdownResolvesAMentionOnce(t *testing.T) {
	calls := 0
	resolver := func(id int64) (tg.InputUserClass, error) {
		calls++
		return &tg.InputUser{UserID: id, AccessHash: 7}, nil
	}
	out, entities, err := markdownText("[A](tg://user?id=5)\n  - [again](tg://user?id=5)", resolver)
	require.NoError(t, err)
	assert.Equal(t, "A\n  - again", out)
	user := &tg.InputUser{UserID: 5, AccessHash: 7}
	assert.Equal(t, []tg.MessageEntityClass{
		&tg.InputMessageEntityMentionName{Offset: 0, Length: 1, UserID: user},
		&tg.InputMessageEntityMentionName{Offset: 6, Length: 5, UserID: user},
	}, entities)
	assert.Equal(t, 1, calls)

	failing := func(int64) (tg.InputUserClass, error) { return nil, errors.New("no such user") }
	_, _, err = markdownText("  [A](tg://user?id=5)", failing)
	require.Error(t, err)
	assert.True(t, toolkit.IsUserError(err))
	assert.Contains(t, err.Error(), "no such user")
}

func TestHTMLReplacesTabs(t *testing.T) {
	runFormatCases(t, formatHTML, []formatCase{
		{
			name: "tabs in and outside pre",
			in:   "<b>bold</b>\tx\n<pre>if x {\n\ty()\n}</pre>",
			want: "bold    x\nif x {\n    y()\n}",
			entities: []tg.MessageEntityClass{
				&tg.MessageEntityBold{Offset: 0, Length: 4},
				&tg.MessageEntityPre{Offset: 10, Length: 16},
			},
		},
	})
}

// Plain text is sent as given, except for the tabs.
func TestPlainReplacesOnlyTabs(t *testing.T) {
	runFormatCases(t, formatPlain, []formatCase{
		{name: "tabs", in: "a\tb\n\tc\t\n\t\td", want: "a    b\n    c    \n        d"},
		{
			name: "everything else",
			in:   "  **not bold**  \n\n\n    _x_ `c` [l](" + linkA + ")\n> q\n```\n  code\n```\n  😀 \r\n",
			want: "  **not bold**  \n\n\n    _x_ `c` [l](" + linkA + ")\n> q\n```\n  code\n```\n  😀 \r\n",
		},
	})
}

func TestFormatTextRefusesAnUnknownFormat(t *testing.T) {
	_, _, err := formatText(context.Background(), newEnv(t).Account, "text", "rtf")
	require.Error(t, err)
	assert.True(t, toolkit.IsUserError(err))
}

// The check behind prepareMarkdown must not refuse what the parser renders
// correctly: markup, links whose address is not text, fences with a language.
func TestLostLineAcceptsOrdinaryMarkdown(t *testing.T) {
	acc := newEnv(t).Account
	for _, in := range []string{
		"hello **bold** and *it* ~~s~~ ||sp|| `c`",
		"# Heading\n\n- item one\n- item two\n\n1. first\n2. second",
		"[link](https://example.com) and https://auto.example.com",
		"[>>](https://example.com/page)\n![](https://example.com/a.png)\n[](https://example.com) hello",
		"```go\nfmt.Println(1)\n```\n\n> quote\n> more\n\nend",
		"same\nsame\nsame word\nword",
		"a < b, <b>raw</b>, AT&amp;T, \\*escaped\\*, snake_case",
		"emoji 😀 **b😀**\n😀\n\n***\n\n---",
		"line1\r\nline2\r\n\r\n    line3\r\n",
		"| a | b |\n|---|---|\n| 1 | 2 |",
		"- a\n  - b\n    - c\n      - d\n\t- e\n  > not a quote marker here\n      ```\n      code\n      ```",
		"- item\n\n    > ```go\n    > x := 1\n    > ```\n\nend",
		"    ```python\n    print(1)\n    ```\n      > ~~~sh\n      > ls\n      > ~~~",
	} {
		_, _, err := formatText(context.Background(), acc, in, formatMarkdown)
		assert.NoErrorf(t, err, "refused %q", in)
	}
}

func TestLostLineFindsMissingText(t *testing.T) {
	line, lost := lostLine("intro:\n\n    indented line\n\nmore text", "intro:")
	assert.True(t, lost)
	assert.Equal(t, "indented line", line)

	_, lost = lostLine("one\ntwo\none", "one\ntwo")
	assert.True(t, lost, "a repeated word is looked for after the previous line")

	_, lost = lostLine("```python\ncode\n```", "code")
	assert.False(t, lost, "the language of a code block is not text")

	_, lost = lostLine("- a\n  - b\n      c", "- a\n  - b\n      c")
	assert.False(t, lost, "indentation is not text")
}

// Generated small Markdown texts: lines with an indentation of 0 to 9 spaces,
// an optional list or quote marker and words in optional markup. Whatever the
// text, formatting must accept it, keep every word, in order, and produce
// entities that lie inside the text. A line that is not a quote must keep its
// indentation, except in the rounds with stray backticks: a code span is the
// one markup in which the parser treats a space differently from a
// placeholder (it drops a space next to the backticks), and a stray backtick
// can open a span over several lines; such a text is sent without
// indentation, as before. With well-formed markup the lines and the entities
// are known exactly.
func TestMarkdownIndentationProperty(t *testing.T) {
	acc := newEnv(t).Account
	rng := rand.New(rand.NewSource(20261116))
	markers := []string{"", "", "", "- ", "* ", "1. ", "> "}
	markup := []string{"", "", "**", "_", "`"}
	stems := []string{"w", "слово", "😀", "naïve"}
	kinds := map[string]string{"**": "messageEntityBold", "_": "messageEntityItalic", "`": "messageEntityCode"}

	type line struct {
		indent int
		marker string
		words  []string
		plain  string // the line without markup, if the markup is well formed
	}
	for round := range 3000 {
		// Three kinds of rounds: markup around single words; stray ** and _
		// (and code around single words); stray everything.
		wellFormed, strayCode := round%3 == 0, round%3 == 2
		var (
			source   []string
			lines    []line
			expected []string // "kind:text" of the entities of well-formed markup
			word     int
		)
		for range 1 + rng.Intn(8) {
			if rng.Intn(8) == 0 {
				source = append(source, "")
				continue
			}
			l := line{indent: rng.Intn(10), marker: markers[rng.Intn(len(markers))]}
			var parts []string
			for range 1 + rng.Intn(4) {
				word++
				w := fmt.Sprintf("%s%dz", stems[rng.Intn(len(stems))], word)
				l.words = append(l.words, w)
				before := markup[rng.Intn(len(markup))]
				after := before
				switch {
				case wellFormed:
					if before != "" {
						expected = append(expected, kinds[before]+":"+w)
					}
				case strayCode || before != "`":
					after = markup[rng.Intn(len(markup))]
					if !strayCode && after == "`" {
						after = ""
					}
				}
				parts = append(parts, before+w+after)
			}
			indent := strings.Repeat(" ", l.indent)
			l.plain = indent + l.marker + strings.Join(l.words, " ")
			source = append(source, indent+l.marker+strings.Join(parts, " "))
			lines = append(lines, l)
		}
		text := strings.Join(source, "\n")

		out, entities, err := formatText(context.Background(), acc, text, formatMarkdown)
		require.NoErrorf(t, err, "source %q", text)

		// Every word is in the output, in order.
		rest := out
		for _, l := range lines {
			for _, w := range l.words {
				at := strings.Index(rest, w)
				require.GreaterOrEqualf(t, at, 0, "the word %q is missing or out of order\nsource %q\noutput %q", w, text, out)
				rest = rest[at+len(w):]
			}
		}

		// A line that is not a quote keeps its indentation. The words are
		// unique, so the output line of a source line is the one with its
		// first word.
		outLines := strings.Split(out, "\n")
		for _, l := range lines {
			if l.marker == "> " || strayCode {
				continue
			}
			var got string
			for _, o := range outLines {
				if strings.Contains(o, l.words[0]) {
					got = o
				}
			}
			require.Equalf(t, l.indent, len(got)-len(strings.TrimLeft(got, " ")),
				"the indentation of the line with %q\nsource %q\noutput %q", l.words[0], text, out)
			if wellFormed {
				require.Equalf(t, l.plain, got, "source %q\noutput %q", text, out)
			}
		}

		// Every entity lies inside the text, and those of well-formed markup
		// cover exactly their words.
		var found []string
		for _, e := range entities {
			covered := entityText(t, out, e)
			if _, quote := e.(*tg.MessageEntityBlockquote); !quote {
				found = append(found, e.TypeName()+":"+covered)
			}
		}
		if wellFormed {
			require.ElementsMatchf(t, expected, found, "source %q\noutput %q", text, out)
		}
	}
}

func TestSendMessageKeepsIndentedLines(t *testing.T) {
	e := newEnv(t)
	text := "Steps:\n\n    1. first\n\nDone, **really**"
	expect(e, sent(7, &tg.PeerChannel{ChannelID: superID}, ""), func(req *tg.MessagesSendMessageRequest) {
		assert.Equal(t, "Steps:\n\n    1. first\n\nDone, really", req.Message)
		require.Len(t, req.Entities, 1)
		assert.Equal(t, &tg.MessageEntityBold{Offset: 28, Length: 6}, req.Entities[0])
	})
	e.call("send_message", args{"chat": superRef, "text": text})

	// Plain text is sent as given: nothing is markup.
	expect(e, sent(8, &tg.PeerChannel{ChannelID: superID}, ""), func(req *tg.MessagesSendMessageRequest) {
		assert.Equal(t, text, req.Message)
		assert.Empty(t, req.Entities)
	})
	e.call("send_message", args{"chat": superRef, "text": text, "format": "plain"})

	// Except for a tab, which Telegram would turn into one space.
	expect(e, sent(9, &tg.PeerChannel{ChannelID: superID}, ""), func(req *tg.MessagesSendMessageRequest) {
		assert.Equal(t, "if x {\n    y()\n}", req.Message)
	})
	e.call("send_message", args{"chat": superRef, "text": "if x {\n\ty()\n}", "format": "plain"})
}
