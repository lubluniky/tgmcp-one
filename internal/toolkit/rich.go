package toolkit

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gotd/td/tg"
)

// maxRichText caps the text rendered from a rich message, in characters. An
// ordinary message cannot exceed the 4096 characters Telegram allows; a rich
// one is an article of up to 32768 characters of text (the documented
// limit), and markup added here makes the rendering somewhat longer. The cap
// leaves room for a post of full length and still bounds the result.
const maxRichText = 40000

// maxRichDepth caps how deep blocks and texts may nest and still be rendered
// with their structure. Telegram allows 16 levels; what lies deeper is not a
// post written in an app, and is reduced to its text without recursion.
const maxRichDepth = 32

// maxTableColumns caps the columns a cell may span: the number comes from the
// network and is turned into that many empty cells.
const maxTableColumns = 64

const (
	// richPartNote ends the text of a rich message of which Telegram sent
	// only a part (the whole takes a separate request): the model must not
	// take the beginning for the whole post.
	richPartNote = "… [this post is longer: only its first part is shown]"
	// richUnsupportedNote stands for a rich message that has content, all of
	// it of kinds that cannot be rendered, so that the post is not shown as
	// an empty message.
	richUnsupportedNote = "[article-like post whose content cannot be shown as text]"
)

// renderRichMessage renders a rich message (an article-like post built from
// Instant View page blocks) as Markdown: the inline markers of FormatText,
// plus what an article needs and Telegram's own Markdown for rich messages
// has ("#" headings, "- [ ]" tasks, pipe tables, "$…$" math), so that a post
// is read in the dialect it is written in. Photos, videos and other media are
// named in place by a placeholder in square brackets. Blocks are separated by
// a blank line. Kinds this code does not know are skipped: Telegram adds new
// ones with every layer, and their siblings must still be shown.
//
// The text is cut after limit characters, on a block boundary where that
// keeps at least half of the limit, and then ends with a line that says how
// much is missing. A limit of 0 or less means no cap.
func renderRichMessage(rm *tg.RichMessage, limit int) string {
	if rm == nil {
		return ""
	}
	var r richRenderer
	var parts []string
	for _, b := range rm.Blocks {
		if s := tidy(r.block(b)); s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 && r.skipped {
		parts = append(parts, richUnsupportedNote)
	}
	text := capRichText(parts, limit)
	if rm.Part {
		text = joinBlocks(text, richPartNote)
	}
	return text
}

// capRichText joins rendered top-level blocks and applies the length cap.
func capRichText(parts []string, limit int) string {
	full := strings.Join(parts, "\n\n")
	total := utf8.RuneCountInString(full)
	if limit <= 0 || total <= limit {
		return full
	}
	// Whole blocks first: a cut inside a block can leave a code fence or a
	// bold run open.
	var (
		kept string
		used int
	)
	for _, p := range parts {
		n := utf8.RuneCountInString(p)
		if kept != "" {
			n += 2
		}
		if used+n > limit {
			break
		}
		kept, used = joinBlocks(kept, p), used+n
	}
	// One huge block must not hide what follows a short title: when whole
	// blocks would leave most of the budget unused, cut inside the block.
	if used < limit/2 {
		kept, _ = Truncate(full, limit)
		kept = strings.TrimRight(strings.TrimSuffix(kept, "…"), " \t\n")
		used = utf8.RuneCountInString(kept)
	}
	return joinBlocks(kept, fmt.Sprintf("… [truncated: %d more characters]", total-used))
}

// richStyle is the set of inline markers that are open around a rich text. A
// marker is not opened twice ("**a **b** c**" closes too early), and nothing
// is opened inside code, where markers would be shown literally.
type richStyle uint8

const (
	styleBold richStyle = 1 << iota
	styleItalic
	styleStrike
	styleSpoiler
	styleMark
	styleLink
	styleCode
)

type richRenderer struct {
	// depth is how many blocks and texts enclose the one being rendered.
	depth int
	// skipped is set when a block was left out because its kind is
	// unsupported or not known here.
	skipped bool
}

// inline renders a rich text; unknown kinds yield nothing.
func (r *richRenderer) inline(t tg.RichTextClass, st richStyle) string {
	r.depth++
	defer func() { r.depth-- }()
	if r.depth > maxRichDepth {
		return plainText(t)
	}
	switch v := t.(type) {
	case *tg.TextPlain:
		return v.Text
	case *tg.TextConcat:
		var b strings.Builder
		for _, part := range v.Texts {
			b.WriteString(r.inline(part, st))
		}
		return b.String()

	case *tg.TextBold:
		return r.marked(v.Text, st, styleBold, "**")
	case *tg.TextItalic:
		return r.marked(v.Text, st, styleItalic, "_")
	case *tg.TextStrike:
		return r.marked(v.Text, st, styleStrike, "~~")
	case *tg.TextSpoiler:
		return r.marked(v.Text, st, styleSpoiler, "||")
	case *tg.TextMarked:
		return r.marked(v.Text, st, styleMark, "==")
	case *tg.TextFixed:
		inner := r.inline(v.Text, st|styleCode)
		// Unlike the other markers, code keeps its whitespace inside: there
		// it is content.
		if st&styleCode != 0 || strings.TrimSpace(inner) == "" {
			return inner
		}
		return "`" + inner + "`"
	case *tg.TextMath:
		if st&styleCode != 0 || strings.TrimSpace(v.Source) == "" {
			return v.Source
		}
		return "$" + v.Source + "$"

	case *tg.TextURL:
		return r.link(v.Text, v.URL, st)
	case *tg.TextButton:
		return r.button(v.Text, v.Type, st)
	case *tg.TextEmail:
		return orText(r.inline(v.Text, st), v.Email)
	case *tg.TextPhone:
		return orText(r.inline(v.Text, st), v.Phone)
	case *tg.TextDate:
		return orText(r.inline(v.Text, st), FormatTime(v.Date))

	case *tg.TextCustomEmoji:
		return v.Alt
	case *tg.TextImage:
		return "[image]"

	case richTextWrapper:
		// The kinds that decorate or classify their text without a Markdown
		// form: underline, subscript, superscript, anchor, mention, mention
		// by name, hashtag, bot command, cashtag, the automatic links, bank
		// card, TON address, and a diff, whose text is the new one.
		return r.inline(v.GetText(), st)
	}
	return ""
}

// richTextWrapper is a rich text that wraps another one.
type richTextWrapper interface {
	GetText() tg.RichTextClass
}

// plainText returns the text of a rich text without any markup. It does not
// recurse: it is what remains of a text nested deeper than maxRichDepth.
func plainText(t tg.RichTextClass) string {
	var b strings.Builder
	stack := []tg.RichTextClass{t}
	for len(stack) > 0 {
		t, stack = stack[len(stack)-1], stack[:len(stack)-1]
		switch v := t.(type) {
		case *tg.TextPlain:
			b.WriteString(v.Text)
		case *tg.TextConcat:
			for i := len(v.Texts) - 1; i >= 0; i-- {
				stack = append(stack, v.Texts[i])
			}
		case *tg.TextCustomEmoji:
			b.WriteString(v.Alt)
		case *tg.TextMath:
			b.WriteString(v.Source)
		case richTextWrapper:
			stack = append(stack, v.GetText())
		}
	}
	return b.String()
}

// marked renders a text inside a pair of markers, unless the same marker is
// already open or the text is inside code.
func (r *richRenderer) marked(t tg.RichTextClass, st, flag richStyle, marker string) string {
	if st&(flag|styleCode) != 0 {
		return r.inline(t, st)
	}
	return wrapMarkers(r.inline(t, st|flag), marker, marker)
}

// link renders a text that leads to url. A link inside a link or inside code
// cannot be written in Markdown: there the text alone is kept.
func (r *richRenderer) link(t tg.RichTextClass, url string, st richStyle) string {
	if st&(styleLink|styleCode) != 0 || url == "" {
		return r.inline(t, st)
	}
	text := r.inline(t, st|styleLink)
	if strings.TrimSpace(text) == "" {
		return text + url
	}
	return wrapMarkers(text, "[", "]("+url+")")
}

// button renders a button as a placeholder, since nothing here can press it,
// with the address it opens when it has one.
func (r *richRenderer) button(t tg.RichTextClass, kind tg.InlineButtonTypeClass, st richStyle) string {
	text := oneLine(r.inline(t, st|styleLink))
	if st&(styleLink|styleCode) != 0 {
		return text
	}
	label := "[" + joinNonEmpty(": ", "button", text) + "]"
	if _, url, _ := inlineButtonKind(kind); url != "" {
		label += "(" + url + ")"
	}
	return label
}

// line renders a rich text that must stay on one line (a caption, a table
// cell, a button).
func (r *richRenderer) line(t tg.RichTextClass) string {
	return oneLine(r.inline(t, 0))
}

// text renders the rich text of a block.
func (r *richRenderer) text(t tg.RichTextClass) string {
	return strings.TrimSpace(r.inline(t, 0))
}

// heading renders a title or a header of the given level.
func (r *richRenderer) heading(level int, t tg.RichTextClass) string {
	if text := r.line(t); text != "" {
		return strings.Repeat("#", level) + " " + text
	}
	return ""
}

// blocks renders nested blocks, skipping the ones that yield nothing.
func (r *richRenderer) blocks(bs []tg.PageBlockClass, sep string) string {
	var parts []string
	for _, b := range bs {
		if s := r.block(b); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, sep)
}

// block renders one page block; it returns "" for a block that has nothing to
// show or that is not known.
func (r *richRenderer) block(b tg.PageBlockClass) string {
	r.depth++
	defer func() { r.depth-- }()
	if r.depth > maxRichDepth {
		return flatText(b)
	}
	switch v := b.(type) {
	case *tg.PageBlockTitle:
		return r.heading(1, v.Text)
	case *tg.PageBlockHeader:
		return r.heading(2, v.Text)
	case *tg.PageBlockSubheader:
		return r.heading(3, v.Text)
	case *tg.PageBlockHeading1:
		return r.heading(1, v.Text)
	case *tg.PageBlockHeading2:
		return r.heading(2, v.Text)
	case *tg.PageBlockHeading3:
		return r.heading(3, v.Text)
	case *tg.PageBlockHeading4:
		return r.heading(4, v.Text)
	case *tg.PageBlockHeading5:
		return r.heading(5, v.Text)
	case *tg.PageBlockHeading6:
		return r.heading(6, v.Text)
	case *tg.PageBlockSubtitle:
		return r.text(v.Text)
	case *tg.PageBlockKicker:
		return r.text(v.Text)
	case *tg.PageBlockParagraph:
		return r.text(v.Text)
	case *tg.PageBlockFooter:
		return r.text(v.Text)
	case *tg.PageBlockAuthorDate:
		return joinNonEmpty(", ", r.line(v.Author), FormatTime(v.PublishedDate))

	case *tg.PageBlockPreformatted:
		code := strings.Trim(r.inline(v.Text, styleCode), "\n")
		if strings.TrimSpace(code) == "" {
			return ""
		}
		return "```" + v.Language + "\n" + code + "\n```"
	case *tg.PageBlockMath:
		if source := strings.Trim(v.Source, "\n"); strings.TrimSpace(source) != "" {
			return "```math\n" + source + "\n```"
		}
		return ""
	case *tg.PageBlockDivider:
		return "---"

	case *tg.PageBlockList:
		var items []string
		for _, it := range v.Items {
			// The fields are read rather than the getters of the interface,
			// which ask the flags: those are set only on decoded values.
			var (
				content           string
				checkbox, checked bool
			)
			switch item := it.(type) {
			case *tg.PageListItemText:
				checkbox, checked, content = item.Checkbox, item.Checked, r.text(item.Text)
			case *tg.PageListItemBlocks:
				checkbox, checked, content = item.Checkbox, item.Checked, r.blocks(item.Blocks, "\n")
			default:
				continue
			}
			if s := listItem("-", checkbox, checked, content); s != "" {
				items = append(items, s)
			}
		}
		return strings.Join(items, "\n")
	case *tg.PageBlockOrderedList:
		return r.orderedList(v)

	case *tg.PageBlockBlockquote:
		return quote(r.text(v.Text), r.line(v.Caption))
	case *tg.PageBlockPullquote:
		return quote(r.text(v.Text), r.line(v.Caption))
	case *tg.PageBlockBlockquoteBlocks:
		return quote(r.blocks(v.Blocks, "\n\n"), r.line(v.Caption))

	case *tg.PageBlockDetails:
		// Markdown has no collapsible section: the title in bold, then what
		// the section holds.
		title := wrapMarkers(oneLine(r.inline(v.Title, styleBold)), "**", "**")
		return joinBlocks(title, r.blocks(v.Blocks, "\n\n"))
	case *tg.PageBlockTable:
		return r.table(v)
	case *tg.PageBlockButtonRow:
		buttons := make([]string, 0, len(v.Buttons))
		for _, button := range v.Buttons {
			buttons = append(buttons, r.button(button.Text, button.Type, 0))
		}
		return strings.Join(buttons, " ")

	case *tg.PageBlockPhoto:
		return r.placeholder("photo", v.Caption)
	case *tg.PageBlockVideo:
		return r.placeholder("video", v.Caption)
	case *tg.PageBlockAudio:
		return r.placeholder("audio", v.Caption)
	case *tg.PageBlockDocument:
		return r.placeholder("file", v.Caption)
	case *tg.PageBlockCover:
		// A cover is a photo or a video shown on top: named as what it is.
		return r.block(v.Cover)
	case *tg.PageBlockCollage:
		return r.placeholder(countMedia(v.Items, "collage"), v.Caption)
	case *tg.PageBlockSlideshow:
		return r.placeholder(countMedia(v.Items, "slideshow"), v.Caption)
	case *tg.PageBlockMap:
		if point, ok := v.Geo.(*tg.GeoPoint); ok {
			return r.placeholder(mapLabel(point.Lat, point.Long), v.Caption)
		}
		return r.placeholder("map", v.Caption)
	case *tg.InputPageBlockMap:
		if point, ok := v.Geo.(*tg.InputGeoPoint); ok {
			return r.placeholder(mapLabel(point.Lat, point.Long), v.Caption)
		}
		return r.placeholder("map", v.Caption)
	case *tg.PageBlockEmbed:
		// Only the address: the HTML of an embed is markup for a browser.
		return r.placeholder(joinNonEmpty(": ", "embed", oneLine(v.URL)), v.Caption)
	case *tg.PageBlockEmbedPost:
		return r.placeholder(joinNonEmpty(": ", "embedded post", oneLine(v.URL)), v.Caption)
	case *tg.PageBlockChannel:
		return "[" + joinNonEmpty(": ", "channel", channelName(v.Channel)) + "]"
	case *tg.PageBlockRelatedArticles:
		label := "related articles"
		switch n := len(v.Articles); {
		case n == 1:
			label = "1 related article"
		case n > 1:
			label = strconv.Itoa(n) + " related articles"
		}
		return joinNonEmpty(" ", "["+label+"]", r.line(v.Title))
	}
	// An anchor has nothing to show and the "thinking" of an AI exists only
	// in drafts. The rest is content that is lost: a block Telegram itself
	// calls unsupported, or a kind added by a later layer.
	switch b.(type) {
	case nil, *tg.PageBlockAnchor, *tg.PageBlockThinking:
	default:
		r.skipped = true
	}
	return ""
}

// table renders a table as a pipe table, under its title. The first row is a
// header (with the line of dashes after it) when Telegram marks all of its
// cells so; a table without one is just its rows. Markdown tables have no
// merged cells: a cell that spans several columns or rows is followed by
// empty cells there, which keeps the other cells in their columns.
func (r *richRenderer) table(v *tg.PageBlockTable) string {
	var (
		lines   []string
		covered []int // per column: rows still covered by a cell from above
		filled  bool  // some cell has text
	)
	for i, row := range v.Rows {
		var cells []string
		isHeader := i == 0 && len(row.Cells) > 0
		skipCovered := func() {
			for len(cells) < len(covered) && covered[len(cells)] > 0 {
				covered[len(cells)]--
				cells = append(cells, "")
			}
		}
		for _, cell := range row.Cells {
			skipCovered()
			isHeader = isHeader && cell.Header
			// A "|" in a cell would start a new column.
			text := strings.ReplaceAll(r.line(cell.Text), "|", `\|`)
			filled = filled || text != ""
			for n := range min(max(cell.Colspan, 1), maxTableColumns) {
				if n > 0 {
					text = ""
				}
				for len(covered) <= len(cells) {
					covered = append(covered, 0)
				}
				covered[len(cells)] = max(cell.Rowspan, 1) - 1
				cells = append(cells, text)
			}
		}
		skipCovered()
		if len(cells) == 0 {
			continue
		}
		lines = append(lines, "| "+strings.Join(cells, " | ")+" |")
		if isHeader {
			lines = append(lines, "|"+strings.Repeat("---|", len(cells)))
		}
	}
	if !filled {
		lines = nil
	}
	return joinNonEmpty("\n", r.line(v.Title), strings.Join(lines, "\n"))
}

// orderedList renders a numbered list. Instant View sends the label of every
// item ("1.", "a)"); where it is absent the number is counted here from the
// start of the list and the explicit values of the items, as HTML does.
func (r *richRenderer) orderedList(v *tg.PageBlockOrderedList) string {
	next, step := 1, 1
	if v.Reversed {
		next, step = len(v.Items), -1
	}
	if _, ok := v.GetStart(); ok || v.Start != 0 {
		next = v.Start
	}
	var items []string
	for _, it := range v.Items {
		var (
			num, content      string
			value             int
			hasValue          bool
			checkbox, checked bool
		)
		switch item := it.(type) {
		case *tg.PageListOrderedItemText:
			num, value, content = item.Num, item.Value, r.text(item.Text)
			checkbox, checked = item.Checkbox, item.Checked
			_, hasValue = item.GetValue()
		case *tg.PageListOrderedItemBlocks:
			num, value, content = item.Num, item.Value, r.blocks(item.Blocks, "\n")
			checkbox, checked = item.Checkbox, item.Checked
			_, hasValue = item.GetValue()
		default:
			continue
		}
		if hasValue || value != 0 {
			next = value
		}
		label := oneLine(num)
		switch {
		case label == "":
			label = strconv.Itoa(next) + "."
		case !strings.HasSuffix(label, ".") && !strings.HasSuffix(label, ")"):
			label += "."
		}
		next += step
		if s := listItem(label, checkbox, checked, content); s != "" {
			items = append(items, s)
		}
	}
	return strings.Join(items, "\n")
}

// flatText returns the text of a block and of everything inside it, a piece
// per line, without structure. It does not recurse: it is what remains of a
// block nested deeper than maxRichDepth.
func flatText(b tg.PageBlockClass) string {
	var lines []string
	stack := []any{b}
	for len(stack) > 0 {
		var node any
		node, stack = stack[len(stack)-1], stack[:len(stack)-1]
		switch v := node.(type) {
		case tg.RichTextClass:
			if line := oneLine(plainText(v)); line != "" {
				lines = append(lines, line)
			}
		case tg.PageBlockClass:
			children := blockChildren(v)
			for i := len(children) - 1; i >= 0; i-- {
				stack = append(stack, children[i])
			}
		}
	}
	return strings.Join(lines, "\n")
}

// blockChildren lists the texts (tg.RichTextClass) and the blocks
// (tg.PageBlockClass) a block holds, in reading order. Media are left out, as
// is what block does not show either.
func blockChildren(b tg.PageBlockClass) []any {
	var out []any
	blocks := func(bs []tg.PageBlockClass) {
		for _, b := range bs {
			out = append(out, b)
		}
	}
	switch v := b.(type) {
	case *tg.PageBlockThinking, *tg.PageBlockEmbedPost:
		return nil
	case *tg.PageBlockMath:
		return []any{&tg.TextPlain{Text: v.Source}}
	case *tg.PageBlockAuthorDate:
		return []any{v.Author}
	case *tg.PageBlockCover:
		return []any{v.Cover}
	case *tg.PageBlockList:
		for _, it := range v.Items {
			switch item := it.(type) {
			case *tg.PageListItemText:
				out = append(out, item.Text)
			case *tg.PageListItemBlocks:
				blocks(item.Blocks)
			}
		}
	case *tg.PageBlockOrderedList:
		for _, it := range v.Items {
			switch item := it.(type) {
			case *tg.PageListOrderedItemText:
				out = append(out, item.Text)
			case *tg.PageListOrderedItemBlocks:
				blocks(item.Blocks)
			}
		}
	case *tg.PageBlockTable:
		out = append(out, v.Title)
		for _, row := range v.Rows {
			for _, cell := range row.Cells {
				out = append(out, cell.Text)
			}
		}
	case *tg.PageBlockButtonRow:
		for _, button := range v.Buttons {
			out = append(out, button.Text)
		}
	case *tg.PageBlockDetails:
		out = append(out, v.Title)
		blocks(v.Blocks)
	case *tg.PageBlockBlockquoteBlocks:
		blocks(v.Blocks)
		out = append(out, v.Caption)
	case interface{ GetCaption() tg.RichTextClass }: // the quotes
		if text, ok := b.(richTextWrapper); ok {
			out = append(out, text.GetText())
		}
		out = append(out, v.GetCaption())
	case richTextWrapper: // titles, headings, paragraphs, code
		out = append(out, v.GetText())
	}
	return out
}

// placeholder names a piece of media in place: "[photo] caption (credit)".
func (r *richRenderer) placeholder(label string, c tg.PageCaption) string {
	caption, credit := r.line(c.Text), r.line(c.Credit)
	if caption != "" && credit != "" {
		credit = "(" + credit + ")"
	}
	return joinNonEmpty(" ", "["+label+"]", caption, credit)
}

// listItem renders one item of a list: the marker, then the content with its
// further lines indented under it. An item with nothing in it is dropped,
// unless it is a checkbox, whose state is the content.
func listItem(marker string, checkbox, checked bool, content string) string {
	if checkbox {
		box := "[ ]"
		if checked {
			box = "[x]"
		}
		content = joinNonEmpty(" ", box, content)
	}
	if content == "" {
		return ""
	}
	// Further lines are indented by the width of the marker ("- " is two
	// columns, "10. " four): that is what GitHub-flavoured Markdown needs to
	// read them back as part of the item, and rich messages are written in
	// the dialect they are read in.
	indent := strings.Repeat(" ", utf8.RuneCountInString(marker)+1)
	lines := strings.Split(content, "\n")
	for i := 1; i < len(lines); i++ {
		if lines[i] != "" {
			lines[i] = indent + lines[i]
		}
	}
	return marker + " " + strings.Join(lines, "\n")
}

// quote renders a block quote with its caption (the source of the quote) as
// its last line.
func quote(text, caption string) string {
	if caption != "" {
		text = joinNonEmpty("\n", text, "— "+caption)
	}
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if l == "" {
			lines[i] = ">"
		} else {
			lines[i] = "> " + l
		}
	}
	return strings.Join(lines, "\n")
}

