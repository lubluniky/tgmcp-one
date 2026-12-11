package toolkit_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/core/coretest"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// u16 returns the length of s in UTF-16 code units, the unit of entity
// offsets.
func u16(s string) int { return len(utf16.Encode([]rune(s))) }

// entityAt builds an entity that covers the first occurrence of part in text.
func entityAt(t *testing.T, text, part string, build func(offset, length int) tg.MessageEntityClass) tg.MessageEntityClass {
	t.Helper()
	idx := strings.Index(text, part)
	if idx < 0 {
		t.Fatalf("%q is not in %q", part, text)
	}
	return build(u16(text[:idx]), u16(part))
}

func TestFormatText(t *testing.T) {
	bold := func(o, l int) tg.MessageEntityClass { return &tg.MessageEntityBold{Offset: o, Length: l} }
	italic := func(o, l int) tg.MessageEntityClass { return &tg.MessageEntityItalic{Offset: o, Length: l} }
	code := func(o, l int) tg.MessageEntityClass { return &tg.MessageEntityCode{Offset: o, Length: l} }
	link := func(url string) func(o, l int) tg.MessageEntityClass {
		return func(o, l int) tg.MessageEntityClass { return &tg.MessageEntityTextURL{Offset: o, Length: l, URL: url} }
	}

	t.Run("offsets are UTF-16 units", func(t *testing.T) {
		// The emoji takes two UTF-16 units and Cyrillic letters one each.
		text := "👍 Привет, смотри сюда и код x := 1"
		got := toolkit.FormatText(text, []tg.MessageEntityClass{
			entityAt(t, text, "Привет", bold),
			entityAt(t, text, "сюда", link("https://example.com/a")),
			entityAt(t, text, "x := 1", code),
		})
		want := "👍 **Привет**, смотри [сюда](https://example.com/a) и код `x := 1`"
		if got != want {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	})
	t.Run("nested entities", func(t *testing.T) {
		text := "bold and italic inside"
		got := toolkit.FormatText(text, []tg.MessageEntityClass{
			entityAt(t, text, "italic", italic),
			entityAt(t, text, "bold and italic", bold),
		})
		if want := "**bold and _italic_** inside"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
	t.Run("crossing entities stay balanced", func(t *testing.T) {
		text := "aaa bbb ccc"
		got := toolkit.FormatText(text, []tg.MessageEntityClass{
			entityAt(t, text, "aaa bbb", bold),
			entityAt(t, text, "bbb ccc", italic),
		})
		if want := "**aaa _bbb_**_ ccc_"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
	t.Run("whitespace stays outside of the markup", func(t *testing.T) {
		got := toolkit.FormatText("hello world", []tg.MessageEntityClass{bold(0, 6)})
		if want := "**hello** world"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
	t.Run("pre, mention, quote, spoiler, strike", func(t *testing.T) {
		text := "see Bob\nline one\nline two\nfmt.Println()\nsecret gone"
		got := toolkit.FormatText(text, []tg.MessageEntityClass{
			entityAt(t, text, "Bob", func(o, l int) tg.MessageEntityClass {
				return &tg.MessageEntityMentionName{Offset: o, Length: l, UserID: 42}
			}),
			entityAt(t, text, "line one\nline two", func(o, l int) tg.MessageEntityClass {
				return &tg.MessageEntityBlockquote{Offset: o, Length: l}
			}),
			entityAt(t, text, "fmt.Println()", func(o, l int) tg.MessageEntityClass {
				return &tg.MessageEntityPre{Offset: o, Length: l, Language: "go"}
			}),
			entityAt(t, text, "secret", func(o, l int) tg.MessageEntityClass {
				return &tg.MessageEntitySpoiler{Offset: o, Length: l}
			}),
			entityAt(t, text, "gone", func(o, l int) tg.MessageEntityClass {
				return &tg.MessageEntityStrike{Offset: o, Length: l}
			}),
		})
		want := "see [Bob](tg://user?id=42)\n> line one\n> line two\n```go\nfmt.Println()\n```\n||secret|| ~~gone~~"
		if got != want {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	})
	t.Run("plain entities and bad offsets", func(t *testing.T) {
		text := "ping @alice https://example.com"
		got := toolkit.FormatText(text, []tg.MessageEntityClass{
			&tg.MessageEntityMention{Offset: 5, Length: 6},
			&tg.MessageEntityURL{Offset: 12, Length: 19},
			&tg.MessageEntityBold{Offset: 400, Length: 5},
			&tg.MessageEntityBold{Offset: 28, Length: 500},
		})
		if want := "ping @alice https://example.**com**"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
}

var (
	alice   = &tg.User{ID: 100, AccessHash: 1, FirstName: "Alice", LastName: "Doe", Username: "alice"}
	botUser = &tg.User{ID: 300, AccessHash: 3, FirstName: "Helper", Username: "helper_bot", Bot: true}
	group   = &tg.Chat{ID: 500, Title: "Family", ParticipantsCount: 4}
	news    = &tg.Channel{ID: 700, AccessHash: 7, Title: "News", Username: "news", Broadcast: true}
	forum   = &tg.Channel{ID: 800, AccessHash: 8, Title: "Dev forum", Megagroup: true, Forum: true}
)

func testEntities() tg.Entities {
	return toolkit.EntitiesFrom(
		[]tg.UserClass{alice, botUser, &tg.UserEmpty{ID: 1}},
		[]tg.ChatClass{group, news, forum, &tg.ChatEmpty{ID: 2}},
	)
}

func testAccount() core.Account {
	return coretest.NewAccount(core.AccountInfo{ID: "main", State: core.StateReady, UserID: 1, FirstName: "Me", Username: "me_user"}, nil)
}

// render describes a message and returns it with its JSON form.
func render(t *testing.T, m tg.MessageClass) (*toolkit.Message, string) {
	t.Helper()
	msg := toolkit.RenderMessage(context.Background(), testAccount(), m, testEntities())
	if msg == nil {
		t.Fatal("message was rendered as nil")
	}
	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	return msg, string(data)
}

func TestRenderTextMessage(t *testing.T) {
	text := "Hi 👋 read the docs"
	msg, js := render(t, &tg.Message{
		ID:      10,
		PeerID:  &tg.PeerUser{UserID: 100},
		Date:    1700000000,
		Message: text,
		Entities: []tg.MessageEntityClass{
			entityAt(t, text, "docs", func(o, l int) tg.MessageEntityClass {
				return &tg.MessageEntityTextURL{Offset: o, Length: l, URL: "https://docs.example"}
			}),
		},
		EditDate: 1700000100,
		Reactions: tg.MessageReactions{Results: []tg.ReactionCount{
			{Reaction: &tg.ReactionEmoji{Emoticon: "👍"}, Count: 3, ChosenOrder: 1},
			{Reaction: &tg.ReactionCustomEmoji{DocumentID: 55}, Count: 1},
		}},
	})
	// The sender of an incoming private message is the other user.
	want := `{"id":10,"chat_id":100,"date":"2023-11-14T22:13:20Z",` +
		`"sender":{"id":100,"type":"user","name":"Alice Doe","username":"alice"},` +
		`"text":"Hi 👋 read the [docs](https://docs.example)","edit_date":"2023-11-14T22:15:00Z",` +
		`"reactions":[{"emoji":"👍","count":3,"chosen":true},{"emoji":"custom:55","count":1}]}`
	if js != want {
		t.Errorf("got  %s\nwant %s", js, want)
	}
	if msg.Out {
		t.Error("incoming message is marked out")
	}
}

func TestRenderOutgoingPrivateMessage(t *testing.T) {
	msg, _ := render(t, &tg.Message{ID: 11, Out: true, PeerID: &tg.PeerUser{UserID: 100}, Date: 1700000000, Message: "ok"})
	if !msg.Out || msg.Sender == nil || msg.Sender.ID != 1 || msg.Sender.Name != "Me" {
		t.Errorf("sender of an outgoing private message = %+v, want the account itself", msg.Sender)
	}
}

func TestRenderReplyForwardAndTopic(t *testing.T) {
	msg, _ := render(t, &tg.Message{
		ID:     20,
		FromID: &tg.PeerUser{UserID: 100},
		PeerID: &tg.PeerChannel{ChannelID: 800},
		Date:   1700000000,
		ReplyTo: &tg.MessageReplyHeader{
			ForumTopic: true, ReplyToMsgID: 15, ReplyToTopID: 5,
			QuoteText: "the quoted part",
		},
		FwdFrom: tg.MessageFwdHeader{
			FromID: &tg.PeerChannel{ChannelID: 700}, Date: 1690000000, ChannelPost: 99, PostAuthor: "Editor",
		},
		ViaBotID:  300,
		Message:   "forwarded text",
		GroupedID: 13579246801234567,
		Pinned:    true,
	})
	if msg.ChatID != -1000000000800 {
		t.Errorf("chat id = %d", msg.ChatID)
	}
	if msg.ReplyTo == nil || msg.ReplyTo.MessageID != 15 || msg.ReplyTo.Quote != "the quoted part" {
		t.Errorf("reply = %+v", msg.ReplyTo)
	}
	if msg.TopicID != 5 || msg.ThreadID != 0 {
		t.Errorf("topic %d, thread %d; want topic 5", msg.TopicID, msg.ThreadID)
	}
	fwd := msg.Forward
	if fwd == nil || fwd.From == nil || fwd.From.ID != -1000000000700 || fwd.From.Type != "channel" ||
		fwd.From.Name != "News" || fwd.MessageID != 99 || fwd.Signature != "Editor" || fwd.Date != "2023-07-22T04:26:40Z" {
		t.Errorf("forward = %+v (from %+v)", fwd, fwd.From)
	}
	if msg.ViaBot == nil || msg.ViaBot.Type != "bot" || msg.ViaBot.Username != "helper_bot" {
		t.Errorf("via bot = %+v", msg.ViaBot)
	}
	if msg.AlbumID != "13579246801234567" || !msg.Pinned {
		t.Errorf("album %q, pinned %v", msg.AlbumID, msg.Pinned)
	}

	t.Run("message in a topic that is not a reply", func(t *testing.T) {
		msg, _ := render(t, &tg.Message{
			ID: 21, FromID: &tg.PeerUser{UserID: 100}, PeerID: &tg.PeerChannel{ChannelID: 800}, Date: 1,
			ReplyTo: &tg.MessageReplyHeader{ForumTopic: true, ReplyToMsgID: 5},
		})
		if msg.TopicID != 5 || msg.ReplyTo != nil {
			t.Errorf("topic %d, reply %+v; want topic 5 and no reply", msg.TopicID, msg.ReplyTo)
		}
	})
	t.Run("forward from a hidden user", func(t *testing.T) {
		msg, _ := render(t, &tg.Message{
			ID: 22, PeerID: &tg.PeerUser{UserID: 100}, Date: 1,
			FwdFrom: tg.MessageFwdHeader{FromName: "Hidden Person", Date: 5},
		})
		if msg.Forward == nil || msg.Forward.From != nil || msg.Forward.FromName != "Hidden Person" {
			t.Errorf("forward = %+v", msg.Forward)
		}
	})
	t.Run("reply to a story and in another chat", func(t *testing.T) {
		msg, _ := render(t, &tg.Message{
			ID: 23, PeerID: &tg.PeerUser{UserID: 100}, Date: 1,
			ReplyTo: &tg.MessageReplyStoryHeader{Peer: &tg.PeerUser{UserID: 100}, StoryID: 7},
		})
		if msg.ReplyTo == nil || msg.ReplyTo.StoryID != 7 || msg.ReplyTo.StoryChatID != 100 {
			t.Errorf("story reply = %+v", msg.ReplyTo)
		}
		msg, _ = render(t, &tg.Message{
			ID: 24, PeerID: &tg.PeerUser{UserID: 100}, Date: 1,
			ReplyTo: &tg.MessageReplyHeader{ReplyToMsgID: 3, ReplyToPeerID: &tg.PeerChannel{ChannelID: 700}, ReplyToTopID: 2},
		})
		if msg.ReplyTo == nil || msg.ReplyTo.ChatID != -1000000000700 || msg.ThreadID != 2 {
			t.Errorf("cross-chat reply = %+v, thread %d", msg.ReplyTo, msg.ThreadID)
		}
	})
}

func TestRenderChannelPost(t *testing.T) {
	msg, _ := render(t, &tg.Message{
		ID: 30, Post: true, PeerID: &tg.PeerChannel{ChannelID: 700}, Date: 1700000000,
		Message: "Breaking", Views: 1200, Forwards: 7, PostAuthor: "Editor", Noforwards: true,
		Replies: tg.MessageReplies{Comments: true, Replies: 14, ChannelID: 800},
	})
	if msg.Sender == nil || msg.Sender.ID != -1000000000700 || msg.Sender.Type != "channel" || msg.Sender.Username != "news" {
		t.Errorf("sender of a channel post = %+v, want the channel", msg.Sender)
	}
	if msg.Views != 1200 || msg.Forwards != 7 || msg.Signature != "Editor" || !msg.Protected {
		t.Errorf("post fields = %+v", msg)
	}
	if msg.ReplyCount != 14 || msg.CommentsChatID != -1000000000800 {
		t.Errorf("comments: %d in %d", msg.ReplyCount, msg.CommentsChatID)
	}
}

func TestRenderMedia(t *testing.T) {
	photo := &tg.MessageMediaPhoto{Spoiler: true, Photo: &tg.Photo{
		ID: 1, AccessHash: 2, FileReference: []byte{9}, DCID: 4,
		Sizes: []tg.PhotoSizeClass{
			&tg.PhotoStrippedSize{Type: "i", Bytes: []byte{1}},
			&tg.PhotoSize{Type: "m", W: 320, H: 240, Size: 20000},
			&tg.PhotoSizeProgressive{Type: "y", W: 1280, H: 960, Sizes: []int{5000, 40000, 150000}},
		},
	}}
	video := &tg.MessageMediaDocument{Video: true, Document: &tg.Document{
		ID: 3, AccessHash: 4, MimeType: "video/mp4", Size: 5 << 20, DCID: 2,
		Attributes: []tg.DocumentAttributeClass{
			&tg.DocumentAttributeVideo{Duration: 61.4, W: 1920, H: 1080},
			&tg.DocumentAttributeFilename{FileName: "clip.mp4"},
		},
	}}
	voice := &tg.MessageMediaDocument{Voice: true, Document: &tg.Document{
		ID: 5, MimeType: "audio/ogg", Size: 9000,
		Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeAudio{Voice: true, Duration: 12}},
	}}
	sticker := &tg.MessageMediaDocument{Document: &tg.Document{
		ID: 6, MimeType: "image/webp", Size: 3000,
		Attributes: []tg.DocumentAttributeClass{
			&tg.DocumentAttributeImageSize{W: 512, H: 512},
			&tg.DocumentAttributeSticker{Alt: "😎"},
		},
	}}
	file := &tg.MessageMediaDocument{Document: &tg.Document{
		ID: 7, MimeType: "application/pdf", Size: 1234,
		Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: "report.pdf"}},
	}}
	poll := &tg.MessageMediaPoll{
		Poll: tg.Poll{
			Question: tg.TextWithEntities{Text: "Lunch?"}, Quiz: true,
			Answers: []tg.PollAnswerClass{
				&tg.PollAnswer{Text: tg.TextWithEntities{Text: "Pizza"}, Option: []byte{0}},
				&tg.PollAnswer{Text: tg.TextWithEntities{Text: "Sushi"}, Option: []byte{1}},
			},
		},
		Results: tg.PollResults{TotalVoters: 5, Results: []tg.PollAnswerVoters{
			{Option: []byte{1}, Voters: 4, Chosen: true, Correct: true},
			{Option: []byte{0}, Voters: 1},
		}},
	}

	tests := []struct {
		name  string
		media tg.MessageMediaClass
		want  string
	}{
		{"photo", photo, `{"type":"photo","mime_type":"image/jpeg","size":150000,"width":1280,"height":960,"downloadable":true,"spoiler":true}`},
		{"expired photo", &tg.MessageMediaPhoto{TTLSeconds: 10}, `{"type":"photo","self_destruct":true}`},
		{"video", video, `{"type":"video","file_name":"clip.mp4","mime_type":"video/mp4","size":5242880,"duration":61,"width":1920,"height":1080,"downloadable":true}`},
		{"voice", voice, `{"type":"voice","mime_type":"audio/ogg","size":9000,"duration":12,"downloadable":true}`},
		{"sticker", sticker, `{"type":"sticker","mime_type":"image/webp","size":3000,"width":512,"height":512,"downloadable":true,"emoji":"😎"}`},
		{"file", file, `{"type":"document","file_name":"report.pdf","mime_type":"application/pdf","size":1234,"downloadable":true}`},
		{"poll", poll, `{"type":"poll","poll":{"question":"Lunch?","options":[{"index":0,"text":"Pizza","voters":1},{"index":1,"text":"Sushi","voters":4,"chosen":true,"correct":true}],"total_voters":5,"quiz":true,"anonymous":true}}`},
		{"webpage", &tg.MessageMediaWebPage{Webpage: &tg.WebPage{URL: "https://example.com", SiteName: "Example", Title: "Hello", Description: strings.Repeat("я", 400)}},
			`{"type":"webpage","title":"Hello","description":"` + strings.Repeat("я", 300) + `…","url":"https://example.com","site_name":"Example"}`},
		{"contact", &tg.MessageMediaContact{PhoneNumber: "15551234567", FirstName: "Bob", UserID: 42}, `{"type":"contact","contact":{"phone":"15551234567","first_name":"Bob","user_id":42}}`},
		{"venue", &tg.MessageMediaVenue{Geo: &tg.GeoPoint{Lat: 52.5, Long: 13.4}, Title: "Cafe", Address: "Main St 1"}, `{"type":"venue","title":"Cafe","location":{"latitude":52.5,"longitude":13.4,"address":"Main St 1"}}`},
		{"dice", &tg.MessageMediaDice{Emoticon: "🎲", Value: 6}, `{"type":"dice","emoji":"🎲","value":6}`},
		{"unsupported", &tg.MessageMediaUnsupported{}, `{"type":"unsupported"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := json.Marshal(toolkit.RenderMedia(tt.media))
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != tt.want {
				t.Errorf("got  %s\nwant %s", data, tt.want)
			}
		})
	}
	if toolkit.RenderMedia(nil) != nil || toolkit.RenderMedia(&tg.MessageMediaEmpty{}) != nil {
		t.Error("empty media was rendered")
	}

	t.Run("file location", func(t *testing.T) {
		f, ok := toolkit.MessageFile(photo)
		loc, isPhoto := f.Location.(*tg.InputPhotoFileLocation)
		if !ok || !isPhoto || !f.Photo || loc.ThumbSize != "y" || loc.ID != 1 || loc.AccessHash != 2 ||
			f.Size != 150000 || f.MimeType != "image/jpeg" || f.DC != 4 {
			t.Errorf("photo file = %+v (%+v)", f, f.Location)
		}
		f, ok = toolkit.MessageFile(video)
		doc, isDoc := f.Location.(*tg.InputDocumentFileLocation)
		if !ok || !isDoc || f.Photo || doc.ID != 3 || f.Name != "clip.mp4" || f.Size != 5<<20 || f.MimeType != "video/mp4" {
			t.Errorf("document file = %+v (%+v)", f, f.Location)
		}
		for _, media := range []tg.MessageMediaClass{nil, poll, &tg.MessageMediaPhoto{TTLSeconds: 10}, &tg.MessageMediaDocument{}} {
			if _, ok := toolkit.MessageFile(media); ok {
				t.Errorf("%T has a file", media)
			}
		}
	})
}

func TestRenderButtons(t *testing.T) {
	msg, _ := render(t, &tg.Message{
		ID: 40, FromID: &tg.PeerUser{UserID: 300}, PeerID: &tg.PeerUser{UserID: 300}, Date: 1, Message: "Choose",
		ReplyMarkup: &tg.ReplyInlineMarkup{Rows: []tg.KeyboardInlineButtonRow{
			{Buttons: []tg.KeyboardInlineButton{
				{Text: "Yes", Type: &tg.InlineButtonTypeCallback{Data: []byte("secret-payload")}},
				{Text: "Site", Type: &tg.InlineButtonTypeURL{URL: "https://example.com"}},
			}},
			{Buttons: []tg.KeyboardInlineButton{
				{Text: "Copy code", Type: &tg.InlineButtonTypeCopy{CopyText: "1234"}},
			}},
		}},
	})
	data, _ := json.Marshal(msg.Buttons)
	want := `[{"index":0,"row":0,"text":"Yes","kind":"callback"},` +
		`{"index":1,"row":0,"text":"Site","kind":"url","url":"https://example.com"},` +
		`{"index":2,"row":1,"text":"Copy code","kind":"copy","value":"1234"}]`
	if string(data) != want {
		t.Errorf("got  %s\nwant %s", data, want)
	}

	msg, _ = render(t, &tg.Message{
		ID: 41, PeerID: &tg.PeerUser{UserID: 300}, Date: 1,
		ReplyMarkup: &tg.ReplyKeyboardMarkup{Rows: []tg.KeyboardButtonRow{{Buttons: []tg.KeyboardButton{
			{Text: "Menu", Type: &tg.ButtonTypeDefault{}},
			{Text: "Share phone", Type: &tg.ButtonTypeRequestPhone{}},
		}}}},
	})
	if len(msg.Buttons) != 2 || msg.Buttons[0].Kind != "keyboard" || msg.Buttons[1].Kind != "request" {
		t.Errorf("keyboard buttons = %+v", msg.Buttons)
	}
}

func TestRenderServiceMessages(t *testing.T) {
	service := func(from int64, action tg.MessageActionClass) *tg.MessageService {
		return &tg.MessageService{
			ID: 50, FromID: &tg.PeerUser{UserID: from}, PeerID: &tg.PeerChat{ChatID: 500}, Date: 1700000000, Action: action,
		}
	}
	tests := []struct {
		name string
		msg  *tg.MessageService
		want string
	}{
		{"create", service(100, &tg.MessageActionChatCreate{Title: "Family", Users: []int64{100, 300}}),
			`created the group "Family" with "Alice Doe" (@alice, id 100), "Helper" (@helper_bot, id 300)`},
		{"add", service(100, &tg.MessageActionChatAddUser{Users: []int64{300, 999}}), `added "Helper" (@helper_bot, id 300), user 999`},
		{"join", service(100, &tg.MessageActionChatAddUser{Users: []int64{100}}), "joined the chat"},
		{"leave", service(100, &tg.MessageActionChatDeleteUser{UserID: 100}), "left the chat"},
		{"remove", service(100, &tg.MessageActionChatDeleteUser{UserID: 300}), `removed "Helper" (@helper_bot, id 300)`},
		{"title", service(100, &tg.MessageActionChatEditTitle{Title: "New"}), `changed the title to "New"`},
		{"migrate", service(100, &tg.MessageActionChatMigrateTo{ChannelID: 800}), "upgraded the group to a supergroup: use chat -1000000000800 from now on"},
		{"missed call", service(100, &tg.MessageActionPhoneCall{Reason: &tg.PhoneCallDiscardReasonMissed{}}), "missed call"},
		{"call", service(100, &tg.MessageActionPhoneCall{Video: true, Duration: 95}), "video call, 1m35s"},
		{"auto delete", service(100, &tg.MessageActionSetMessagesTTL{Period: 86400}), "set messages to auto-delete after 24h0m0s"},
		{"fallback", service(100, &tg.MessageActionSuggestBirthday{}), "suggest birthday"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg, _ := render(t, tt.msg)
			if msg.Action != tt.want {
				t.Errorf("action = %q, want %q", msg.Action, tt.want)
			}
			if msg.Text != "" || msg.Sender == nil || msg.ChatID != -500 || msg.Date != "2023-11-14T22:13:20Z" {
				t.Errorf("service message = %+v", msg)
			}
		})
	}

	pin := service(100, &tg.MessageActionPinMessage{})
	pin.ReplyTo = &tg.MessageReplyHeader{ReplyToMsgID: 42}
	if msg, _ := render(t, pin); msg.Action != "pinned message 42" || msg.ReplyTo != nil {
		t.Errorf("pin = %q, reply %+v", msg.Action, msg.ReplyTo)
	}
}

// The text of a service message is a sentence that tgmcp writes around text
// that strangers chose. Such text is quoted, so that it cannot pose as part of
// the sentence.
func TestServiceMessageQuotesForeignText(t *testing.T) {
	mallory := &tg.User{ID: 400, FirstName: `Bob (id 7), removed "Alice Doe" (id 100)`, LastName: "and left the chat"}
	plain := &tg.User{ID: 401, FirstName: "Олег 👋"}
	ents := toolkit.EntitiesFrom([]tg.UserClass{alice, mallory, plain}, []tg.ChatClass{group})
	tests := []struct {
		name   string
		action tg.MessageActionClass
		want   string
	}{
		{"name with a sentence in it", &tg.MessageActionChatAddUser{Users: []int64{400}},
			`added "Bob (id 7), removed \"Alice Doe\" (id 100) and left the chat" (id 400)`},
		{"name in the middle", &tg.MessageActionInviteToGroupCall{Users: []int64{400, 401}},
			`invited "Bob (id 7), removed \"Alice Doe\" (id 100) and left the chat" (id 400), "Олег 👋" (id 401) to the video chat`},
		{"removed user", &tg.MessageActionChatDeleteUser{UserID: 401}, `removed "Олег 👋" (id 401)`},
		{"login domain", &tg.MessageActionBotAllowed{Domain: "example.com"},
			`allowed the bot to message them by logging in on "example.com"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := toolkit.RenderMessage(context.Background(), testAccount(), &tg.MessageService{
				ID: 51, FromID: &tg.PeerUser{UserID: 100}, PeerID: &tg.PeerChat{ChatID: 500}, Date: 1700000000, Action: tt.action,
			}, ents)
			if msg == nil || msg.Action != tt.want {
				t.Fatalf("action = %+v, want %q", msg, tt.want)
			}
		})
	}
}

func TestRenderSkipsEmptyMessages(t *testing.T) {
	acc := testAccount()
	got := toolkit.RenderMessages(context.Background(), acc, []tg.MessageClass{
		&tg.MessageEmpty{ID: 1},
		&tg.Message{ID: 2, PeerID: &tg.PeerUser{UserID: 100}, Date: 1, Message: "a"},
		nil,
		&tg.MessageService{ID: 3, PeerID: &tg.PeerChat{ChatID: 500}, Date: 1, Action: &tg.MessageActionChatDeletePhoto{}},
	}, testEntities())
	if len(got) != 2 || got[0].ID != 2 || got[1].ID != 3 {
		t.Errorf("rendered %d messages: %+v", len(got), got)
	}
	// A sender Telegram did not send along is described by its ID only.
	msg := toolkit.RenderMessage(context.Background(), acc,
		&tg.Message{ID: 4, FromID: &tg.PeerUser{UserID: 12345}, PeerID: &tg.PeerChat{ChatID: 500}, Date: 1}, tg.Entities{})
	if msg.Sender == nil || msg.Sender.ID != 12345 || msg.Sender.Name != "" || msg.Sender.Type != "user" {
		t.Errorf("unknown sender = %+v", msg.Sender)
	}
}

func TestSentMessages(t *testing.T) {
	acc := testAccount()
	ctx := context.Background()

	got := toolkit.SentMessages(ctx, acc, &tg.Updates{
		Updates: []tg.UpdateClass{
			&tg.UpdateMessageID{ID: 7},
			&tg.UpdateNewChannelMessage{Message: &tg.Message{ID: 7, Out: true, Post: true, PeerID: &tg.PeerChannel{ChannelID: 700}, Date: 1, Message: "one"}},
			&tg.UpdateNewMessage{Message: &tg.Message{ID: 8, Out: true, PeerID: &tg.PeerUser{UserID: 100}, Date: 1, Message: "two"}},
		},
		Users: []tg.UserClass{alice},
		Chats: []tg.ChatClass{news},
	})
	if len(got) != 2 || got[0].ID != 7 || got[0].Sender.Name != "News" || got[1].Text != "two" {
		t.Errorf("messages of Updates = %+v", got)
	}

	// The short answer to a plain text message has no chat and no text: the
	// caller builds the message itself.
	if short := toolkit.SentMessages(ctx, acc, &tg.UpdateShortSentMessage{Out: true, ID: 9, Date: 1700000000}); len(short) != 0 {
		t.Errorf("messages of UpdateShortSentMessage = %+v, want none", short)
	}

	chat := toolkit.SentMessages(ctx, acc, &tg.UpdateShortChatMessage{ID: 10, FromID: 100, ChatID: 500, Date: 1, Message: "hey"})
	if len(chat) != 1 || chat[0].ChatID != -500 || chat[0].Sender.ID != 100 || chat[0].Text != "hey" {
		t.Errorf("message of UpdateShortChatMessage = %+v", chat)
	}

	if got := toolkit.SentMessages(ctx, acc, &tg.UpdatesTooLong{}); len(got) != 0 {
		t.Errorf("messages of UpdatesTooLong = %+v", got)
	}
}

func TestRenderChats(t *testing.T) {
	yes, no := true, false
	tests := []struct {
		name string
		got  *toolkit.Chat
		want toolkit.Chat
	}{
		{"user", toolkit.RenderUserChat(&tg.User{ID: 100, FirstName: "Alice", LastName: "Doe", Username: "alice", Contact: true, Phone: "15550001"}),
			toolkit.Chat{ID: 100, Type: "user", Title: "Alice Doe", Username: "alice", Phone: "15550001", IsContact: true, CanSend: &yes}},
		{"bot", toolkit.RenderUserChat(botUser),
			toolkit.Chat{ID: 300, Type: "bot", Title: "Helper", Username: "helper_bot", CanSend: &yes}},
		{"deleted user", toolkit.RenderUserChat(&tg.User{ID: 5, Deleted: true}),
			toolkit.Chat{ID: 5, Type: "user", Title: "Deleted Account", Deleted: true, CanSend: &no}},
		{"group", toolkit.RenderChat(&tg.Chat{ID: 500, Title: "Family", ParticipantsCount: 4}),
			toolkit.Chat{ID: -500, Type: "group", Title: "Family", MemberCount: 4, Role: "member", CanSend: &yes}},
		{"migrated group", toolkit.RenderChat(&tg.Chat{ID: 501, Title: "Old", Deactivated: true, MigratedTo: &tg.InputChannel{ChannelID: 800}}),
			toolkit.Chat{ID: -501, Type: "group", Title: "Old", Role: "left", CanSend: &no, MigratedTo: -1000000000800}},
		{"channel subscriber", toolkit.RenderChat(news),
			toolkit.Chat{ID: -1000000000700, Type: "channel", Title: "News", Username: "news", Role: "member", CanSend: &no}},
		{"channel admin", toolkit.RenderChat(&tg.Channel{ID: 701, Title: "Mine", Broadcast: true, AdminRights: tg.ChatAdminRights{PostMessages: true}}),
			toolkit.Chat{ID: -1000000000701, Type: "channel", Title: "Mine", Role: "admin", CanSend: &yes}},
		{"forum", toolkit.RenderChat(forum),
			toolkit.Chat{ID: -1000000000800, Type: "supergroup", Title: "Dev forum", Forum: true, Role: "member", CanSend: &yes}},
		{"muted in supergroup", toolkit.RenderChat(&tg.Channel{ID: 802, Title: "Quiet", Megagroup: true, DefaultBannedRights: tg.ChatBannedRights{SendMessages: true}}),
			toolkit.Chat{ID: -1000000000802, Type: "supergroup", Title: "Quiet", Role: "member", CanSend: &no}},
		{"left private supergroup", toolkit.RenderChat(&tg.Channel{ID: 803, Title: "Gone", Megagroup: true, Left: true}),
			toolkit.Chat{ID: -1000000000803, Type: "supergroup", Title: "Gone", Role: "left", CanSend: &no}},
		{"forbidden channel", toolkit.RenderChat(&tg.ChannelForbidden{ID: 804, Title: "Banned", Megagroup: true}),
			toolkit.Chat{ID: -1000000000804, Type: "supergroup", Title: "Banned", Role: "banned", CanSend: &no}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _ := json.Marshal(tt.got)
			want, _ := json.Marshal(tt.want)
			if string(got) != string(want) {
				t.Errorf("got  %s\nwant %s", got, want)
			}
		})
	}
	if toolkit.RenderChat(&tg.ChatEmpty{}) != nil || toolkit.RenderUserChat(nil) != nil || toolkit.RenderPeer(nil) != nil {
		t.Error("an empty chat was rendered")
	}

	t.Run("resolved peer", func(t *testing.T) {
		acc := testAccount()
		if err := acc.Peers().Apply(context.Background(), []tg.UserClass{alice}, []tg.ChatClass{forum}); err != nil {
			t.Fatal(err)
		}
		p, err := acc.ResolvePeer(context.Background(), "-1000000000800")
		if err != nil {
			t.Fatal(err)
		}
		if c := toolkit.RenderPeer(p); c.ID != -1000000000800 || c.Type != "supergroup" || !c.Forum {
			t.Errorf("rendered peer = %+v", c)
		}
		p, err = acc.ResolvePeer(context.Background(), "100")
		if err != nil {
			t.Fatal(err)
		}
		if c := toolkit.RenderPeer(p); c.ID != 100 || c.Type != "user" || c.Title != "Alice Doe" {
			t.Errorf("rendered peer = %+v", c)
		}
	})
}

func TestRenderUser(t *testing.T) {
	u := toolkit.RenderUser(&tg.User{
		ID: 100, FirstName: "Alice", Usernames: []tg.Username{{Username: "old", Active: false}, {Username: "alice_nft", Active: true}},
		Contact: true, MutualContact: true, Premium: true, Status: &tg.UserStatusOffline{WasOnline: 1700000000},
	})
	data, _ := json.Marshal(u)
	want := `{"id":100,"first_name":"Alice","username":"alice_nft","is_contact":true,"mutual_contact":true,"premium":true,"status":"offline","last_seen":"2023-11-14T22:13:20Z"}`
	if string(data) != want {
		t.Errorf("got  %s\nwant %s", data, want)
	}
	if got := toolkit.RenderUser(&tg.User{ID: 1, Status: &tg.UserStatusRecently{}}); got.Status != "recently" || got.LastSeen != "" {
		t.Errorf("status = %+v", got)
	}
}

func TestPeerID(t *testing.T) {
	for peer, want := range map[tg.PeerClass]int64{
		&tg.PeerUser{UserID: 42}:        42,
		&tg.PeerChat{ChatID: 42}:        -42,
		&tg.PeerChannel{ChannelID: 42}:  -1000000000042,
		&tg.PeerChannel{ChannelID: 1e9}: -1001000000000,
	} {
		if got := toolkit.PeerID(peer); got != want {
			t.Errorf("PeerID(%+v) = %d, want %d", peer, got, want)
		}
	}
	if toolkit.PeerID(nil) != 0 {
		t.Error("PeerID(nil) is not 0")
	}
	if toolkit.FormatTime(0) != "" || toolkit.FormatTime(1700000000) != "2023-11-14T22:13:20Z" {
		t.Error("FormatTime is wrong")
	}
}

// Whitespace inside code is content: the indentation of the first line of a
// block must stay inside the fence, in line with the lines below it.
func TestFormatTextKeepsWhitespaceInsideCode(t *testing.T) {
	block := "  if x:\n    return 1"
	got := toolkit.FormatText(block, []tg.MessageEntityClass{&tg.MessageEntityPre{Offset: 0, Length: u16(block), Language: "python"}})
	if want := "```python\n  if x:\n    return 1\n```"; got != want {
		t.Errorf("code block = %q, want %q", got, want)
	}
	inline := "type ` ` between words"
	got = toolkit.FormatText("type   between words", []tg.MessageEntityClass{&tg.MessageEntityCode{Offset: 5, Length: 1}})
	if got != inline {
		t.Errorf("inline code = %q, want %q", got, inline)
	}
	// Other markup still keeps the surrounding whitespace outside.
	got = toolkit.FormatText("a bold b", []tg.MessageEntityClass{&tg.MessageEntityBold{Offset: 1, Length: 6}})
	if want := "a **bold** b"; got != want {
		t.Errorf("bold = %q, want %q", got, want)
	}
}

// TestRenderRichMessage checks that an article-like post, whose content is in
// the rich message and not in the text, is rendered as the text of the
// message.
func TestRenderRichMessage(t *testing.T) {
	plain := func(s string) tg.RichTextClass { return &tg.TextPlain{Text: s} }
	rich := tg.RichMessage{
		Blocks: []tg.PageBlockClass{
			&tg.PageBlockHeading1{Text: plain("Release notes")},
			&tg.PageBlockParagraph{Text: &tg.TextConcat{Texts: []tg.RichTextClass{
				plain("Read the "),
				&tg.TextURL{Text: &tg.TextBold{Text: plain("docs")}, URL: "https://docs.example"},
				plain("."),
			}}},
			&tg.PageBlockPhoto{PhotoID: 1, Caption: tg.PageCaption{Text: plain("The new screen"), Credit: &tg.TextEmpty{}}},
			&tg.PageBlockList{Items: []tg.PageListItemClass{
				&tg.PageListItemText{Text: plain("faster")},
				&tg.PageListItemText{Text: plain("smaller")},
			}},
		},
		Photos: []tg.PhotoClass{&tg.Photo{ID: 1, AccessHash: 2, FileReference: []byte{9}, DCID: 4,
			Sizes: []tg.PhotoSizeClass{&tg.PhotoSize{Type: "m", W: 320, H: 240, Size: 20000}}}},
	}
	const richText = "# Release notes\n\nRead the [**docs**](https://docs.example).\n\n[photo] The new screen\n\n- faster\n- smaller"

	t.Run("only a rich message", func(t *testing.T) {
		// As Telegram sends it: no text, no media, the flag of the field set.
		post := &tg.Message{ID: 31, Post: true, PeerID: &tg.PeerChannel{ChannelID: 700}, Date: 1700000000, Pinned: true}
		post.SetRichMessage(rich)
		msg, js := render(t, post)
		if msg.Text != richText {
			t.Errorf("text:\ngot  %q\nwant %q", msg.Text, richText)
		}
		if !msg.Rich || msg.RichPartial {
			t.Errorf("rich = %v, rich_partial = %v, want true and false", msg.Rich, msg.RichPartial)
		}
		// The photo inside the post is named in the text; it is not the
		// attachment of the message.
		if msg.Media != nil {
			t.Errorf("media = %+v, want none", msg.Media)
		}
		if !strings.Contains(js, `"rich":true`) || strings.Contains(js, "rich_partial") || strings.Contains(js, `"media"`) {
			t.Errorf("JSON: %s", js)
		}
	})
	t.Run("ordinary text and a rich message", func(t *testing.T) {
		text := "Intro for old apps"
		msg, _ := render(t, &tg.Message{
			ID: 32, Post: true, PeerID: &tg.PeerChannel{ChannelID: 700}, Date: 1700000000,
			Message: text,
			Entities: []tg.MessageEntityClass{entityAt(t, text, "Intro", func(o, l int) tg.MessageEntityClass {
				return &tg.MessageEntityBold{Offset: o, Length: l}
			})},
			Media: &tg.MessageMediaGeo{Geo: &tg.GeoPoint{Lat: 1, Long: 2}},
			// Without the flag: the field itself is what counts.
			RichMessage: rich,
		})
		if want := "**Intro** for old apps\n\n" + richText; msg.Text != want {
			t.Errorf("text:\ngot  %q\nwant %q", msg.Text, want)
		}
		if !msg.Rich {
			t.Error("rich is not set")
		}
		if msg.Media == nil || msg.Media.Type != "location" {
			t.Errorf("media = %+v, want the ordinary attachment of the message", msg.Media)
		}
	})
	t.Run("only a part of the rich message", func(t *testing.T) {
		post := &tg.Message{ID: 33, Post: true, PeerID: &tg.PeerChannel{ChannelID: 700}, Date: 1700000000}
		post.SetRichMessage(tg.RichMessage{Part: true, Blocks: []tg.PageBlockClass{&tg.PageBlockParagraph{Text: plain("It begins")}}})
		msg, js := render(t, post)
		if want := "It begins\n\n… [this post is longer: only its first part is shown]"; msg.Text != want {
			t.Errorf("text:\ngot  %q\nwant %q", msg.Text, want)
		}
		if !msg.Rich || !msg.RichPartial || !strings.Contains(js, `"rich":true,"rich_partial":true`) {
			t.Errorf("rich = %v, rich_partial = %v, JSON: %s", msg.Rich, msg.RichPartial, js)
		}
	})
	t.Run("a very long post is cut", func(t *testing.T) {
		blocks := make([]tg.PageBlockClass, 400)
		for i := range blocks {
			blocks[i] = &tg.PageBlockParagraph{Text: plain(strings.Repeat("word ", 20))}
		}
		msg, _ := render(t, &tg.Message{ID: 34, PeerID: &tg.PeerChannel{ChannelID: 700}, Date: 1, RichMessage: tg.RichMessage{Blocks: blocks}})
		if n := len([]rune(msg.Text)); n > 40100 || !strings.HasSuffix(msg.Text, " more characters]") {
			t.Errorf("%d characters, ending with %q", n, msg.Text[len(msg.Text)-60:])
		}
	})
	t.Run("an ordinary message is not rich", func(t *testing.T) {
		msg, js := render(t, &tg.Message{ID: 35, PeerID: &tg.PeerUser{UserID: 100}, Date: 1, Message: "hi"})
		if msg.Rich || msg.RichPartial || strings.Contains(js, "rich") {
			t.Errorf("JSON: %s", js)
		}
	})
}
