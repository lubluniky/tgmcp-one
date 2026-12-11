package readtools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

const (
	// maxDownloadBytes is the largest file download_media saves.
	maxDownloadBytes = 200 << 20
	// maxDownloadDirBytes is how much the download directory of an account may
	// hold in total. download_media is a read tool, so a read-only access
	// token can call it: without a quota it could fill the disk of the host.
	maxDownloadDirBytes = 5 << 30
	// maxInlineImage is the largest image returned inside the tool result
	// for the model to look at. Larger results are refused by many clients.
	maxInlineImage = 1 << 20
	// maxFileNameLen caps the sender-given part of a saved file's name, in
	// characters; maxFileNameBytes caps it in bytes, because that is what
	// file systems limit (255 bytes for the whole name, which also carries
	// the chat, the message ID and ".part" while downloading).
	maxFileNameLen   = 100
	maxFileNameBytes = 180
	// downloadTimeout bounds one download.
	downloadTimeout = 10 * time.Minute
)

func registerMediaTools(r *toolkit.Registry) {
	spec := readSpec("download_media", "Download media",
		`Download the file attached to a message — a photo, video, voice message, audio, sticker or any document (messages whose "media" has "downloadable": true) — and save it on the machine that runs tgmcp. Returns the path of the saved file, its MIME type and size. A photo or other image of up to 1 MB is additionally returned as an image, so you can look at it directly; for anything else, read the saved file with your own tools if you can access that machine. Files are always saved into the account's download folder under a generated name; the folder cannot be chosen. Files larger than 200 MB are refused, and the download folder holds at most 5 GB in total. Downloading the same message again overwrites the same file.`)
	spec.Timeout = downloadTimeout
	toolkit.Register(r, spec, downloadMedia)
}

type downloadMediaIn struct {
	toolkit.AccountArg
	Chat      string `json:"chat" jsonschema:"Chat that holds the message, as a string: a chat ID from another tool (e.g. '-1001234567890'), '@username', a t.me link, a contact's phone number, or 'me'."`
	MessageID int    `json:"message_id" jsonschema:"ID of the message whose attachment to download."`
}

type downloadMediaOut struct {
	// Path is the absolute path of the saved file on the tgmcp machine.
	Path string `json:"path"`
	// FileName is the name the sender gave the file, if any. It is not the
	// name of the saved file.
	FileName string `json:"file_name,omitempty"`
	// MimeType is the content type declared by the sender.
	MimeType string `json:"mime_type,omitempty"`
	// Size is the number of bytes saved.
	Size int64 `json:"size"`
	// MediaType is the kind of media, as in the "media.type" of messages.
	MediaType string `json:"media_type,omitempty"`
	// ImageAttached: the image is included in this result for viewing.
	ImageAttached bool `json:"image_attached,omitempty"`
	// Note explains why an image was not attached.
	Note string `json:"note,omitempty"`
}

// errTooLarge stops a download that exceeds maxDownloadBytes.
var errTooLarge = errors.New("file exceeds the download size limit")

// pendingDownload is a download that the quota has let through and that has
// not ended yet: room that is taken although the disk does not show it.
type pendingDownload struct {
	name string
	size int64
}

// pendingDownloads are the downloads in progress, by download directory.
// pendingMu guards them, and the reading of a directory together with them.
var (
	pendingMu        sync.Mutex
	pendingDownloads = map[string][]*pendingDownload{}
)

// reserveDownload refuses a download that would make the download directory
// hold more than limit bytes; otherwise it reserves the size of the download
// there until release is called, which must happen when the download ends,
// whether it succeeded or not.
//
// The check and the reservation are one step. Calls that start together
// would otherwise all be let through, each of them seeing a directory the
// others have not written to yet.
//
// A download in progress counts with the size Telegram announced, not with
// what it has written so far. The file that a download replaces (the same
// message downloaded before) and its unfinished copy do not count.
func reserveDownload(dir, name string, size, limit int64) (release func(), err error) {
	pendingMu.Lock()
	defer pendingMu.Unlock()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read the download directory: %w", err)
	}
	size = max(size, 0)
	replaced := map[string]bool{name: true, name + ".part": true}
	var used, reserved int64
	for _, pending := range pendingDownloads[dir] {
		replaced[pending.name], replaced[pending.name+".part"] = true, true
		reserved += pending.size
	}
	for _, entry := range entries {
		if replaced[entry.Name()] {
			continue
		}
		// Only regular files are counted: download_media creates nothing else.
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
			used += info.Size()
		}
	}
	if used+reserved+size > limit {
		holds := formatBytes(used)
		if reserved > 0 {
			holds += " and downloads in progress will add " + formatBytes(reserved)
		}
		return nil, toolkit.UserError("the download folder of this account holds %s; its limit is %s, so this file of %s was not downloaded. "+
			"Tell the user: the owner of tgmcp has to delete files from %s to free space. Do not retry.",
			holds, formatBytes(limit), formatBytes(size), dir)
	}
	pending := &pendingDownload{name: name, size: size}
	pendingDownloads[dir] = append(pendingDownloads[dir], pending)
	return func() {
		pendingMu.Lock()
		defer pendingMu.Unlock()
		left := slices.DeleteFunc(pendingDownloads[dir], func(p *pendingDownload) bool { return p == pending })
		if len(left) == 0 {
			delete(pendingDownloads, dir)
			return
		}
		pendingDownloads[dir] = left
	}, nil
}

