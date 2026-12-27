package writetools

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// Limits of send_file.
const (
	// maxUploadSize is the largest file Telegram accepts from a non-Premium
	// account: 4000 parts of 512 KB, a little less than 2 GiB. A bigger file
	// would be refused only after it was uploaded.
	maxUploadSize = 4000 * 512 << 10
	// sendFileTimeout bounds one call of send_file: the upload of a large
	// file takes far longer than the default timeout of a tool.
	sendFileTimeout = 30 * time.Minute
	// maxPhotoSize is the largest file Telegram accepts as a photo.
	maxPhotoSize = 10 << 20
	// maxURLLength bounds the url argument.
	maxURLLength = 2048
	// minAlbumFiles and maxAlbumFiles bound the files of one send_album call
	// (Telegram's media group limits).
	minAlbumFiles = 2
	maxAlbumFiles = 10
)

// Values of the "type" argument of send_file.
const (
	fileAuto     = "auto"
	filePhoto    = "photo"
	fileDocument = "document"
	fileVideo    = "video"
	fileAudio    = "audio"
	fileVoice    = "voice"
)

func registerFileTools(r *toolkit.Registry) {
	toolkit.Register(r, toolkit.Spec{
		Name:  "send_file",
		Title: "Send file",
		Description: "Send a photo, a document, a video, an audio file or a voice message to a chat, with an optional caption. " +
			"The file is given either as \"path\" — a file on the machine where tgmcp runs (for example one saved by download_media) — " +
			"or as \"url\" — a public http(s) link that Telegram's servers fetch themselves (tgmcp does not download it; " +
			"Telegram accepts about 5 MB for photos and 20 MB for other files this way). Pass exactly one of them. " +
			"Local files can only be sent from the account's download directory (where download_media saves) and from the " +
			"directories the owner of tgmcp allowed; the rest of the tgmcp data directory is never readable, the downloads of " +
			"another account included. Files up to 2 GB (photos up to 10 MB). " +
			"To send 2 to 10 files together as one album (media group), use send_album. " +
			"Every call sends a new message: never repeat a call that succeeded. Returns the sent message.",
		Class:   core.ClassWrite,
		Timeout: sendFileTimeout,
	}, sendFile)

	toolkit.Register(r, toolkit.Spec{
		Name:  "send_album",
		Title: "Send album",
		Description: "Send 2 to 10 files together as one Telegram album (media group), with an optional caption shown below the album. " +
			"Each entry in \"files\" is given either as \"path\" (a local file on the tgmcp host) or as \"url\" (a public http/https link fetched by Telegram). " +
			"Telegram allows mixing photos and videos in one album, or grouping only documents, or grouping only audio files; voice messages cannot be sent in an album. " +
			"Local files obey the same directory rules as send_file: only the account's download directory and directories allowed by the owner are readable, never the rest of the tgmcp data directory. " +
			"Every call sends a new album: never repeat a call that succeeded. Returns the sent messages.",
		Class:   core.ClassWrite,
		Timeout: sendFileTimeout,
	}, sendAlbum)
}

type sendFileIn struct {
	toolkit.AccountArg
	Chat       string `json:"chat" jsonschema:"Chat to send to: a chat ID from list_chats, an @username, a t.me link, a phone number of a contact, or \"me\" for Saved Messages."`
	Path       string `json:"path,omitempty" jsonschema:"Absolute path of a local file on the tgmcp host. Pass exactly one of path or url."`
	URL        string `json:"url,omitempty" jsonschema:"Public http or https URL of the file; Telegram downloads it. Pass exactly one of path or url."`
	Type       string `json:"type,omitempty" jsonschema:"How to send the file: \"auto\" (default: by file extension — jpg/png as photo, mp4/mov as video, mp3/m4a/flac/wav/ogg as audio, anything else as document), \"photo\", \"document\" (original file, no compression), \"video\", \"audio\" or \"voice\" (voice message, should be OGG/Opus)."`
	Caption    string `json:"caption,omitempty" jsonschema:"Caption shown under the file, at most 1024 characters after formatting (up to 4096 for Telegram Premium accounts)."`
	Format     string `json:"format,omitempty" jsonschema:"How to interpret the caption, as the text in send_message: \"markdown\" (default; lists and headings stay as typed, indentation included), \"html\" or \"plain\" (no formatting). A tab becomes four spaces in every format."`
	ReplyTo    int    `json:"reply_to,omitempty" jsonschema:"ID of a message of this chat to reply to."`
	TopicID    int    `json:"topic_id,omitempty" jsonschema:"ID of the forum topic (or of the comment thread) to post in."`
	Silent     bool   `json:"silent,omitempty" jsonschema:"Send without a notification sound for the recipients."`
	ScheduleAt string `json:"schedule_at,omitempty" jsonschema:"Send later, at this time in RFC 3339 format (a time without a zone is UTC). Omit to send now."`
}

