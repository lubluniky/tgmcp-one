package toolkit

import (
	"fmt"
	"math"
	"strings"

	"github.com/gotd/td/tg"
)

// maxPreviewText caps descriptions of link previews, games and invoices.
const maxPreviewText = 300

// Media is the LLM-facing description of what is attached to a message. Only
// the fields that make sense for the Type are set.
type Media struct {
	// Type is one of: "photo", "video", "video_note" (round video), "voice",
	// "audio", "animation" (GIF), "sticker", "document" (any other file),
	// "webpage" (link preview), "poll", "todo_list", "contact", "location",
	// "live_location", "venue", "dice", "game", "invoice", "story",
	// "giveaway", "giveaway_results", "paid_media", "unsupported".
	Type string `json:"type"`

	// Files: photos, videos, audio, documents, stickers.
	//
	// FileName is the name the sender gave the file.
	FileName string `json:"file_name,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
	// Size is the file size in bytes.
	Size int64 `json:"size,omitempty"`
	// Duration is the length of audio or video in seconds.
	Duration int `json:"duration,omitempty"`
	Width    int `json:"width,omitempty"`
	Height   int `json:"height,omitempty"`
	// Downloadable tells that download_media can fetch the file.
	Downloadable bool `json:"downloadable,omitempty"`
	// Spoiler: the media is hidden behind a spoiler cover.
	Spoiler bool `json:"spoiler,omitempty"`
	// SelfDestruct: the media can be viewed once or for a few seconds; if it
	// is not Downloadable any more, it has expired.
	SelfDestruct bool `json:"self_destruct,omitempty"`
	// Emoji is the emoji of a sticker or of a dice.
	Emoji string `json:"emoji,omitempty"`
	// Performer is the artist of an audio track.
	Performer string `json:"performer,omitempty"`

	// Title is the title of an audio track, link preview, venue, game,
	// invoice or to-do list.
	Title string `json:"title,omitempty"`
	// Description is the text of a link preview, game, invoice or giveaway,
	// capped in length.
	Description string `json:"description,omitempty"`
	// URL and SiteName describe a link preview.
	URL      string `json:"url,omitempty"`
	SiteName string `json:"site_name,omitempty"`

	// Value is the outcome of a dice.
	Value int `json:"value,omitempty"`

	Poll     *Poll     `json:"poll,omitempty"`
	Todo     *TodoList `json:"todo,omitempty"`
	Contact  *Contact  `json:"contact,omitempty"`
	Location *Location `json:"location,omitempty"`
}

// Poll describes a poll or a quiz.
type Poll struct {
	Question string       `json:"question"`
	Options  []PollOption `json:"options"`
	// TotalVoters is the number of users who voted.
	TotalVoters    int  `json:"total_voters"`
	Closed         bool `json:"closed,omitempty"`
	Quiz           bool `json:"quiz,omitempty"`
	MultipleChoice bool `json:"multiple_choice,omitempty"`
	// Anonymous: nobody can see who voted for what.
	Anonymous bool `json:"anonymous,omitempty"`
}

// PollOption is one answer of a poll.
type PollOption struct {
	// Index is the position of the option, from 0: what vote tools take.
	Index int    `json:"index"`
	Text  string `json:"text"`
	// Voters is the number of votes, when results are visible.
	Voters int `json:"voters,omitempty"`
	// Chosen: the account voted for this option.
	Chosen bool `json:"chosen,omitempty"`
	// Correct marks the right answer of a quiz, once it is revealed.
	Correct bool `json:"correct,omitempty"`
}

// TodoList describes a checklist.
type TodoList struct {
	Items []TodoItem `json:"items"`
}

// TodoItem is one task of a checklist.
type TodoItem struct {
	ID   int    `json:"id"`
	Text string `json:"text"`
	Done bool   `json:"done,omitempty"`
}

// Contact describes a shared contact.
type Contact struct {
	Phone     string `json:"phone,omitempty"`
	FirstName string `json:"first_name,omitempty"`
	LastName  string `json:"last_name,omitempty"`
	// UserID is the Telegram user of the contact, if it has one.
	UserID int64 `json:"user_id,omitempty"`
}

// Location describes a point on the map, a venue or a live location.
type Location struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	// Address is the address of a venue.
	Address string `json:"address,omitempty"`
	// LivePeriod is for how many seconds a live location is updated.
	LivePeriod int `json:"live_period,omitempty"`
}

// File locates the downloadable file of a message: a photo or a document
// (video, audio, voice, sticker, any file).
type File struct {
	// Location is what the download API takes.
	Location tg.InputFileLocationClass
	// Photo is true for photos; they are always JPEG.
	Photo bool
	// ID is the Telegram ID of the photo or document.
	ID int64
	// Size is the size in bytes; zero if Telegram did not tell.
	Size int64
	// MimeType is the content type declared by the sender ("image/jpeg" for
	// photos).
	MimeType string
	// Name is the file name declared by the sender; it may be empty and it
	// is not trustworthy — never use it as a path.
	Name string
	// DC is the data center that stores the file.
	DC int
}

// MessageFile returns the downloadable file of a message's media: the photo
// in its largest size, the document, or the photo or document of a link
// preview. ok is false when there is none (no media, another kind of media,
// or an expired self-destructing one).
func MessageFile(media tg.MessageMediaClass) (file *File, ok bool) {
	switch m := media.(type) {
	case *tg.MessageMediaPhoto:
		return photoFile(m.Photo)
	case *tg.MessageMediaDocument:
		return documentFile(m.Document)
	case *tg.MessageMediaWebPage:
		page, isPage := m.Webpage.(*tg.WebPage)
		if !isPage {
			return nil, false
		}
		if f, ok := documentFile(page.Document); ok {
			return f, true
		}
		return photoFile(page.Photo)
	}
	return nil, false
}

func photoFile(p tg.PhotoClass) (*File, bool) {
	photo, ok := p.(*tg.Photo)
	if !ok || photo == nil {
		return nil, false
	}
	size, ok := largestPhotoSize(photo.Sizes)
	if !ok {
		return nil, false
	}
	return &File{
		Location: &tg.InputPhotoFileLocation{
			ID:            photo.ID,
			AccessHash:    photo.AccessHash,
			FileReference: photo.FileReference,
			ThumbSize:     size.kind,
		},
		Photo:    true,
		ID:       photo.ID,
		Size:     int64(size.bytes),
		MimeType: "image/jpeg",
		DC:       photo.DCID,
	}, true
}

func documentFile(d tg.DocumentClass) (*File, bool) {
	doc, ok := d.(*tg.Document)
	if !ok || doc == nil {
		return nil, false
	}
	f := &File{
		Location: &tg.InputDocumentFileLocation{
			ID:            doc.ID,
			AccessHash:    doc.AccessHash,
			FileReference: doc.FileReference,
		},
		ID:       doc.ID,
		Size:     doc.Size,
		MimeType: doc.MimeType,
		DC:       doc.DCID,
	}
	for _, attr := range doc.Attributes {
		if name, ok := attr.(*tg.DocumentAttributeFilename); ok {
			f.Name = name.FileName
		}
	}
	return f, true
}

// photoSize is a downloadable size of a photo.
type photoSize struct {
	kind          string
	width, height int
	bytes         int
}

// largestPhotoSize picks the biggest size of a photo that can be downloaded
// as a file (not the inline previews).
func largestPhotoSize(sizes []tg.PhotoSizeClass) (best photoSize, ok bool) {
	for _, s := range sizes {
		var cur photoSize
		switch v := s.(type) {
		case *tg.PhotoSize:
			cur = photoSize{kind: v.Type, width: v.W, height: v.H, bytes: v.Size}
		case *tg.PhotoSizeProgressive:
			cur = photoSize{kind: v.Type, width: v.W, height: v.H}
			for _, n := range v.Sizes {
				cur.bytes = max(cur.bytes, n)
			}
		default:
			continue
		}
		if !ok || cur.width*cur.height > best.width*best.height {
			best, ok = cur, true
		}
	}
	return best, ok
}

// RenderMedia describes the media of a message. It returns nil when there is
// none.
func RenderMedia(media tg.MessageMediaClass) *Media {
	switch m := media.(type) {
	case nil, *tg.MessageMediaEmpty:
		return nil
	case *tg.MessageMediaPhoto:
		out := &Media{Type: "photo", Spoiler: m.Spoiler, SelfDestruct: m.TTLSeconds != 0}
		if photo, ok := m.Photo.(*tg.Photo); ok {
			if size, ok := largestPhotoSize(photo.Sizes); ok {
				out.Width, out.Height, out.Size = size.width, size.height, int64(size.bytes)
				out.MimeType = "image/jpeg"
				out.Downloadable = true
			}
		}
		return out
	case *tg.MessageMediaDocument:
		out := &Media{Type: "document", Spoiler: m.Spoiler, SelfDestruct: m.TTLSeconds != 0}
		if doc, ok := m.Document.(*tg.Document); ok {
			describeDocument(out, doc)
			out.Downloadable = true
		}
		switch {
		case m.Round:
			out.Type = "video_note"
		case m.Voice:
			out.Type = "voice"
		case m.Video && out.Type == "document":
			out.Type = "video"
		}
		return out
	case *tg.MessageMediaWebPage:
		return renderWebPage(m)
	case *tg.MessageMediaPoll:
		return &Media{Type: "poll", Poll: renderPoll(m)}
	case *tg.MessageMediaToDo:
		return renderTodo(m)
	case *tg.MessageMediaContact:
		return &Media{Type: "contact", Contact: &Contact{
			Phone: m.PhoneNumber, FirstName: m.FirstName, LastName: m.LastName, UserID: m.UserID,
		}}
	case *tg.MessageMediaGeo:
		return &Media{Type: "location", Location: renderGeo(m.Geo)}
	case *tg.MessageMediaGeoLive:
		out := &Media{Type: "live_location", Location: renderGeo(m.Geo)}
		if out.Location != nil {
			out.Location.LivePeriod = m.Period
		}
		return out
	case *tg.MessageMediaVenue:
		out := &Media{Type: "venue", Title: m.Title, Location: renderGeo(m.Geo)}
		if out.Location != nil {
			out.Location.Address = m.Address
		}
		return out
	case *tg.MessageMediaDice:
		return &Media{Type: "dice", Emoji: m.Emoticon, Value: m.Value}
	case *tg.MessageMediaGame:
		return &Media{Type: "game", Title: m.Game.Title, Description: capText(m.Game.Description)}
	case *tg.MessageMediaInvoice:
		out := &Media{Type: "invoice", Title: m.Title}
		out.Description = capText(strings.TrimSpace(fmt.Sprintf("%s %s. %s",
			formatAmount(m.TotalAmount, m.Currency), m.Currency, m.Description)))
		return out
	case *tg.MessageMediaStory:
		out := &Media{Type: "story"}
		if story, ok := m.Story.(*tg.StoryItem); ok {
			out.Description = capText(story.Caption)
		}
		return out
	case *tg.MessageMediaGiveaway:
		return &Media{Type: "giveaway", Description: capText(strings.TrimSpace(fmt.Sprintf(
			"%d winners, results on %s. %s", m.Quantity, FormatTime(m.UntilDate), m.PrizeDescription)))}
	case *tg.MessageMediaGiveawayResults:
		return &Media{Type: "giveaway_results", Description: capText(strings.TrimSpace(fmt.Sprintf(
			"%d winners. %s", m.WinnersCount, m.PrizeDescription)))}
	case *tg.MessageMediaPaidMedia:
		return &Media{Type: "paid_media", Description: fmt.Sprintf(
			"%d item(s), unlocked for %d Telegram Stars", len(m.ExtendedMedia), m.StarsAmount)}
	}
	return &Media{Type: "unsupported"}
}

// describeDocument fills the file fields of m and refines its type from the
// attributes of the document.
func describeDocument(m *Media, doc *tg.Document) {
	m.MimeType, m.Size = doc.MimeType, doc.Size
	var video, animated bool
	for _, attr := range doc.Attributes {
		switch a := attr.(type) {
		case *tg.DocumentAttributeFilename:
			m.FileName = a.FileName
		case *tg.DocumentAttributeImageSize:
			if m.Width == 0 {
				m.Width, m.Height = a.W, a.H
			}
		case *tg.DocumentAttributeVideo:
			video = true
			m.Width, m.Height = a.W, a.H
			m.Duration = int(math.Round(a.Duration))
			if a.RoundMessage {
				m.Type = "video_note"
			}
		case *tg.DocumentAttributeAudio:
			m.Duration = a.Duration
			m.Title, m.Performer = a.Title, a.Performer
			m.Type = "audio"
			if a.Voice {
				m.Type = "voice"
			}
		case *tg.DocumentAttributeSticker:
			m.Type, m.Emoji = "sticker", a.Alt
		case *tg.DocumentAttributeCustomEmoji:
			m.Type, m.Emoji = "sticker", a.Alt
		case *tg.DocumentAttributeAnimated:
			animated = true
		}
	}
	if m.Type != "document" {
		return
	}
	switch {
	case animated:
		m.Type = "animation"
	case video:
		m.Type = "video"
	}
}

func renderWebPage(m *tg.MessageMediaWebPage) *Media {
	switch page := m.Webpage.(type) {
	case *tg.WebPage:
		out := &Media{
			Type:        "webpage",
			URL:         page.URL,
			SiteName:    page.SiteName,
			Title:       page.Title,
			Description: capText(page.Description),
		}
		_, out.Downloadable = MessageFile(m)
		return out
	case *tg.WebPagePending:
		return &Media{Type: "webpage", URL: page.URL}
	}
	// An empty preview carries no information.
	return nil
}

func renderPoll(m *tg.MessageMediaPoll) *Poll {
	poll := &Poll{
		Question:       FormatText(m.Poll.Question.Text, m.Poll.Question.Entities),
		TotalVoters:    m.Results.TotalVoters,
		Closed:         m.Poll.Closed,
		Quiz:           m.Poll.Quiz,
		MultipleChoice: m.Poll.MultipleChoice,
		Anonymous:      !m.Poll.PublicVoters,
		Options:        make([]PollOption, 0, len(m.Poll.Answers)),
	}
	for i, answer := range m.Poll.Answers {
		a, ok := answer.(*tg.PollAnswer)
		if !ok {
			continue
		}
		opt := PollOption{Index: i, Text: FormatText(a.Text.Text, a.Text.Entities)}
		for _, res := range m.Results.Results {
			if string(res.Option) == string(a.Option) {
				opt.Voters, opt.Chosen, opt.Correct = res.Voters, res.Chosen, res.Correct
				break
			}
		}
		poll.Options = append(poll.Options, opt)
	}
	return poll
}

func renderTodo(m *tg.MessageMediaToDo) *Media {
	done := make(map[int]bool, len(m.Completions))
	for _, c := range m.Completions {
		done[c.ID] = true
	}
	list := &TodoList{Items: make([]TodoItem, 0, len(m.Todo.List))}
	for _, item := range m.Todo.List {
		list.Items = append(list.Items, TodoItem{
			ID:   item.ID,
			Text: FormatText(item.Title.Text, item.Title.Entities),
			Done: done[item.ID],
		})
	}
	return &Media{
		Type:  "todo_list",
		Title: FormatText(m.Todo.Title.Text, m.Todo.Title.Entities),
		Todo:  list,
	}
}

func renderGeo(g tg.GeoPointClass) *Location {
	point, ok := g.(*tg.GeoPoint)
	if !ok {
		return nil
	}
	return &Location{Latitude: point.Lat, Longitude: point.Long}
}

func capText(s string) string {
	s, _ = Truncate(s, maxPreviewText)
	return s
}

// formatAmount renders a price given in the smallest units of its currency.
// Telegram Stars ("XTR") have no fraction; other currencies are shown with
// two decimals, which is right for all but a few.
func formatAmount(amount int64, currency string) string {
	if currency == "XTR" {
		return fmt.Sprintf("%d", amount)
	}
	return fmt.Sprintf("%d.%02d", amount/100, amount%100)
}