// countMedia names the content of a collage or a slideshow: "3 photos",
// "2 photos, 1 video". empty is the name of one with nothing in it.
func countMedia(items []tg.PageBlockClass, empty string) string {
	var photos, videos, others int
	for _, it := range items {
		if cover, ok := it.(*tg.PageBlockCover); ok {
			it = cover.Cover
		}
		switch it.(type) {
		case *tg.PageBlockPhoto:
			photos++
		case *tg.PageBlockVideo:
			videos++
		case nil:
		default:
			others++
		}
	}
	label := joinNonEmpty(", ", plural(photos, "photo"), plural(videos, "video"), plural(others, "item"))
	if label == "" {
		return empty
	}
	return label
}

func mapLabel(lat, long float64) string {
	return "map: " + strconv.FormatFloat(lat, 'f', -1, 64) + ", " + strconv.FormatFloat(long, 'f', -1, 64)
}

func plural(n int, noun string) string {
	switch n {
	case 0:
		return ""
	case 1:
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// channelName names the channel a block points at: "Title @username".
func channelName(c tg.ChatClass) string {
	switch v := c.(type) {
	case *tg.Channel:
		if v.Username != "" {
			return joinNonEmpty(" ", oneLine(v.Title), "@"+v.Username)
		}
		return oneLine(v.Title)
	case *tg.ChannelForbidden:
		return oneLine(v.Title)
	case *tg.Chat:
		return oneLine(v.Title)
	}
	return ""
}

// wrapMarkers puts s between an opening and a closing marker, keeping the
// whitespace around it outside, as FormatText does. Text that is empty or
// only whitespace gets no markers: "****" is not empty bold, it is noise.
func wrapMarkers(s, open, closing string) string {
	core := strings.TrimSpace(s)
	if core == "" {
		return s
	}
	start := strings.Index(s, core)
	return s[:start] + open + core + closing + s[start+len(core):]
}

// oneLine collapses every run of whitespace, line breaks included, into one
// space.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// orText returns s, or fallback when s has nothing to show.
func orText(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

// joinNonEmpty joins the parts that are not empty.
func joinNonEmpty(sep string, parts ...string) string {
	kept := parts[:0:0]
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, sep)
}

// joinBlocks joins two pieces of text with a blank line between them.
func joinBlocks(a, b string) string {
	return joinNonEmpty("\n\n", a, b)
}

// tidy removes the whitespace at the end of every line and the empty lines
// around a rendered block.
func tidy(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t\r")
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n")
}