func sendFile(ctx context.Context, c *toolkit.Call, in sendFileIn) (messageResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return messageResult{}, err
	}
	if (in.Path == "") == (in.URL == "") {
		return messageResult{}, toolkit.UserError("pass exactly one of path (a local file) or url (a public http/https link).")
	}
	switch in.Type {
	case "", fileAuto, filePhoto, fileDocument, fileVideo, fileAudio, fileVoice:
	default:
		return messageResult{}, toolkit.UserError("type must be \"auto\", \"photo\", \"document\", \"video\", \"audio\" or \"voice\", not %q.", in.Type)
	}
	caption, entities, err := optionalText(ctx, acc, "caption", in.Caption, in.Format, captionLimit(acc))
	if err != nil {
		return messageResult{}, err
	}
	reply, err := replyTo(in.ReplyTo, in.TopicID)
	if err != nil {
		return messageResult{}, err
	}
	schedule, err := scheduleDate(in.ScheduleAt)
	if err != nil {
		return messageResult{}, err
	}

	var media tg.InputMediaClass
	if in.URL != "" {
		media, err = externalMedia(in.URL, in.Type)
	} else {
		media, err = uploadedMedia(ctx, c, acc, in.Path, in.Type)
	}
	if err != nil {
		return messageResult{}, err
	}

	id, err := randomID()
	if err != nil {
		return messageResult{}, err
	}
	upd, err := acc.API().MessagesSendMedia(ctx, &tg.MessagesSendMediaRequest{
		Peer:         peer.InputPeer(),
		Media:        media,
		Message:      caption,
		Entities:     entities,
		RandomID:     id,
		ReplyTo:      reply,
		Silent:       in.Silent,
		ScheduleDate: schedule,
	})
	if err != nil {
		return messageResult{}, unconfirmed(err)
	}
	return messageResult{
		Message:   renderSent(ctx, acc, peer, upd, caption, entities, in.ReplyTo),
		Scheduled: wasScheduled(schedule, upd),
	}, nil
}

type albumFileIn struct {
	Path string `json:"path,omitempty" jsonschema:"Absolute path of a local file on the tgmcp host. Pass exactly one of path or url."`
	URL  string `json:"url,omitempty" jsonschema:"Public http or https URL of the file; Telegram downloads it. Pass exactly one of path or url."`
	Type string `json:"type,omitempty" jsonschema:"How to send this file: \"auto\" (default: by file extension), \"photo\", \"document\", \"video\" or \"audio\". Voice messages are not allowed in an album."`
}

type sendAlbumIn struct {
	toolkit.AccountArg
	Chat       string        `json:"chat" jsonschema:"Chat to send to: a chat ID from list_chats, an @username, a t.me link, a phone number of a contact, or \"me\" for Saved Messages."`
	Files      []albumFileIn `json:"files" jsonschema:"Files to send as one album (media group), 2 to 10 items, in the order they should appear."`
	Caption    string        `json:"caption,omitempty" jsonschema:"Caption shown below the album, at most 1024 characters after formatting (up to 4096 for Telegram Premium accounts)."`
	Format     string        `json:"format,omitempty" jsonschema:"How to interpret the caption, as in send_message: \"markdown\" (default; lists and headings stay as typed, indentation included), \"html\" or \"plain\" (no formatting). A tab becomes four spaces in every format."`
	ReplyTo    int           `json:"reply_to,omitempty" jsonschema:"ID of a message of this chat to reply to."`
	TopicID    int           `json:"topic_id,omitempty" jsonschema:"ID of the forum topic (or of the comment thread) to post in."`
	Silent     bool          `json:"silent,omitempty" jsonschema:"Send without a notification sound for the recipients."`
	ScheduleAt string        `json:"schedule_at,omitempty" jsonschema:"Send later, at this time in RFC 3339 format (a time without a zone is UTC). Omit to send now."`
}

