package toolkit

import (
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/gotd/td/tg"
)

// FormatText renders a Telegram text with its formatting entities as
// Markdown, the form in which a model reads and writes formatted text:
//
//	**bold**  _italic_  ~~strikethrough~~  ||spoiler||  `code`
//	```lang … ```  [link text](https://…)  [name](tg://user?id=…)  > quote
//
// Entities that need no markup (plain URLs, @mentions, #hashtags, /commands,
// e-mail addresses, phone numbers, custom emoji) stay as they are in the
// text. Characters that happen to be Markdown syntax are not escaped: the
// result is for reading, not for parsing.
func FormatText(text string, entities []tg.MessageEntityClass) string {
	if len(entities) == 0 {
		return text
	}
	// Entity offsets and lengths are in UTF-16 code units.
	units := utf16.Encode([]rune(text))
	spans := make([]span, 0, len(entities))
	for i, e := range entities {
		open, closing, quote, ok := entityMarkup(e)
		if !ok {
			continue
		}
		start, end := e.GetOffset(), e.GetOffset()+e.GetLength()
		start, end = max(start, 0), min(end, len(units))
		if start >= end {
			continue
		}
		// Keep whitespace outside of the markup: "**bold** " reads better
		// than "**bold **", and Markdown parsers require it. Code is the
		// exception: there whitespace is content (the indentation of the
		// first line of a block), and it must stay where it is.
		if !isCodeEntity(e) {
			for start < end && isSpaceUnit(units[start]) {
				start++
			}
			for end > start && isSpaceUnit(units[end-1]) {
				end--
			}
			if start >= end {
				continue
			}
		}
		spans = append(spans, span{start: start, end: end, open: open, close: closing, quote: quote, order: i})
	}
	if len(spans) == 0 {
		return text
	}
	// Outer entities first: by start, then longer first.
	sort.SliceStable(spans, func(i, j int) bool {
		if spans[i].start != spans[j].start {
			return spans[i].start < spans[j].start
		}
		if spans[i].end != spans[j].end {
			return spans[i].end > spans[j].end
		}
		return spans[i].order < spans[j].order
	})

	var (
		b      strings.Builder
		stack  []span // open spans, innermost last
		next   int    // next span to open
		quotes int    // open block quotes
	)
	b.Grow(len(text) + 8*len(spans))
	flush := func(from, to int) {
		if from >= to {
			return
		}
		chunk := string(utf16.Decode(units[from:to]))
		if quotes > 0 {
			chunk = strings.ReplaceAll(chunk, "\n", "\n> ")
		}
		b.WriteString(chunk)
	}
	closeAt := func(pos int) {
		// Close every span that ends here. Telegram entities nest, but a
		// crossing pair is closed and reopened to keep the markup balanced.
		for {
			idx := -1
			for i := len(stack) - 1; i >= 0; i-- {
				if stack[i].end <= pos {
					idx = i
					break
				}
			}
			if idx < 0 {
				return
			}
			reopen := append([]span(nil), stack[idx+1:]...)
			for i := len(stack) - 1; i >= idx; i-- {
				b.WriteString(stack[i].close)
				if stack[i].quote {
					quotes--
				}
			}
			stack = stack[:idx]
			for _, s := range reopen {
				if s.end <= pos {
					continue
				}
				b.WriteString(s.open)
				if s.quote {
					quotes++
				}
				stack = append(stack, s)
			}
		}
	}

	pos := 0
	for pos < len(units) {
		closeAt(pos)
		for next < len(spans) && spans[next].start == pos {
			s := spans[next]
			next++
			b.WriteString(s.open)
			if s.quote {
				quotes++
			}
			stack = append(stack, s)
		}
		// Copy text up to the next position where a span opens or closes.
		stop := len(units)
		if next < len(spans) {
			stop = min(stop, spans[next].start)
		}
		for _, s := range stack {
			stop = min(stop, s.end)
		}
		flush(pos, stop)
		pos = stop
	}
	closeAt(len(units))
	return b.String()
}

// span is a formatting entity prepared for rendering.
type span struct {
	start, end  int // UTF-16 units, end exclusive
	open, close string
	quote       bool // block quote: continuation lines get a "> " prefix
	order       int
}

// isCodeEntity reports whether an entity is inline code or a code block.
func isCodeEntity(e tg.MessageEntityClass) bool {
	switch e.(type) {
	case *tg.MessageEntityCode, *tg.MessageEntityPre:
		return true
	}
	return false
}

func isSpaceUnit(u uint16) bool {
	return u == ' ' || u == '\n' || u == '\t' || u == '\r'
}

// entityMarkup returns the Markdown that opens and closes an entity; ok is
// false for entities that are rendered as plain text.
func entityMarkup(e tg.MessageEntityClass) (open, closing string, quote, ok bool) {
	switch v := e.(type) {
	case *tg.MessageEntityBold:
		return "**", "**", false, true
	case *tg.MessageEntityItalic:
		return "_", "_", false, true
	case *tg.MessageEntityStrike:
		return "~~", "~~", false, true
	case *tg.MessageEntitySpoiler:
		return "||", "||", false, true
	case *tg.MessageEntityCode:
		return "`", "`", false, true
	case *tg.MessageEntityPre:
		return "```" + v.Language + "\n", "\n```", false, true
	case *tg.MessageEntityTextURL:
		return "[", "](" + v.URL + ")", false, true
	case *tg.MessageEntityMentionName:
		return "[", "](tg://user?id=" + strconv.FormatInt(v.UserID, 10) + ")", false, true
	case *tg.MessageEntityBlockquote:
		return "> ", "", true, true
	}
	return "", "", false, false
}
