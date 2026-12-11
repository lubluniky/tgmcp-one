package writetools

import (
	"context"
	"errors"
	"io/fs"
	"mime"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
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
	// downloadsDirName is the subtree of the data directory that holds
	// downloaded media: the only part of it files may be sent from.
	downloadsDirName = "downloads"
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
			"directories the owner of tgmcp allowed; the tgmcp data directory itself is never readable. Files up to 2 GB (photos up to 10 MB). " +
			"Every call sends a new message: never repeat a call that succeeded. Returns the sent message.",
		Class:   core.ClassWrite,
		Timeout: sendFileTimeout,
	}, sendFile)
}

type sendFileIn struct {
	toolkit.AccountArg
	Chat       string `json:"chat" jsonschema:"Chat to send to: a chat ID from list_chats, an @username, a t.me link, a phone number of a contact, or \"me\" for Saved Messages."`
	Path       string `json:"path,omitempty" jsonschema:"Absolute path of a local file on the tgmcp host. Pass exactly one of path or url."`
	URL        string `json:"url,omitempty" jsonschema:"Public http or https URL of the file; Telegram downloads it. Pass exactly one of path or url."`
	Type       string `json:"type,omitempty" jsonschema:"How to send the file: \"auto\" (default: by file extension — jpg/png as photo, mp4/mov as video, mp3/m4a/flac/wav/ogg as audio, anything else as document), \"photo\", \"document\" (original file, no compression), \"video\", \"audio\" or \"voice\" (voice message, should be OGG/Opus)."`
	Caption    string `json:"caption,omitempty" jsonschema:"Caption shown under the file, at most 1024 characters after formatting."`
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
	caption, entities, err := optionalText(ctx, acc, "caption", in.Caption, in.Format, maxCaptionLength)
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

// externalMedia builds the media for a file that Telegram's servers download
// from a URL. The daemon never requests the URL itself: fetching a URL chosen
// by an MCP caller from the daemon host would be a server-side request
// forgery.
func externalMedia(raw, kind string) (tg.InputMediaClass, error) {
	if len(raw) > maxURLLength {
		return nil, toolkit.UserError("url is longer than %d characters.", maxURLLength)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, toolkit.UserError("url must be a complete http:// or https:// link to the file.")
	}
	if u.User != nil {
		return nil, toolkit.UserError("url must not contain a user name or a password.")
	}
	if kind == "" || kind == fileAuto {
		kind = kindByExtension(path.Ext(u.Path))
	}
	if kind == filePhoto {
		return &tg.InputMediaPhotoExternal{URL: raw}, nil
	}
	// Telegram decides how to show a downloaded document from its content;
	// attributes cannot be set for external media.
	return &tg.InputMediaDocumentExternal{URL: raw}, nil
}

// uploadedMedia checks that the caller may send the file, uploads it to
// Telegram and builds the media of the message.
func uploadedMedia(ctx context.Context, c *toolkit.Call, acc core.Account, file, kind string) (tg.InputMediaClass, error) {
	policy := uploadPolicy{
		local:   c.IsLocal() && os.Getenv(config.EnvStdioAnyFile) == "1",
		dataDir: c.DataDir(),
		allowed: append([]string{acc.DownloadDir()}, uploadDirsFromEnv()...),
	}
	resolved, err := policy.resolve(file)
	if err != nil {
		return nil, err
	}
	f, size, err := openRegular(resolved)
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
// a chat is an account takeover. It is refused for every caller, whatever is
// allowed, and checked by directory identity; its downloads subtree is the
// only part of it anybody may read.
type uploadPolicy struct {
	// local is true for the stdio bridge when the owner lifted its confinement
	// to the allowed directories.
	local bool
	// dataDir is the tgmcp data directory; empty disables the check.
	dataDir string
	// allowed are the directories files may be sent from.
	allowed []string
}

// resolve checks a path given by the caller and returns the real path of the
// file (symlinks resolved), or a UserError that tells what is allowed.
func (p uploadPolicy) resolve(file string) (string, error) {
	if !filepath.IsAbs(file) {
		return "", toolkit.UserError("path must be an absolute path of a file on the tgmcp host, e.g. /home/user/report.pdf.")
	}
	file = filepath.Clean(file)

	// Refuse by the path alone before looking at the file system, so that the
	// answer does not reveal which files exist outside the allowed
	// directories.
	if !p.local && !withinAny(file, p.allowed) && !withinAny(file, p.resolvedAllowed()) {
		return "", p.denied()
	}

	resolved, err := filepath.EvalSymlinks(file)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", toolkit.UserError("file not found: %s", file)
		}
		return "", toolkit.UserError("cannot access the file %s: %v", file, pathErrorReason(err))
	}

	if p.inDataDir(resolved) {
		return "", toolkit.UserError("files of the tgmcp data directory cannot be sent: it holds the Telegram sessions and settings. " +
			"Only its downloads directory is readable.")
	}
	// The symlinks are resolved now: a link inside an allowed directory that
	// points outside of it is refused here.
	if !p.local && !withinAny(resolved, p.resolvedAllowed()) {
		return "", p.denied()
	}
	return resolved, nil
}

// inDataDir reports whether a resolved file is in the protected part of the
// data directory: anywhere in it except its downloads subtree.
//
// This check fails open if it misses, so it does not trust the spelling of
// the path: a case-insensitive file system or another mount point of the same
// volume (/System/Volumes/Data on macOS) gives one directory several names
// that no symlink resolution unifies. Directories are compared by identity,
// walking up from the file.
func (p uploadPolicy) inDataDir(resolved string) bool {
	if p.dataDir == "" {
		return false
	}
	dataDir := resolveDir(p.dataDir)
	inside := within(resolved, dataDir)
	if info, err := os.Stat(dataDir); err == nil {
		inside = inside || below(resolved, info)
	}
	if !inside {
		return false
	}
	downloads, err := os.Stat(filepath.Join(dataDir, downloadsDirName))
	return err != nil || !downloads.IsDir() || !below(resolved, downloads)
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

// openRegular opens a file for upload and returns it with its size. The file
// must be a regular, non-empty file of at most maxUploadSize bytes. The type
// is checked before opening (opening a FIFO would block) and again on the
// open handle, which is what gets uploaded.
func openRegular(file string) (*os.File, int64, error) {
	before, err := os.Lstat(file)
	if err != nil {
		return nil, 0, toolkit.UserError("cannot access the file %s: %v", file, pathErrorReason(err))
	}
	if !before.Mode().IsRegular() {
		return nil, 0, notRegular(file, before)
	}
	f, err := os.Open(file)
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