func sendAlbum(ctx context.Context, c *toolkit.Call, in sendAlbumIn) (messagesResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return messagesResult{}, err
	}
	if len(in.Files) < minAlbumFiles {
		return messagesResult{}, toolkit.UserError("files needs at least %d items to send an album: use send_file to send a single file.", minAlbumFiles)
	}
	if len(in.Files) > maxAlbumFiles {
		return messagesResult{}, toolkit.UserError("files has %d items, Telegram allows at most %d files in one album: split the album.", len(in.Files), maxAlbumFiles)
	}
	caption, entities, err := optionalText(ctx, acc, "caption", in.Caption, in.Format, captionLimit(acc))
	if err != nil {
		return messagesResult{}, err
	}
	reply, err := replyTo(in.ReplyTo, in.TopicID)
	if err != nil {
		return messagesResult{}, err
	}
	schedule, err := scheduleDate(in.ScheduleAt)
	if err != nil {
		return messagesResult{}, err
	}

	// Validate every item before uploading anything to Telegram so a bad
	// path, forbidden file or incompatible mix fails fast with zero uploads.
	policy := uploadPolicyFor(c, acc)
	var group string
	external := make([]tg.InputMediaClass, len(in.Files))
	for i, item := range in.Files {
		if (item.Path == "") == (item.URL == "") {
			return messagesResult{}, toolkit.UserError("files[%d]: pass exactly one of path (a local file) or url (a public http/https link).", i)
		}
		switch item.Type {
		case "", fileAuto, filePhoto, fileDocument, fileVideo, fileAudio:
		case fileVoice:
			return messagesResult{}, toolkit.UserError("files[%d]: voice messages cannot be sent in an album; use send_file instead.", i)
		default:
			return messagesResult{}, toolkit.UserError("files[%d]: type must be \"auto\", \"photo\", \"document\", \"video\" or \"audio\", not %q.", i, item.Type)
		}

		var resolvedKind string
		if item.URL != "" {
			media, kind, err := externalMediaWithKind(item.URL, item.Type)
			if err != nil {
				return messagesResult{}, err
			}
			external[i] = media
			resolvedKind = kind
		} else {
			resolved, err := policy.resolve(item.Path)
			if err != nil {
				return messagesResult{}, err
			}
			name := sentFileName(filepath.Base(resolved))
			resolvedKind = item.Type
			if resolvedKind == "" || resolvedKind == fileAuto {
				resolvedKind = kindByExtension(filepath.Ext(name))
			}
			// uploadedMedia opens and checks the file again. Here it is only
			// about not uploading the files before one that cannot be sent.
			f, size, err := policy.open(resolved)
			if err != nil {
				return messagesResult{}, err
			}
			_ = f.Close()
			if resolvedKind == filePhoto && size > maxPhotoSize {
				return messagesResult{}, toolkit.UserError("files[%d]: the file is %d MB, Telegram accepts photos up to %d MB: "+
					"send the files with type \"document\".", i, size>>20, maxPhotoSize>>20)
			}
		}

		itemGroup := albumGroup(resolvedKind)
		if group == "" {
			group = itemGroup
		} else if itemGroup != group {
			return messagesResult{}, toolkit.UserError("files[%d] (%s) cannot be mixed with %s items in the same album: "+
				"Telegram allows photos with videos, documents only with documents, and audio only with audio. "+
				"Pass type \"document\" on every item to send mixed files together.", i, resolvedKind, group)
		}
	}

	inputPeer := peer.InputPeer()
	multi := make([]tg.InputSingleMedia, len(in.Files))
	for i, item := range in.Files {
		rawMedia := external[i]
		if rawMedia == nil {
			rawMedia, err = uploadedMedia(ctx, c, acc, item.Path, item.Type)
			if err != nil {
				return messagesResult{}, err
			}
		}
		prepared, err := uploadAlbumMedia(ctx, acc, inputPeer, rawMedia)
		if err != nil {
			return messagesResult{}, err
		}
		id, err := randomID()
		if err != nil {
			return messagesResult{}, err
		}
		single := tg.InputSingleMedia{
			Media:    prepared,
			RandomID: id,
		}
		if i == 0 {
			single.Message = caption
			single.Entities = entities
		}
		multi[i] = single
	}

	upd, err := acc.API().MessagesSendMultiMedia(ctx, &tg.MessagesSendMultiMediaRequest{
		Peer:         inputPeer,
		MultiMedia:   multi,
		ReplyTo:      reply,
		Silent:       in.Silent,
		ScheduleDate: schedule,
	})
	if err != nil {
		return messagesResult{}, unconfirmed(err)
	}
	msgs := toolkit.SentMessages(ctx, acc, upd)
	if msgs == nil {
		msgs = []*toolkit.Message{}
	}
	return messagesResult{
		Messages:  msgs,
		Scheduled: wasScheduled(schedule, upd),
	}, nil
}

