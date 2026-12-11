package writetools

import (
	"context"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/gotd/td/telegram/message/entity"
	"github.com/gotd/td/telegram/message/html"
	"github.com/gotd/td/telegram/message/markdown"
	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// Values of the "format" argument.
const (
	formatMarkdown = "markdown"
	formatHTML     = "html"
	formatPlain    = "plain"
	// formatRich sends the text as a rich message: Telegram parses the
	// Markdown itself (see richMessage).
	formatRich = "rich"
)

// formatText turns text written in the given format into the message text and
// entities Telegram expects:
//
//   - markdown (default): **bold**, *italic*, ~~strike~~, ||spoiler||, `code`,
//     fenced code blocks, [text](url), > quote. Lists and headings are not
//     Telegram formatting: they stay as typed, and so does the indentation of
//     a line, which is what shows the nesting of a list (see markdownText).
//     Single line breaks are kept.
//   - html: b, i, u, s, code, pre, a, blockquote, tg-spoiler.
//   - plain: the text is sent as given.
//
// In every format a tab becomes four spaces: the server of Telegram turns a
// tab into one space, which flattens code indented with tabs to an
// indentation of one space.
//
// Mentions of users by ID ([name](tg://user?id=1)) are resolved through the
// peer cache of the account.
func formatText(ctx context.Context, acc core.Account, text, format string) (string, []tg.MessageEntityClass, error) {
	text = strings.ReplaceAll(text, "\t", tabSpaces)
	resolver := acc.Peers().UserResolveHook(ctx)
	switch format {
	case "", formatMarkdown:
		return markdownText(text, resolver)
	case formatHTML:
		var b entity.Builder
		if err := html.HTML(strings.NewReader(text), &b, html.Options{UserResolver: resolver}); err != nil {
			return "", nil, toolkit.UserError("the text is not valid HTML (%v): fix it, or pass format \"plain\" to send it without formatting.", err)
		}
		out, entities := b.Complete()
		return out, entities, nil
	case formatPlain:
		return text, nil, nil
	default:
		return "", nil, toolkit.UserError("format must be \"markdown\", \"html\" or \"plain\", not %q.", format)
	}
}

// tabSpaces is what a tab is replaced with before anything else looks at a
// text, so no code below has to know about tabs.
const tabSpaces = "    "

// The Markdown parser of gotd is goldmark with only three kinds of blocks:
// fenced code, block quotes and paragraphs. Two things about it shape the code
// below:
//
//   - goldmark stops parsing — without an error — at a line that opens no
//     block, and a line indented by four or more columns opens none of these
//     three: the line and, at the top level, everything after it would be
//     missing from the message;
//   - a paragraph line loses its indentation, so a nested list arrived flat.
//
// prepareMarkdown rewrites the indentation so that neither happens, and
// lostLine is the safety net behind it.

// indentPlaceholders are the characters that can stand for the spaces of an
// indentation while a text is parsed. To the block parser of goldmark such a
// character is text, not indentation (it knows only ASCII white space), so the
// line is an ordinary paragraph line and keeps it. To the inline parser it is
// Unicode white space, so markup right after the indentation ("  **bold**",
// "  _italic_") opens exactly as it does at the start of a line. Each is one
// UTF-16 code unit, like the space it stands for: turning the placeholders of
// the parsed text back into spaces moves no entity. They are rare characters;
// the first one that is not in the text is used.
var indentPlaceholders = []rune{' ', ' ', ' ', ' ', ' ', ' ', ' '}

// indentPlaceholder returns the placeholder for a text: a character the text
// does not contain, so that every one of them in the parsed text is known to
// be an indentation space. It returns 0 for a text that contains them all.
func indentPlaceholder(text string) rune {
	for _, r := range indentPlaceholders {
		if !strings.ContainsRune(text, r) {
			return r
		}
	}
	return 0
}

// markdownText parses a Markdown text (which has no tabs) twice. The first
// pass removes the indentation the parser cannot place and lets the parser
// drop the rest: it decides what the markup is and whether the text can be
// sent at all. The second pass keeps the indentation behind placeholders, and
// its result is used only if it is the first one plus indentation — the same
// text and the same entities once the placeholders are taken out. That is not
// always so, because in two places the inline parser itself removes spaces,
// and it does not remove a placeholder: between the lines of a link whose
// address or title continues on an indented line (the link would become
// literal markup), and next to the backticks of a code span that ends at the
// start of an indented line. Such a text is sent as the first pass rendered
// it, without the indentation, which is how every text was sent before.
func markdownText(text string, resolver entity.UserResolver) (string, []tg.MessageEntityClass, error) {
	resolver = rememberUsers(resolver)
	// lostLine reads the dedented source: a quote marker or a fence behind
	// four or more spaces is one to the parser only after the dedent.
	source := prepareMarkdown(text, 0)
	flat, flatEntities, err := parseMarkdown(source, resolver)
	if err != nil {
		return "", nil, toolkit.UserError("the text is not valid Markdown (%v): fix it, or pass format \"plain\" to send it without formatting.", err)
	}
	if line, lost := lostLine(source, flat); lost {
		return "", nil, toolkit.UserError("the Markdown formatting would drop a part of the text, starting at the line %q: "+
			"nothing was sent or changed. Simplify the markup around that line or put the line into a ``` code block, "+
			"or pass format \"plain\" to send the text without formatting.", line)
	}
	placeholder := indentPlaceholder(text)
	if placeholder == 0 {
		return flat, flatEntities, nil
	}
	kept, entities, err := parseMarkdown(prepareMarkdown(text, placeholder), resolver)
	if err != nil || !sameMarkup(kept, entities, flat, flatEntities, placeholder) {
		return flat, flatEntities, nil
	}
	kept = strings.ReplaceAll(kept, string(placeholder), " ")
	if _, lost := lostLine(source, kept); lost {
		return flat, flatEntities, nil
	}
	return kept, entities, nil
}

// parseMarkdown runs the Markdown parser of gotd over a prepared text.
func parseMarkdown(text string, resolver entity.UserResolver) (string, []tg.MessageEntityClass, error) {
	var b entity.Builder
	if err := markdown.Markdown(strings.NewReader(text), &b, markdown.Options{UserResolver: resolver}); err != nil {
		return "", nil, err
	}
	out, entities := b.Complete()
	return out, entities, nil
}

// rememberUsers makes a resolver answer a repeated question from memory: a
// text is parsed twice, and looking a user up can be a request to Telegram.
func rememberUsers(resolve entity.UserResolver) entity.UserResolver {
	type answer struct {
		user tg.InputUserClass
		err  error
	}
	answers := map[int64]answer{}
	return func(id int64) (tg.InputUserClass, error) {
		a, ok := answers[id]
		if !ok {
			a.user, a.err = resolve(id)
			answers[id] = a
		}
		return a.user, a.err
	}
}

// sameMarkup reports whether kept — a text parsed with its indentation behind
// placeholders — is flat, the same text parsed without indentation, plus the
// placeholders: the same characters, and the same entities over the same
// characters. Offsets and lengths are in UTF-16 code units.
func sameMarkup(kept string, keptEntities []tg.MessageEntityClass, flat string, flatEntities []tg.MessageEntityClass, placeholder rune) bool {
	if len(keptEntities) != len(flatEntities) || strings.ReplaceAll(kept, string(placeholder), "") != flat {
		return false
	}
	if len(keptEntities) == 0 {
		return true
	}
	// before[i] is the number of placeholders in the first i code units of
	// kept: what an offset loses when the placeholders are taken out.
	before := make([]int, 1, len(kept)+1)
	for _, r := range kept {
		n := before[len(before)-1]
		if r == placeholder {
			before = append(before, n+1)
			continue
		}
		for range utf16.RuneLen(r) {
			before = append(before, n)
		}
	}
	for i, e := range keptEntities {
		f := flatEntities[i]
		start, end := e.GetOffset(), e.GetOffset()+e.GetLength()
		if start < 0 || end < start || end >= len(before) {
			return false
		}
		if e.TypeID() != f.TypeID() || entityArgument(e) != entityArgument(f) ||
			start-before[start] != f.GetOffset() || end-before[end] != f.GetOffset()+f.GetLength() {
			return false
		}
	}
	return true
}

// entityArgument returns the part of an entity that the parser copies from the
// source and that is not message text: the address of a link and the language
// of a code block. A placeholder must not end up there.
func entityArgument(e tg.MessageEntityClass) string {
	switch e := e.(type) {
	case *tg.MessageEntityTextURL:
		return e.URL
	case *tg.MessageEntityPre:
		return e.Language
	}
	return ""
}

// prepareMarkdown rewrites the indentation of the lines of a Markdown text
// (which has no tabs) so that the parser places every line.
//
// With a placeholder, the spaces that indent an ordinary line — a line of a
// paragraph, which is also what a list item or a heading is to this parser —
// are replaced by it one for one, and the caller turns them back into spaces
// in the parsed text: the indentation is kept, however deep. Without one
// (placeholder 0) an indentation of four or more columns is removed, and the
// parser drops a smaller one.
//
// Three kinds of lines are never given placeholders, because their indentation
// is Markdown, not text:
//
//   - a line that opens a fenced code block, and every line of the block: up
//     to three columns before the fence are the business of the parser, which
//     removes them from the code as well. A fence indented by four or more
//     (the code block of a list item) is not a fence to the parser: it is
//     dedented, and its block with it, so that it stays a code block;
//   - the indentation before a block quote marker: up to three columns are
//     the business of the parser, four or more are removed, so that the line
//     stays a quote. The indentation after the marker is the indentation of a
//     line of the quote, and is treated like that of any other line;
//   - a line of white space only, which must stay the blank line it is.
func prepareMarkdown(text string, placeholder rune) string {
	lines := strings.Split(text, "\n")
	var (
		inFence    bool
		fenceChar  byte // '`' or '~'
		fenceLen   int  // length of the opening fence
		fenceDepth int  // number of block quotes the fence is in
		fenceShift int  // columns removed from the opening fence
	)
	for i, line := range lines {
		if inFence {
			depth, rest := quotePrefix(line, fenceDepth)
			if depth == fenceDepth {
				if fenceShift > 0 {
					prefix := line[:len(line)-len(rest)]
					rest = trimIndent(rest, fenceShift)
					lines[i] = prefix + rest
				}
				if closesFence(rest, fenceChar, fenceLen) {
					inFence = false
				}
				continue
			}
			// The line has left the block quote of the fence: the code block
			// ends with it.
			inFence = false
		}
		// Removing the indentation can uncover a quote marker with indented
		// text of its own, hence the loop.
		shift := 0
		for {
			depth, rest := quotePrefix(line, -1)
			markers := line[:len(line)-len(rest)]
			width := indentWidth(rest)
			content := rest[width:]
			if isBlank(content) {
				break
			}
			char, length, fence := opensFence(content)
			if width < 4 {
				if fence {
					inFence, fenceChar, fenceLen, fenceDepth, fenceShift = true, char, length, depth, shift
				} else if placeholder != 0 {
					line = markers + strings.Repeat(string(placeholder), width) + content
				}
				break
			}
			if placeholder != 0 && !fence && content[0] != '>' {
				line = markers + strings.Repeat(string(placeholder), width) + content
				break
			}
			shift += width
			line = markers + content
		}
		lines[i] = line
	}
	return strings.Join(lines, "\n")
}

// quotePrefix skips the block quote markers at the start of a line, at most
// limit of them (all of them if limit is negative). It returns their number
// and the rest of the line.
func quotePrefix(line string, limit int) (depth int, rest string) {
	rest = line
	for depth != limit {
		// A marker may be indented by up to three columns.
		width := indentWidth(rest)
		if width > 3 || width == len(rest) || rest[width] != '>' {
			break
		}
		depth++
		rest = rest[width+1:]
		if rest != "" && rest[0] == ' ' {
			rest = rest[1:] // one space after the marker belongs to it
		}
	}
	return depth, rest
}

// indentWidth returns the number of spaces at the start of s.
func indentWidth(s string) int {
	return len(s) - len(strings.TrimLeft(s, " "))
}

// trimIndent removes up to width spaces from the start of s.
func trimIndent(s string, width int) string {
	return s[min(width, indentWidth(s)):]
}

// isBlank reports whether a line is blank to the parser: it has nothing but
// ASCII white space (a "\r" before the line break included).
func isBlank(s string) bool {
	return strings.Trim(s, " \r\f\v") == ""
}

// opensFence reports whether a line (indented by less than four columns)
// opens a fenced code block, with which character and how long the fence is.
func opensFence(s string) (char byte, length int, ok bool) {
	s = strings.TrimLeft(s, " ")
	if s == "" || (s[0] != '`' && s[0] != '~') {
		return 0, 0, false
	}
	char = s[0]
	for length < len(s) && s[length] == char {
		length++
	}
	// The info string of a backtick fence cannot contain backticks.
	if length < 3 || (char == '`' && strings.IndexByte(s[length:], '`') >= 0) {
		return 0, 0, false
	}
	return char, length, true
}

// closesFence reports whether a line closes the fenced code block opened by
// length characters char.
func closesFence(s string, char byte, length int) bool {
	width := indentWidth(s)
	if width >= 4 {
		return false
	}
	s = s[width:]
	count := 0
	for count < len(s) && s[count] == char {
		count++
	}
	return count >= length && strings.TrimSpace(s[count:]) == ""
}

// linkTarget matches the destination of an inline link or image, which is
// not a part of the message text.
var linkTarget = regexp.MustCompile(`\]\([^)\n]*\)`)

// lostLine is the safety net behind prepareMarkdown: it reports the first line
// of a Markdown source whose text is missing from the parsed message. The
// source is the dedented one, prepareMarkdown(text, 0), in which every quote
// marker and fence is where the parser sees it; it has no placeholders, so
// they are nothing lostLine has to know about. Markup
// is ASCII punctuation, so the first word of a line — letters, digits and
// anything that is not ASCII — must be in the message, in the order of the
// lines. Lines without such a word and the fences of code blocks (whose
// language is not text) are not checked.
func lostLine(source, parsed string) (string, bool) {
	rest := parsed
	for _, line := range strings.Split(source, "\n") {
		_, content := quotePrefix(line, -1)
		content = strings.TrimLeft(content, " ")
		if strings.HasPrefix(content, "```") || strings.HasPrefix(content, "~~~") {
			continue
		}
		word := firstWord(linkTarget.ReplaceAllString(content, "]"))
		if word == "" {
			continue
		}
		at := strings.Index(rest, word)
		if at < 0 {
			return strings.TrimSpace(line), true
		}
		rest = rest[at+len(word):]
	}
	return "", false
}

// firstWord returns the first run of characters of s that cannot be markup or
// white space: ASCII letters and digits, and everything outside ASCII.
func firstWord(s string) string {
	start := -1
	for i, r := range s {
		word := r >= 0x80 && !unicode.IsSpace(r) || r < 0x80 && (unicode.IsLetter(r) || unicode.IsDigit(r))
		switch {
		case word && start < 0:
			start = i
		case !word && start >= 0:
			return s[start:i]
		}
	}
	if start < 0 {
		return ""
	}
	return s[start:]
}

// textLength is the length of a text as Telegram counts it: in UTF-16 code
// units.
func textLength(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// messageText formats and validates the text of a message: it must not be
// empty and must fit into one message.
func messageText(ctx context.Context, acc core.Account, text, format string) (string, []tg.MessageEntityClass, error) {
	if strings.TrimSpace(text) == "" {
		return "", nil, toolkit.UserError("text is required and must not be empty.")
	}
	out, entities, err := formatText(ctx, acc, text, format)
	if err != nil {
		return "", nil, err
	}
	if strings.TrimSpace(out) == "" {
		return "", nil, toolkit.UserError("text is empty after formatting: it contains only markup.")
	}
	if n := textLength(out); n > maxTextLength {
		return "", nil, toolkit.UserError("text is %d characters long, the limit of one message is %d: "+
			"shorten it or split it into several messages.", n, maxTextLength)
	}
	return out, entities, nil
}

// optionalText formats and validates a text that may be empty and is limited
// to limit characters: a caption or a draft. what names it in errors.
func optionalText(ctx context.Context, acc core.Account, what, text, format string, limit int) (string, []tg.MessageEntityClass, error) {
	out, entities, err := formatText(ctx, acc, text, format)
	if err != nil {
		return "", nil, err
	}
	if strings.TrimSpace(out) == "" {
		return "", nil, nil
	}
	if n := textLength(out); n > limit {
		return "", nil, toolkit.UserError("%s is %d characters long, the limit is %d: shorten it.", what, n, limit)
	}
	return out, entities, nil
}

// maxRichText is the documented limit of the text of a rich message, in
// characters.
const maxRichText = 32768

// richMessage builds a rich message from Markdown. Unlike an ordinary
// message, whose entities are computed here, a rich message is parsed by
// Telegram: its dialect is GitHub-flavoured Markdown with headings, nested
// and task lists, tables, math and collapsible blocks, none of which exist
// as message entities.
func richMessage(text string) (tg.InputRichMessageClass, error) {
	if strings.TrimSpace(text) == "" {
		return nil, toolkit.UserError("the text is empty: pass the message as \"text\".")
	}
	// Telegram turns a tab into one space, which flattens code.
	text = strings.ReplaceAll(text, "\t", "    ")
	if n := utf8.RuneCountInString(text); n > maxRichText {
		return nil, toolkit.UserError("the text is %d characters long, a rich message holds at most %d: shorten it or send it in parts.", n, maxRichText)
	}
	return &tg.InputRichMessageMarkdown{Markdown: text}, nil
}
