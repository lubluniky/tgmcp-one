package toolkit

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/gotd/td/tg"
)

// Builders of rich texts and blocks, to keep the tables readable.

func rt(s string) tg.RichTextClass { return &tg.TextPlain{Text: s} }

func rcat(texts ...tg.RichTextClass) tg.RichTextClass { return &tg.TextConcat{Texts: texts} }

func rbold(t tg.RichTextClass) tg.RichTextClass { return &tg.TextBold{Text: t} }

func ritalic(t tg.RichTextClass) tg.RichTextClass { return &tg.TextItalic{Text: t} }

func rlink(t tg.RichTextClass, url string) tg.RichTextClass { return &tg.TextURL{Text: t, URL: url} }

func para(s string) tg.PageBlockClass { return &tg.PageBlockParagraph{Text: rt(s)} }

func caption(text, credit string) tg.PageCaption {
	c := tg.PageCaption{Text: &tg.TextEmpty{}, Credit: &tg.TextEmpty{}}
	if text != "" {
		c.Text = rt(text)
	}
	if credit != "" {
		c.Credit = rt(credit)
	}
	return c
}

func renderBlocks(blocks ...tg.PageBlockClass) string {
	return renderRichMessage(&tg.RichMessage{Blocks: blocks}, 0)
}

// TestRichText covers every kind of rich text, through a paragraph.
func TestRichText(t *testing.T) {
	urlButton := &tg.InlineButtonTypeURL{URL: "https://example.com/go"}
	tests := []struct {
		name string
		text tg.RichTextClass
		want string
	}{
		{"plain", rt("just text"), "just text"},
		{"empty", &tg.TextEmpty{}, ""},
		{"absent", nil, ""},
		{"concat", rcat(rt("a"), &tg.TextEmpty{}, nil, rt("b")), "ab"},
		{"bold", rbold(rt("b")), "**b**"},
		{"italic", ritalic(rt("i")), "_i_"},
		{"strike", &tg.TextStrike{Text: rt("s")}, "~~s~~"},
		{"spoiler", &tg.TextSpoiler{Text: rt("s")}, "||s||"},
		{"marked", &tg.TextMarked{Text: rt("m")}, "==m=="},
		{"fixed", &tg.TextFixed{Text: rt("x := 1")}, "`x := 1`"},
		{"math", &tg.TextMath{Source: "a^2+b^2"}, "$a^2+b^2$"},
		{"url", rlink(rt("site"), "https://example.com"), "[site](https://example.com)"},
		{"url without text", rcat(rt("see "), rlink(&tg.TextEmpty{}, "https://example.com")), "see https://example.com"},
		{"url without address", rlink(rt("site"), ""), "site"},
		{"email", &tg.TextEmail{Text: rt("write us"), Email: "a@example.com"}, "write us"},
		{"email without text", &tg.TextEmail{Text: &tg.TextEmpty{}, Email: "a@example.com"}, "a@example.com"},
		{"phone", &tg.TextPhone{Text: rt("call"), Phone: "+15551234567"}, "call"},
		{"phone without text", &tg.TextPhone{Phone: "+15551234567"}, "+15551234567"},
		{"underline", &tg.TextUnderline{Text: rt("u")}, "u"},
		{"subscript", rcat(rt("H"), &tg.TextSubscript{Text: rt("2")}, rt("O")), "H2O"},
		{"superscript", rcat(rt("x"), &tg.TextSuperscript{Text: rt("2")}), "x2"},
		{"anchor", &tg.TextAnchor{Text: rt("jump"), Name: "top"}, "jump"},
		{"image", rcat(rt("see "), &tg.TextImage{DocumentID: 1, W: 10, H: 10}), "see [image]"},
		{"custom emoji", &tg.TextCustomEmoji{DocumentID: 1, Alt: "🔥"}, "🔥"},
		{"mention", &tg.TextMention{Text: rt("@alice")}, "@alice"},
		{"mention by name", &tg.TextMentionName{Text: rt("Alice"), UserID: 100}, "Alice"},
		{"hashtag", &tg.TextHashtag{Text: rt("#news")}, "#news"},
		{"bot command", &tg.TextBotCommand{Text: rt("/start")}, "/start"},
		{"cashtag", &tg.TextCashtag{Text: rt("$TON")}, "$TON"},
		{"auto url", &tg.TextAutoURL{Text: rt("https://example.com")}, "https://example.com"},
		{"auto email", &tg.TextAutoEmail{Text: rt("a@example.com")}, "a@example.com"},
		{"auto phone", &tg.TextAutoPhone{Text: rt("+15551234567")}, "+15551234567"},
		{"bank card", &tg.TextBankCard{Text: rt("4242 4242")}, "4242 4242"},
		{"ton address", &tg.TextTonAddress{Text: rt("UQabc")}, "UQabc"},
		{"date", &tg.TextDate{Text: rt("tomorrow at noon"), Date: 1700000000}, "tomorrow at noon"},
		{"date without text", &tg.TextDate{Date: 1700000000}, "2023-11-14T22:13:20Z"},
		{"diff is the new text", &tg.TextDiff{Text: rt("new"), OldText: rt("old")}, "new"},
		{"button", &tg.TextButton{Text: rt("Vote"), Type: &tg.InlineButtonTypeCallback{}}, "[button: Vote]"},
		{"url button", &tg.TextButton{Text: rt("Open"), Type: urlButton}, "[button: Open](https://example.com/go)"},

		{"nested markers", rbold(rcat(rt("bold and "), ritalic(rt("italic")))), "**bold and _italic_**"},
		{"bold link", rbold(rlink(rt("site"), "https://example.com")), "**[site](https://example.com)**"},
		{"a marker is not opened twice", rbold(rcat(rt("a "), rbold(rt("b")), rt(" c"))), "**a b c**"},
		{"whitespace stays outside markers", rcat(rt("x"), rbold(rt(" hi ")), rt("y")), "x **hi** y"},
		{"no markers around nothing", rcat(rt("a"), rbold(rt("  ")), ritalic(&tg.TextEmpty{}), rt("b")), "a  b"},
		{"no markers inside code", &tg.TextFixed{Text: rcat(rbold(rt("a")), rlink(rt("b"), "https://example.com"))}, "`ab`"},
		{"no link inside a link", rlink(rcat(rt("a "), rlink(rt("b"), "https://inner.example")), "https://outer.example"), "[a b](https://outer.example)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := renderBlocks(&tg.PageBlockParagraph{Text: tt.text}); got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

// TestRichBlocks covers every kind of block and how blocks nest.
func TestRichBlocks(t *testing.T) {
	photo := func(c tg.PageCaption) tg.PageBlockClass { return &tg.PageBlockPhoto{PhotoID: 1, Caption: c} }
	video := func(c tg.PageCaption) tg.PageBlockClass { return &tg.PageBlockVideo{VideoID: 2, Caption: c} }
	cell := func(s string) tg.PageTableCell { return tg.PageTableCell{Text: rt(s)} }
	head := func(s string) tg.PageTableCell { return tg.PageTableCell{Header: true, Text: rt(s)} }
	counted := &tg.PageBlockOrderedList{Items: []tg.PageListOrderedItemClass{
		&tg.PageListOrderedItemText{Text: rt("three")},
		&tg.PageListOrderedItemText{Text: rt("four")},
		&tg.PageListOrderedItemText{Text: rt("ten"), Value: 10},
		&tg.PageListOrderedItemText{Text: rt("eleven")},
	}}
	counted.SetStart(3)

	tests := []struct {
		name string
		rich tg.RichMessage
		want string
	}{
		{"headings", tg.RichMessage{Blocks: []tg.PageBlockClass{
			&tg.PageBlockTitle{Text: rt("Launch")},
			&tg.PageBlockSubtitle{Text: rt("What is new")},
			&tg.PageBlockKicker{Text: rt("NEWS")},
			&tg.PageBlockHeader{Text: rt("Part one")},
			&tg.PageBlockSubheader{Text: rcat(rt("Details of "), rbold(rt("it")))},
			&tg.PageBlockHeading1{Text: rt("h1")},
			&tg.PageBlockHeading2{Text: rt("h2")},
			&tg.PageBlockHeading3{Text: rt("h3")},
			&tg.PageBlockHeading4{Text: rt("h4")},
			&tg.PageBlockHeading5{Text: rt("h5")},
			&tg.PageBlockHeading6{Text: rt("two\nlines")},
		}}, "# Launch\n\nWhat is new\n\nNEWS\n\n## Part one\n\n### Details of **it**\n\n" +
			"# h1\n\n## h2\n\n### h3\n\n#### h4\n\n##### h5\n\n###### two lines"},
		{"author and date", tg.RichMessage{Blocks: []tg.PageBlockClass{
			&tg.PageBlockAuthorDate{Author: rt("Jane Doe"), PublishedDate: 1700000000},
			&tg.PageBlockAuthorDate{Author: rt("No Date")},
		}}, "Jane Doe, 2023-11-14T22:13:20Z\n\nNo Date"},
		{"paragraph and footer", tg.RichMessage{Blocks: []tg.PageBlockClass{
			&tg.PageBlockParagraph{Text: rcat(rt("  Hello, "), rbold(rt("world")), rt("\nsecond line  "))},
			&tg.PageBlockFooter{Text: rt("© nobody")},
		}}, "Hello, **world**\nsecond line\n\n© nobody"},
		{"lines do not end with whitespace", tg.RichMessage{Blocks: []tg.PageBlockClass{
			para("a  \nb\t\n\nc"),
		}}, "a\nb\n\nc"},
		{"preformatted", tg.RichMessage{Blocks: []tg.PageBlockClass{
			&tg.PageBlockPreformatted{Text: rt("func main() {\n\tprintln(1)\n}\n"), Language: "go"},
			&tg.PageBlockPreformatted{Text: rcat(rt("  plain "), rbold(rt("**kept as is**")))},
		}}, "```go\nfunc main() {\n\tprintln(1)\n}\n```\n\n```\n  plain **kept as is**\n```"},
		{"math", tg.RichMessage{Blocks: []tg.PageBlockClass{
			&tg.PageBlockMath{Source: "E = mc^2"},
		}}, "```math\nE = mc^2\n```"},
		{"divider and anchor", tg.RichMessage{Blocks: []tg.PageBlockClass{
			para("a"), &tg.PageBlockDivider{}, &tg.PageBlockAnchor{Name: "middle"}, para("b"),
		}}, "a\n\n---\n\nb"},
		{"list with a list inside an item and tasks", tg.RichMessage{Blocks: []tg.PageBlockClass{
			&tg.PageBlockList{Items: []tg.PageListItemClass{
				&tg.PageListItemText{Text: rt("one")},
				&tg.PageListItemBlocks{Blocks: []tg.PageBlockClass{
					para("two"),
					&tg.PageBlockList{Items: []tg.PageListItemClass{
						&tg.PageListItemText{Text: rt("two a")},
						&tg.PageListItemBlocks{Blocks: []tg.PageBlockClass{para("two b"), para("more\nof it")}},
					}},
				}},
				&tg.PageListItemText{Checkbox: true, Checked: true, Text: rt("done")},
				&tg.PageListItemText{Checkbox: true, Text: rt("to do")},
				&tg.PageListItemBlocks{Checkbox: true, Blocks: []tg.PageBlockClass{para("task"), para("its note")}},
				&tg.PageListItemText{Text: &tg.TextEmpty{}},
			}},
		}}, "- one\n- two\n  - two a\n  - two b\n    more\n    of it\n- [x] done\n- [ ] to do\n- [ ] task\n  its note"},
		{"ordered list with labels", tg.RichMessage{Blocks: []tg.PageBlockClass{
			&tg.PageBlockOrderedList{Items: []tg.PageListOrderedItemClass{
				&tg.PageListOrderedItemText{Num: "1.", Text: rt("first")},
				&tg.PageListOrderedItemText{Num: "2", Text: rt("second")},
				&tg.PageListOrderedItemText{Num: "c)", Checkbox: true, Checked: true, Text: rt("third")},
				&tg.PageListOrderedItemBlocks{Num: "4.", Blocks: []tg.PageBlockClass{
					para("fourth"),
					&tg.PageBlockPreformatted{Text: rt("code")},
				}},
			}},
		}}, "1. first\n2. second\nc) [x] third\n4. fourth\n   ```\n   code\n   ```"},
		{"ordered list counted from its start and values", tg.RichMessage{Blocks: []tg.PageBlockClass{counted}},
			"3. three\n4. four\n10. ten\n11. eleven"},
		{"reversed ordered list", tg.RichMessage{Blocks: []tg.PageBlockClass{
			&tg.PageBlockOrderedList{Reversed: true, Items: []tg.PageListOrderedItemClass{
				&tg.PageListOrderedItemText{Text: rt("b")},
				&tg.PageListOrderedItemText{Text: rt("a")},
			}},
		}}, "2. b\n1. a"},
		{"quotes with captions", tg.RichMessage{Blocks: []tg.PageBlockClass{
			&tg.PageBlockBlockquote{Text: rt("line one\nline two"), Caption: rt("Author")},
			&tg.PageBlockPullquote{Text: rt("pulled"), Caption: &tg.TextEmpty{}},
			&tg.PageBlockBlockquoteBlocks{
				Blocks:  []tg.PageBlockClass{para("first"), &tg.PageBlockList{Items: []tg.PageListItemClass{&tg.PageListItemText{Text: rt("item")}}}},
				Caption: rt("Source"),
			},
		}}, "> line one\n> line two\n> — Author\n\n> pulled\n\n> first\n>\n> - item\n> — Source"},
		{"details containing a list", tg.RichMessage{Blocks: []tg.PageBlockClass{
			&tg.PageBlockDetails{Title: rt("More"), Blocks: []tg.PageBlockClass{
				para("inside"),
				&tg.PageBlockList{Items: []tg.PageListItemClass{
					&tg.PageListItemText{Text: rt("a")},
					&tg.PageListItemText{Text: rt("b")},
				}},
			}},
		}}, "**More**\n\ninside\n\n- a\n- b"},
		{"table with a header row", tg.RichMessage{Blocks: []tg.PageBlockClass{
			&tg.PageBlockTable{Title: rt("Prices"), Rows: []tg.PageTableRow{
				{Cells: []tg.PageTableCell{head("Item"), head("Price")}},
				{Cells: []tg.PageTableCell{cell("Tea"), {Text: rbold(rt("$2"))}}},
				{Cells: []tg.PageTableCell{{}, cell("a|b\nc")}},
			}},
		}}, "Prices\n| Item | Price |\n|---|---|\n| Tea | **$2** |\n|  | a\\|b c |"},
		{"table without a header row, with merged cells", tg.RichMessage{Blocks: []tg.PageBlockClass{
			&tg.PageBlockTable{Rows: []tg.PageTableRow{
				{Cells: []tg.PageTableCell{{Text: rt("tall"), Rowspan: 2}, {Text: rt("wide"), Colspan: 2}}},
				{Cells: []tg.PageTableCell{cell("x"), cell("y")}},
			}},
		}}, "| tall | wide |  |\n|  | x | y |"},
		{"button row", tg.RichMessage{Blocks: []tg.PageBlockClass{
			&tg.PageBlockButtonRow{Buttons: []tg.PageButton{
				{Text: rt("Open"), Type: &tg.InlineButtonTypeURL{URL: "https://example.com"}},
				{Text: rt("Vote"), Type: &tg.InlineButtonTypeCallback{}},
			}},
		}}, "[button: Open](https://example.com) [button: Vote]"},
		{"media", tg.RichMessage{
			Blocks: []tg.PageBlockClass{
				photo(caption("A cat", "Reuters")),
				photo(caption("", "")),
				video(caption("Clip\nof the day", "")),
				&tg.PageBlockAudio{AudioID: 3, Caption: caption("Song", "")},
				&tg.PageBlockDocument{DocumentID: 4, Caption: caption("The report", "")},
				&tg.PageBlockCover{Cover: photo(caption("On top", ""))},
				&tg.PageBlockCollage{Items: []tg.PageBlockClass{photo(caption("", "")), photo(caption("", "")), photo(caption("", ""))}, Caption: caption("Trip", "")},
				&tg.PageBlockSlideshow{Items: []tg.PageBlockClass{photo(caption("", "")), video(caption("", "")), photo(caption("", ""))}, Caption: caption("", "")},
				&tg.PageBlockCollage{},
			},
			Photos:    []tg.PhotoClass{&tg.Photo{ID: 1}},
			Documents: []tg.DocumentClass{&tg.Document{ID: 2}, &tg.Document{ID: 3}, &tg.Document{ID: 4}},
		}, "[photo] A cat (Reuters)\n\n[photo]\n\n[video] Clip of the day\n\n[audio] Song\n\n[file] The report\n\n" +
			"[photo] On top\n\n[3 photos] Trip\n\n[2 photos, 1 video]\n\n[collage]"},
		{"maps, embeds, channel and related articles", tg.RichMessage{Blocks: []tg.PageBlockClass{
			&tg.PageBlockMap{Geo: &tg.GeoPoint{Lat: 55.75, Long: 37.61}, Zoom: 10, Caption: caption("Moscow", "")},
			&tg.InputPageBlockMap{Geo: &tg.InputGeoPoint{Lat: -33.5, Long: 151}, Caption: caption("", "")},
			&tg.PageBlockMap{Geo: &tg.GeoPointEmpty{}},
			&tg.PageBlockEmbed{URL: "https://youtu.be/x", HTML: "<iframe></iframe>", Caption: caption("A talk", "")},
			&tg.PageBlockEmbed{HTML: "<b>markup</b>"},
			&tg.PageBlockEmbedPost{URL: "https://t.me/news/5", Author: "News", Blocks: []tg.PageBlockClass{para("not shown")}, Caption: caption("The post", "")},
			&tg.PageBlockChannel{Channel: &tg.Channel{ID: 700, Title: "News", Username: "news"}},
			&tg.PageBlockChannel{Channel: &tg.ChannelForbidden{ID: 701, Title: "Closed"}},
			&tg.PageBlockRelatedArticles{Title: rt("See also"), Articles: []tg.PageRelatedArticle{{URL: "https://a.example"}, {URL: "https://b.example"}}},
			&tg.PageBlockRelatedArticles{Articles: []tg.PageRelatedArticle{{URL: "https://a.example"}}},
		}}, "[map: 55.75, 37.61] Moscow\n\n[map: -33.5, 151]\n\n[map]\n\n[embed: https://youtu.be/x] A talk\n\n[embed]\n\n" +
			"[embedded post: https://t.me/news/5] The post\n\n[channel: News @news]\n\n[channel: Closed]\n\n" +
			"[2 related articles] See also\n\n[1 related article]"},
		{"unsupported and absent blocks between known ones", tg.RichMessage{Blocks: []tg.PageBlockClass{
			para("before"), &tg.PageBlockUnsupported{}, nil, &tg.PageBlockThinking{Text: rt("draft reasoning")}, para("after"),
		}}, "before\n\nafter"},
		{"empty blocks", tg.RichMessage{Blocks: []tg.PageBlockClass{
			para("before"),
			&tg.PageBlockParagraph{}, &tg.PageBlockParagraph{Text: &tg.TextEmpty{}}, &tg.PageBlockTitle{Text: rt("  ")},
			&tg.PageBlockPreformatted{Text: rt("\n")}, &tg.PageBlockMath{}, &tg.PageBlockList{}, &tg.PageBlockOrderedList{},
			&tg.PageBlockBlockquote{}, &tg.PageBlockBlockquoteBlocks{}, &tg.PageBlockDetails{}, &tg.PageBlockCover{},
			&tg.PageBlockTable{Rows: []tg.PageTableRow{{Cells: []tg.PageTableCell{{}, {}}}}}, &tg.PageBlockButtonRow{},
			para("after"),
		}}, "before\n\nafter"},
		{"only unsupported blocks", tg.RichMessage{Blocks: []tg.PageBlockClass{&tg.PageBlockUnsupported{}}},
			"[article-like post whose content cannot be shown as text]"},
		{"no blocks", tg.RichMessage{}, ""},
		{"right-to-left flag changes nothing", tg.RichMessage{Rtl: true, Blocks: []tg.PageBlockClass{para("שלום")}}, "שלום"},
		{"partial message", tg.RichMessage{Part: true, Blocks: []tg.PageBlockClass{para("beginning")}},
			"beginning\n\n… [this post is longer: only its first part is shown]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := renderRichMessage(&tt.rich, 0)
			if got != tt.want {
				t.Errorf("got:\n%s\n\nwant:\n%s\n\ngot  %q\nwant %q", got, tt.want, got, tt.want)
			}
			for _, line := range strings.Split(got, "\n") {
				if strings.TrimRight(line, " \t") != line {
					t.Errorf("line %q ends with whitespace", line)
				}
			}
		})
	}
}

// TestRichTruncation checks the cap: whole blocks where that keeps enough, a
// cut inside a block otherwise, and a count of what is missing either way.
func TestRichTruncation(t *testing.T) {
	a, b, c := strings.Repeat("a", 10), strings.Repeat("b", 10), strings.Repeat("c", 10)
	tests := []struct {
		name   string
		blocks []tg.PageBlockClass
		limit  int
		want   string
	}{
		{"under the limit", []tg.PageBlockClass{para(a), para(b)}, 22, a + "\n\n" + b},
		{"no limit", []tg.PageBlockClass{para(a), para(b)}, 0, a + "\n\n" + b},
		{"cut between blocks", []tg.PageBlockClass{para(a), para(b), para(c)}, 25,
			a + "\n\n" + b + "\n\n… [truncated: 12 more characters]"},
		{"cut inside a block that hides the rest", []tg.PageBlockClass{&tg.PageBlockTitle{Text: rt("T")}, para(strings.Repeat("x", 100))}, 20,
			"# T\n\n" + strings.Repeat("x", 15) + "\n\n… [truncated: 85 more characters]"},
		{"characters, not bytes", []tg.PageBlockClass{para(strings.Repeat("я", 30))}, 10,
			strings.Repeat("я", 10) + "\n\n… [truncated: 20 more characters]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := renderRichMessage(&tg.RichMessage{Blocks: tt.blocks}, tt.limit); got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
	t.Run("the note of a partial message follows the cut", func(t *testing.T) {
		got := renderRichMessage(&tg.RichMessage{Part: true, Blocks: []tg.PageBlockClass{para(a), para(b), para(c)}}, 25)
		want := a + "\n\n" + b + "\n\n… [truncated: 12 more characters]\n\n… [this post is longer: only its first part is shown]"
		if got != want {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	})
	t.Run("a long post stays within the cap of a message", func(t *testing.T) {
		blocks := make([]tg.PageBlockClass, 500)
		for i := range blocks {
			blocks[i] = para(strings.Repeat("word ", 40))
		}
		got := renderRichMessage(&tg.RichMessage{Blocks: blocks}, maxRichText)
		text, marker, cut := strings.Cut(got, "\n\n… [truncated: ")
		if !cut || !strings.HasSuffix(marker, " more characters]") {
			t.Fatalf("no truncation marker at the end: %q", got[max(0, len(got)-80):])
		}
		if n := utf8.RuneCountInString(text); n > maxRichText || n < maxRichText/2 {
			t.Errorf("kept %d characters, want at most %d and at least half of it", n, maxRichText)
		}
	})
}

// TestRichDepth checks that nesting deeper than maxRichDepth loses its
// structure but not its text, and that no depth exhausts the stack.
func TestRichDepth(t *testing.T) {
	nestQuotes := func(levels int) tg.PageBlockClass {
		block := para("deep")
		for range levels {
			block = &tg.PageBlockBlockquoteBlocks{Blocks: []tg.PageBlockClass{block}, Caption: &tg.TextEmpty{}}
		}
		return block
	}
	nestStyles := func(levels int) tg.RichTextClass {
		text := rt("deep")
		for i := range levels {
			if i%2 == 0 {
				text = ritalic(text)
			} else {
				text = rbold(text)
			}
		}
		return text
	}

	if got, want := renderBlocks(nestQuotes(16)), strings.Repeat("> ", 16)+"deep"; got != want {
		t.Errorf("16 levels, which Telegram allows:\ngot  %q\nwant %q", got, want)
	}
	if got, want := renderBlocks(nestQuotes(40)), strings.Repeat("> ", maxRichDepth)+"deep"; got != want {
		t.Errorf("40 levels of quotes:\ngot  %q\nwant %q", got, want)
	}
	if got, want := renderBlocks(&tg.PageBlockParagraph{Text: nestStyles(40)}), "**_deep_**"; got != want {
		t.Errorf("40 levels of styles: got %q, want %q", got, want)
	}
	// What is below the cap is reduced to its text, a piece per line.
	below := &tg.PageBlockDetails{Title: rbold(rt("title")), Blocks: []tg.PageBlockClass{
		&tg.PageBlockList{Items: []tg.PageListItemClass{
			&tg.PageListItemText{Text: rt("item")},
			&tg.PageListItemBlocks{Blocks: []tg.PageBlockClass{&tg.PageBlockBlockquote{Text: rt("quote"), Caption: rt("who")}}},
		}},
		&tg.PageBlockTable{Title: rt("table"), Rows: []tg.PageTableRow{{Cells: []tg.PageTableCell{{Text: rt("cell")}}}}},
		&tg.PageBlockPhoto{Caption: caption("not text", "")},
		&tg.PageBlockHeading2{Text: rlink(rt("heading"), "https://example.com")},
	}}
	if got, want := flatText(below), "title\nitem\nquote\nwho\ntable\ncell\nheading"; got != want {
		t.Errorf("flat text:\ngot  %q\nwant %q", got, want)
	}

	const hostile = 200000
	if got := renderBlocks(nestQuotes(hostile)); !strings.HasSuffix(got, "deep") {
		t.Errorf("%d levels of quotes lost the text: %q", hostile, got[max(0, len(got)-40):])
	}
	if got := renderBlocks(&tg.PageBlockParagraph{Text: nestStyles(hostile)}); got != "**_deep_**" {
		t.Errorf("%d levels of styles: got %q", hostile, got)
	}
}

// TestRichEveryKindIsSafe renders the zero value of every block, list item
// and rich text Telegram defines in this layer, between two known siblings:
// nothing may panic, and the siblings must survive.
func TestRichEveryKindIsSafe(t *testing.T) {
	construct := tg.TypesConstructorMap()
	classes := tg.ClassConstructorsMap()
	check := func(t *testing.T, got string) {
		t.Helper()
		if !strings.HasPrefix(got, "before") || !strings.HasSuffix(got, "after") {
			t.Errorf("siblings were lost: %q", got)
		}
	}
	for _, id := range classes[tg.PageBlockClassName] {
		block, ok := construct[id]().(tg.PageBlockClass)
		if !ok {
			t.Fatalf("constructor %#x is not a page block", id)
		}
		t.Run(block.TypeName(), func(t *testing.T) {
			check(t, renderBlocks(para("before"), block, para("after")))
			_ = flatText(block)
		})
	}
	for _, id := range classes[tg.RichTextClassName] {
		text, ok := construct[id]().(tg.RichTextClass)
		if !ok {
			t.Fatalf("constructor %#x is not a rich text", id)
		}
		t.Run(text.TypeName(), func(t *testing.T) {
			check(t, renderBlocks(&tg.PageBlockParagraph{Text: rcat(rt("before"), text, rt("after"))}))
			_ = plainText(text)
		})
	}
	for _, id := range classes[tg.PageListItemClassName] {
		item, ok := construct[id]().(tg.PageListItemClass)
		if !ok {
			t.Fatalf("constructor %#x is not a list item", id)
		}
		t.Run(item.TypeName(), func(t *testing.T) {
			check(t, renderBlocks(para("before"), &tg.PageBlockList{Items: []tg.PageListItemClass{item, nil}}, para("after")))
		})
	}
	for _, id := range classes[tg.PageListOrderedItemClassName] {
		item, ok := construct[id]().(tg.PageListOrderedItemClass)
		if !ok {
			t.Fatalf("constructor %#x is not an ordered list item", id)
		}
		t.Run(item.TypeName(), func(t *testing.T) {
			check(t, renderBlocks(para("before"), &tg.PageBlockOrderedList{Items: []tg.PageListOrderedItemClass{item, nil}}, para("after")))
		})
	}
}