// albumGroup classifies a resolved file kind into Telegram's compatible album
// buckets: photos and videos may share an album; documents and audio each form
// their own kind of album.
func albumGroup(kind string) string {
	switch kind {
	case filePhoto, fileVideo:
		return "photo/video"
	case fileAudio:
		return "audio"
	default:
		return "document"
	}
}

// uploadAlbumMedia asks Telegram to turn an uploaded or external InputMedia
// into a server-side photo/document handle, which messages.sendMultiMedia
// requires for each album entry. messages.uploadMedia does not post a message.
func uploadAlbumMedia(ctx context.Context, acc core.Account, peer tg.InputPeerClass, raw tg.InputMediaClass) (tg.InputMediaClass, error) {
	res, err := acc.API().MessagesUploadMedia(ctx, &tg.MessagesUploadMediaRequest{
		Peer:  peer,
		Media: raw,
	})
	if err != nil {
		return nil, err
	}
	switch m := res.(type) {
	case *tg.MessageMediaPhoto:
		if p, ok := m.Photo.AsNotEmpty(); ok {
			return &tg.InputMediaPhoto{ID: p.AsInput()}, nil
		}
		return nil, fmt.Errorf("telegram returned an empty photo for album item")
	case *tg.MessageMediaDocument:
		if d, ok := m.Document.AsNotEmpty(); ok {
			return &tg.InputMediaDocument{ID: d.AsInput()}, nil
		}
		return nil, fmt.Errorf("telegram returned an empty document for album item")
	default:
		return nil, fmt.Errorf("unexpected media %T returned by messages.uploadMedia", res)
	}
}

// externalMedia builds the media for a file that Telegram's servers download
// from a URL. The daemon never requests the URL itself: fetching a URL chosen
// by an MCP caller from the daemon host would be a server-side request
// forgery.
func externalMedia(raw, kind string) (tg.InputMediaClass, error) {
	media, _, err := externalMediaWithKind(raw, kind)
	return media, err
}

func externalMediaWithKind(raw, kind string) (tg.InputMediaClass, string, error) {
	if len(raw) > maxURLLength {
		return nil, "", toolkit.UserError("url is longer than %d characters.", maxURLLength)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, "", toolkit.UserError("url must be a complete http:// or https:// link to the file.")
	}
	if u.User != nil {
		return nil, "", toolkit.UserError("url must not contain a user name or a password.")
	}
	if kind == "" || kind == fileAuto {
		kind = kindByExtension(path.Ext(u.Path))
	}
	if kind == filePhoto {
		return &tg.InputMediaPhotoExternal{URL: raw}, filePhoto, nil
	}
	// Telegram decides how to show a downloaded document from its content;
	// attributes cannot be set for external media.
	return &tg.InputMediaDocumentExternal{URL: raw}, kind, nil
}