func downloadMedia(ctx context.Context, c *toolkit.Call, in downloadMediaIn) (downloadMediaOut, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return downloadMediaOut{}, err
	}
	peer, err := c.Peer(ctx, acc, in.Chat)
	if err != nil {
		return downloadMediaOut{}, err
	}
	if in.MessageID <= 0 {
		return downloadMediaOut{}, toolkit.UserError("message_id is required: the ID of the message whose attachment to download")
	}
	page, err := fetchRawMessages(ctx, acc, peer, []int{in.MessageID})
	if err != nil {
		return downloadMediaOut{}, err
	}
	var media tg.MessageMediaClass
	found := false
	for _, m := range page.messages {
		if msg, ok := m.(*tg.Message); ok && msg.ID == in.MessageID {
			media, found = msg.Media, true
		}
	}
	chatID := int64(peer.TDLibPeerID())
	if !found {
		return downloadMediaOut{}, toolkit.UserError("there is no message %d in chat %d (wrong ID, a service message, or it was deleted): get valid IDs with get_messages", in.MessageID, chatID)
	}
	file, ok := toolkit.MessageFile(media)
	if !ok {
		kind := "no attachment"
		if described := toolkit.RenderMedia(media); described != nil {
			kind = fmt.Sprintf("media of type %q, which is not a file", described.Type)
			if described.SelfDestruct {
				kind = "self-destructing media that has expired"
			}
		}
		return downloadMediaOut{}, toolkit.UserError("message %d has %s: only messages whose \"media\" has \"downloadable\": true can be downloaded", in.MessageID, kind)
	}
	if file.Size > maxDownloadBytes {
		return downloadMediaOut{}, toolkit.UserError("the file is %s, larger than the download limit of %s; it was not downloaded", formatBytes(file.Size), formatBytes(maxDownloadBytes))
	}

	// The file goes into the account's download directory and nowhere else:
	// the name is generated, and the directory is opened as a root that the
	// operating system does not let a name escape from.
	dir := acc.DownloadDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return downloadMediaOut{}, fmt.Errorf("prepare the download directory: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return downloadMediaOut{}, fmt.Errorf("open the download directory: %w", err)
	}
	defer func() { _ = root.Close() }()

	name := savedFileName(chatID, in.MessageID, file)
	partial := name + ".part"
	release, err := reserveDownload(dir, name, file.Size, maxDownloadDirBytes)
	if err != nil {
		return downloadMediaOut{}, err
	}
	// Held until the call returns: by then the file is in the directory and
	// counted there, or the download has failed and left nothing.
	defer release()
	size, err := saveFile(root, partial, func(w io.Writer) error {
		build := downloader.NewDownloader().WithAllowCDN(false).Download(acc.API(), file.Location)
		_, err := build.WithSize(file.Size).Stream(ctx, w)
		return err
	})
	if err != nil {
		_ = root.Remove(partial)
		if errors.Is(err, errTooLarge) {
			return downloadMediaOut{}, toolkit.UserError("the file is larger than the download limit of %s; the download was aborted", formatBytes(maxDownloadBytes))
		}
		return downloadMediaOut{}, err
	}
	if err := root.Rename(partial, name); err != nil {
		_ = root.Remove(partial)
		return downloadMediaOut{}, fmt.Errorf("save the downloaded file: %w", err)
	}

	out := downloadMediaOut{
		Path:     filepath.Join(dir, name),
		FileName: file.Name,
		MimeType: file.MimeType,
		Size:     size,
	}
	if described := toolkit.RenderMedia(media); described != nil {
		out.MediaType = described.Type
	}
	if file.Photo || strings.HasPrefix(file.MimeType, "image/") {
		out.ImageAttached, out.Note = attachImage(c, root, name, size)
	}
	return out, nil
}