func uploadPolicyFor(c *toolkit.Call, acc core.Account) uploadPolicy {
	downloads := acc.DownloadDir()
	return uploadPolicy{
		local:       c.IsLocal() && os.Getenv(config.EnvStdioAnyFile) == "1",
		dataDir:     c.DataDir(),
		downloadDir: downloads,
		allowed:     append([]string{downloads}, uploadDirsFromEnv()...),
	}
}

// uploadedMedia checks that the caller may send the file, uploads it to
// Telegram and builds the media of the message.
func uploadedMedia(ctx context.Context, c *toolkit.Call, acc core.Account, file, kind string) (tg.InputMediaClass, error) {
	policy := uploadPolicyFor(c, acc)
	resolved, err := policy.resolve(file)
	if err != nil {
		return nil, err
	}
	if uploadChecked != nil {
		uploadChecked(resolved)
	}
	f, size, err := policy.open(resolved)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	name := sentFileName(filepath.Base(resolved))
	if kind == "" || kind == fileAuto {
		kind = kindByExtension(filepath.Ext(name))
	}
	if kind == filePhoto && size > maxPhotoSize {
		return nil, toolkit.UserError("the file is %d MB, Telegram accepts photos up to %d MB: send it with type \"document\".",
			size>>20, maxPhotoSize>>20)
	}

	// Only the base name is sent to Telegram, never the local path.
	input, err := uploader.NewUploader(acc.API()).Upload(ctx, uploader.NewUpload(name, f, size))
	if err != nil {
		return nil, err
	}
	if kind == filePhoto {
		return &tg.InputMediaUploadedPhoto{File: input}, nil
	}
	doc := &tg.InputMediaUploadedDocument{
		File:       input,
		MimeType:   mimeType(name, kind),
		Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: name}},
	}
	switch kind {
	case fileDocument:
		doc.ForceFile = true
	case fileVideo:
		doc.Attributes = append(doc.Attributes, &tg.DocumentAttributeVideo{SupportsStreaming: true})
	case fileAudio:
		doc.Attributes = append(doc.Attributes, &tg.DocumentAttributeAudio{})
	case fileVoice:
		doc.Attributes = append(doc.Attributes, &tg.DocumentAttributeAudio{Voice: true})
	}
	return doc, nil
}

// kindByExtension chooses how to send a file from its extension.
func kindByExtension(ext string) string {
	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg", ".png":
		return filePhoto
	case ".mp4", ".mov", ".m4v":
		return fileVideo
	case ".mp3", ".m4a", ".flac", ".wav", ".ogg", ".oga", ".opus":
		return fileAudio
	}
	return fileDocument
}

// mimeType returns the MIME type to declare for an uploaded document.
func mimeType(name, kind string) string {
	if kind == fileVoice {
		return message.DefaultVoiceMIME
	}
	if t := mime.TypeByExtension(strings.ToLower(filepath.Ext(name))); t != "" {
		if base, _, err := mime.ParseMediaType(t); err == nil {
			return base
		}
	}
	switch kind {
	case fileVideo:
		return message.DefaultVideoMIME
	case fileAudio:
		return message.DefaultAudioMIME
	}
	return "application/octet-stream"
}

// uploadDirsFromEnv returns the directories listed in TGMCP_UPLOAD_DIRS.
// Empty and relative entries are ignored: a relative entry would depend on the
// working directory of the daemon.
func uploadDirsFromEnv() []string {
	var dirs []string
	for _, dir := range filepath.SplitList(os.Getenv(config.EnvUploadDirs)) {
		if dir != "" && filepath.IsAbs(dir) {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// uploadPolicy decides which local files a caller may send.
//
// Every caller is confined to the allowed directories: the download directory
// of the account and the directories of TGMCP_UPLOAD_DIRS. The model that
// calls the tool also reads messages written by strangers, so a message could
// talk it into sending a private file of the owner: the stdio bridge is
// confined too, although it runs as the owner of the machine. The owner can
// lift that for the stdio bridge with TGMCP_STDIO_ANY_FILE=1.
//
// The tgmcp data directory holds the Telegram sessions: a session file sent to
// a chat is an account takeover. It also holds what every account downloaded,
// and an access token limited to one account must not read the downloads of
// another. So the only part of the data directory anybody may send from is the
// download directory of the account the call acts on. The rest is refused for
// every caller, whatever is allowed: a directory of TGMCP_UPLOAD_DIRS that
// contains the data directory does not open it, and neither does
// TGMCP_STDIO_ANY_FILE=1. It is checked by directory identity.
//
// resolve applies these rules to the path the caller gave, open to the file
// that is read in the end.
type uploadPolicy struct {
	// local is true for the stdio bridge when the owner lifted its confinement
	// to the allowed directories.
	local bool
	// dataDir is the tgmcp data directory; empty disables the check.
	dataDir string
	// downloadDir is the download directory of the account the call acts on:
	// the part of the data directory that is not protected.
	downloadDir string
	// allowed are the directories files may be sent from; downloadDir is one
	// of them.
	allowed []string
}

// uploadChecked is called in tests between the check of a path and the open
// of the file: the moment at which another user of the machine could change
// what the path leads to. It is nil outside of tests.
var uploadChecked func(resolved string)

// resolve checks a path given by the caller and returns the real path of the
// file (symlinks resolved), or a UserError that tells what is allowed.
func (p uploadPolicy) resolve(file string) (string, error) {
	if !filepath.IsAbs(file) {
		return "", toolkit.UserError("path must be an absolute path of a file on the tgmcp host, e.g. /home/user/report.pdf.")
	}
	file = filepath.Clean(file)

	// Refuse by the path alone before looking at the file, so that the answer
	// does not reveal which files exist outside the allowed directories or in
	// the data directory, where the names of the files of another account say
	// which chats it downloaded from.
	if !p.local && !withinAny(file, p.allowed) && !withinAny(file, p.resolvedAllowed()) {
		return "", p.denied()
	}
	if p.inDataDir(file) {
		return "", p.protected()
	}

	resolved, err := filepath.EvalSymlinks(file)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", toolkit.UserError("file not found: %s", file)
		}
		return "", toolkit.UserError("cannot access the file %s: %v", file, pathErrorReason(err))
	}

	// The symlinks are resolved now: a link that points into the data
	// directory, or from an allowed directory out of it, is refused here.
	if p.inDataDir(resolved) {
		return "", p.protected()
	}
	if !p.local && !withinAny(resolved, p.resolvedAllowed()) {
		return "", p.denied()
	}
	return resolved, nil
}

// inDataDir reports whether a file is in the protected part of the data
// directory: anywhere in it except the download directory of the account. The
// file does not have to exist.
//
// This check fails open if it misses, so it does not trust the spelling of
// the path: a case-insensitive file system or another mount point of the same
// volume (/System/Volumes/Data on macOS) gives one directory several names
// that no symlink resolution unifies. Directories are compared by identity,
// walking up from the file.
func (p uploadPolicy) inDataDir(file string) bool {
	if p.dataDir == "" {
		return false
	}
	dataDir := resolveDir(p.dataDir)
	inside := within(file, dataDir)
	if info, err := os.Stat(dataDir); err == nil {
		inside = inside || below(file, info)
	}
	if !inside {
		return false
	}
	own, ok := p.ownDownloads(dataDir)
	return !ok || !below(file, own)
}

// ownDownloads returns the identity of the download directory of the account,
// the one part of the data directory files may be sent from. It reports false
// if there is none to exempt: a download directory that is the data directory
// itself, or contains it, would exempt all of it. dataDir is the data
// directory with its symlinks resolved.
func (p uploadPolicy) ownDownloads(dataDir string) (fs.FileInfo, bool) {
	if p.downloadDir == "" {
		return nil, false
	}
	own, err := os.Stat(p.downloadDir)
	if err != nil || !own.IsDir() || below(dataDir, own) {
		return nil, false
	}
	return own, true
}

// dataDirHolds reports whether dir, an open directory, is one of the
// directories of the protected part of the data directory.
//
// An open directory cannot be asked where it is. It is compared by identity
// with every directory of the data directory instead, found by walking it by
// name: nobody but the owner can write to the data directory, so this walk
// cannot be sent elsewhere.
func (p uploadPolicy) dataDirHolds(dir fs.FileInfo) (bool, error) {
	if p.dataDir == "" {
		return false, nil
	}
	dataDir := resolveDir(p.dataDir)
	own, exempt := p.ownDownloads(dataDir)
	if exempt && os.SameFile(dir, own) {
		// The usual case, a file saved by download_media: no need to walk.
		return false, nil
	}
	held := false
	err := filepath.WalkDir(dataDir, func(_ string, entry fs.DirEntry, err error) error {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// Removed since it was listed (or there is no data directory).
			return nil
		case err != nil:
			return err
		case !entry.IsDir():
			return nil
		}
		info, err := entry.Info()
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return err
		case exempt && os.SameFile(info, own):
			return fs.SkipDir
		case os.SameFile(info, dir):
			held = true
			return fs.SkipAll
		}
		return nil
	})
	return held, err
}