// saveFile writes a download into the root directory under the given name
// and returns its size. It enforces maxDownloadBytes while writing, whatever
// size Telegram announced.
func saveFile(root *os.Root, name string, download func(io.Writer) error) (int64, error) {
	f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, fmt.Errorf("create the file in the download directory: %w", err)
	}
	w := &cappedWriter{w: f, left: maxDownloadBytes}
	err = download(w)
	if closeErr := f.Close(); err == nil && closeErr != nil {
		err = fmt.Errorf("write the downloaded file: %w", closeErr)
	}
	return w.written, err
}

// cappedWriter fails with errTooLarge once more than its budget is written.
type cappedWriter struct {
	w       io.Writer
	left    int64
	written int64
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > c.left {
		return 0, errTooLarge
	}
	n, err := c.w.Write(p)
	c.left -= int64(n)
	c.written += int64(n)
	return n, err
}

// inlineImageTypes are the image formats models can look at.
var inlineImageTypes = map[string]bool{
	"image/jpeg": true, "image/png": true, "image/gif": true, "image/webp": true,
}

// attachImage adds a saved image to the result of the call, if it is small
// enough and really is an image. Otherwise it says why not.
func attachImage(c *toolkit.Call, root *os.Root, name string, size int64) (attached bool, note string) {
	if size > maxInlineImage {
		return false, fmt.Sprintf("The image is %s, too large to include here (limit %s); it is saved at the path.",
			formatBytes(size), formatBytes(maxInlineImage))
	}
	data, err := root.ReadFile(name)
	if err != nil {
		return false, "The image was saved but could not be read back to include it here."
	}
	// The declared type comes from the sender; trust the content instead.
	detected, _, _ := mime.ParseMediaType(http.DetectContentType(data))
	if !inlineImageTypes[detected] {
		return false, "The file is not in an image format that can be shown here (JPEG, PNG, GIF, WebP); it is saved at the path."
	}
	if err := c.AttachImage(detected, data); err != nil {
		return false, "The image could not be included here; it is saved at the path."
	}
	return true, ""
}

// savedFileName builds the name of a downloaded file: the chat and message
// it comes from, then a cleaned-up version of the sender's file name.
func savedFileName(chatID int64, messageID int, f *toolkit.File) string {
	chat := fmt.Sprintf("%d", chatID)
	if chatID < 0 {
		// A leading dash would make the name look like a command-line flag.
		chat = "m" + chat[1:]
	}
	return fmt.Sprintf("chat%s_msg%d_%s", chat, messageID, safeBaseName(f))
}

// safeBaseName turns the file name given by the sender — arbitrary text that
// may contain path separators, "..", control characters — into a plain file
// name. Without a usable name it makes one from the kind of file.
func safeBaseName(f *toolkit.File) string {
	// Take the last path element, whichever separator the sender used.
	name := path.Base(strings.ReplaceAll(f.Name, `\`, "/"))
	var b strings.Builder
	for _, r := range name {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), r == '.', r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('_')
		}
	}
	name = strings.TrimLeft(b.String(), ".")
	if runes := []rune(name); len(runes) > maxFileNameLen {
		// Keep the end: that is where the extension is.
		name = strings.TrimLeft(string(runes[len(runes)-maxFileNameLen:]), ".")
	}
	for len(name) > maxFileNameBytes {
		// Drop whole characters from the front until the name fits.
		_, size := utf8.DecodeRuneInString(name)
		name = strings.TrimLeft(name[size:], ".")
	}
	if name != "" {
		return name
	}
	if f.Photo {
		return "photo.jpg"
	}
	return "file" + extensionFor(f.MimeType)
}

// commonExtensions maps the content types Telegram media usually has.
var commonExtensions = map[string]string{
	"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp",
	"video/mp4": ".mp4", "video/quicktime": ".mov", "video/webm": ".webm",
	"audio/ogg": ".ogg", "audio/mpeg": ".mp3", "audio/mp4": ".m4a",
	"application/pdf": ".pdf", "application/zip": ".zip", "application/x-tgsticker": ".tgs",
	"text/plain": ".txt",
}

// extensionFor returns a file extension for a content type, "" if unknown.
func extensionFor(mimeType string) string {
	base, _, err := mime.ParseMediaType(mimeType)
	if err != nil {
		return ""
	}
	return commonExtensions[base]
}

// formatBytes renders a size for an error message.
func formatBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}