// below reports whether file is the directory dir or is located under it,
// comparing each parent directory of file with dir by identity (device and
// inode), not by name.
func below(file string, dir fs.FileInfo) bool {
	for current := file; ; {
		if info, err := os.Stat(current); err == nil && os.SameFile(info, dir) {
			return true
		}
		parent := filepath.Dir(current)
		if parent == current {
			return false
		}
		current = parent
	}
}

// protected is the error for a file of the protected part of the data
// directory.
func (p uploadPolicy) protected() error {
	return toolkit.UserError("files of the tgmcp data directory cannot be sent: it holds the Telegram sessions and settings. "+
		"The only part of it that files can be sent from is the download directory of the account this call uses (%s); "+
		"what another account downloaded is not readable either. Do not try other paths: tell the user what is needed.",
		p.downloadDir)
}

// denied is the error for a file outside the allowed directories.
func (p uploadPolicy) denied() error {
	return toolkit.UserError("files can only be sent from these directories: %s. "+
		"A file of a message can be saved there with download_media first; a public file can be sent with the url argument. "+
		"To send other local files, the owner of tgmcp must add their directory to %s. "+
		"Do not try other paths: tell the user what is needed.",
		strings.Join(p.allowed, ", "), config.EnvUploadDirs)
}

// resolvedAllowed returns the allowed directories with symlinks resolved;
// directories that do not exist are dropped.
func (p uploadPolicy) resolvedAllowed() []string {
	out := make([]string, 0, len(p.allowed))
	for _, dir := range p.allowed {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			out = append(out, resolved)
		}
	}
	return out
}

// resolveDir resolves the symlinks of a directory path, keeping the cleaned
// path if it cannot be resolved.
func resolveDir(dir string) string {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved
	}
	return filepath.Clean(dir)
}

// within reports whether file is dir itself or inside it. Both must be clean
// absolute paths.
func within(file, dir string) bool {
	rel, err := filepath.Rel(dir, file)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func withinAny(file string, dirs []string) bool {
	for _, dir := range dirs {
		if within(file, dir) {
			return true
		}
	}
	return false
}

// pathErrorReason strips the path from a file system error: the caller knows
// it already.
func pathErrorReason(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// open opens the file at a path that resolve approved and returns it with its
// size; openRegular says what the file must be.
//
// A path that was checked and the same path opened later are two walks
// through the file system. Somebody who can write to a directory on the way
// (another user of the machine, in a shared upload directory) can put a
// symbolic link in its place in between, and the second walk ends at a file
// the check never saw. Resolving the path once more after the open and
// comparing does not close that: it is one more walk that can be led astray.
//
// So the file is not opened by its full name. Its directory is opened first
// and the file is opened inside that handle, which no rename can redirect.
// The rules are then proved for the handle:
//
//   - Inside an allowed directory: the directory is reached through an
//     os.Root of the allowed directory, which the operating system does not
//     let a name leave, whatever links appear on the way.
//   - Outside the protected part of the data directory: os.Root cannot show
//     that. A link to a session file stays inside an allowed directory that
//     contains the data directory, and with TGMCP_STDIO_ANY_FILE=1 there is
//     no allowed directory at all. The open directory is compared with the
//     directories of the data directory instead, see dataDirHolds.
func (p uploadPolicy) open(resolved string) (*os.File, int64, error) {
	root, name, err := p.openRoot(resolved)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = root.Close() }()
	dir := root
	if sub := filepath.Dir(name); sub != "." {
		if dir, err = root.OpenRoot(sub); err != nil {
			return nil, 0, toolkit.UserError("cannot open the file %s inside the allowed directory %s: %v",
				resolved, root.Name(), pathErrorReason(err))
		}
		defer func() { _ = dir.Close() }()
	}
	info, err := dir.Stat(".")
	if err != nil {
		return nil, 0, toolkit.UserError("cannot open the file %s: %v", resolved, pathErrorReason(err))
	}
	held, err := p.dataDirHolds(info)
	if err != nil {
		return nil, 0, fmt.Errorf("compare the directory of the file with the data directory: %w", err)
	}
	if held {
		return nil, 0, p.protected()
	}
	return openRegular(dir, filepath.Base(name), resolved)
}

// openRoot opens the directory the walk to an approved file starts from, and
// returns it with the name of the file in it: the allowed directory that
// holds the file, or, for a caller that is not confined to the allowed
// directories, the directory of the file.
func (p uploadPolicy) openRoot(resolved string) (*os.Root, string, error) {
	start, name := filepath.Dir(resolved), filepath.Base(resolved)
	if start == resolved {
		// The root of a file system is its own directory.
		name = "."
	}
	if !p.local {
		dirs := p.resolvedAllowed()
		i := slices.IndexFunc(dirs, func(dir string) bool { return within(resolved, dir) })
		if i < 0 {
			return nil, "", p.denied()
		}
		// within has shown that this relative path exists and stays inside.
		start = dirs[i]
		name, _ = filepath.Rel(start, resolved)
	}
	root, err := os.OpenRoot(start)
	if err != nil {
		return nil, "", toolkit.UserError("cannot open the file %s: %v", resolved, pathErrorReason(err))
	}
	return root, name, nil
}

// openRegular opens the file name of an open directory for upload and returns
// it with its size; file is its path, for error messages. It must be a
// regular, non-empty file of at most maxUploadSize bytes. The type is checked
// before opening (opening a FIFO would block) and again on the open handle,
// which is what gets uploaded: it must be the file that was checked, not the
// target of a link put in its place since.
func openRegular(dir *os.Root, name, file string) (*os.File, int64, error) {
	before, err := dir.Lstat(name)
	if err != nil {
		return nil, 0, toolkit.UserError("cannot access the file %s: %v", file, pathErrorReason(err))
	}
	if !before.Mode().IsRegular() {
		return nil, 0, notRegular(file, before)
	}
	f, err := dir.Open(name)
	if err != nil {
		return nil, 0, toolkit.UserError("cannot open the file %s: %v", file, pathErrorReason(err))
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, toolkit.UserError("cannot access the file %s: %v", file, pathErrorReason(err))
	}
	switch {
	case !info.Mode().IsRegular() || !os.SameFile(before, info):
		f.Close()
		return nil, 0, notRegular(file, info)
	case info.Size() == 0:
		f.Close()
		return nil, 0, toolkit.UserError("the file %s is empty: Telegram does not accept empty files.", file)
	case info.Size() > maxUploadSize:
		f.Close()
		return nil, 0, toolkit.UserError("the file %s is %d MB, the limit is %d MB.", file, info.Size()>>20, int64(maxUploadSize)>>20)
	}
	return f, info.Size(), nil
}

func notRegular(file string, info fs.FileInfo) error {
	if info.IsDir() {
		return toolkit.UserError("%s is a directory: pass the path of a file.", file)
	}
	return toolkit.UserError("%s is not a regular file and cannot be sent.", file)
}

// downloadPrefix is what download_media puts before the name of a file it
// saves: the chat and the message the file comes from.
var downloadPrefix = regexp.MustCompile(`^chatm?[0-9]+_msg[0-9]+_`)

// sentFileName is the name a local file is sent under. A file saved by
// download_media loses the prefix that names its origin: the recipient would
// otherwise see the ID of the chat it was taken from, as in
// "chatm100…_msg42_report.pdf".
func sentFileName(base string) string {
	if rest := downloadPrefix.ReplaceAllString(base, ""); rest != "" {
		return rest
	}
	return base
}
