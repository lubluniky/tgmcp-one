package readtools_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/toolkit/toolkittest"
)

type downloadOut struct {
	Path          string `json:"path"`
	FileName      string `json:"file_name"`
	MimeType      string `json:"mime_type"`
	Size          int64  `json:"size"`
	MediaType     string `json:"media_type"`
	ImageAttached bool   `json:"image_attached"`
	Note          string `json:"note"`
}

// jpegData is a file that starts like a JPEG image.
var jpegData = append([]byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}, bytes.Repeat([]byte{0x42}, 2000)...)

// expectMessage scripts the lookup of message 5 of the supergroup, carrying
// the given media.
func expectMessage(env *toolkittest.Env, media tg.MessageMediaClass) {
	msg := text(5, superPeerID, 100, 1700000000, "")
	msg.Media = media
	env.Mock.ExpectCall(&tg.ChannelsGetMessagesRequest{
		Channel: &tg.InputChannel{ChannelID: 900, AccessHash: 1900},
		ID:      []tg.InputMessageClass{&tg.InputMessageID{ID: 5}},
	}).ThenResult(&tg.MessagesChannelMessages{Chats: allChats, Users: allUsers, Messages: []tg.MessageClass{msg}})
}

func document(name, mimeType string, size int64) *tg.MessageMediaDocument {
	doc := &tg.Document{ID: 77, AccessHash: 88, FileReference: []byte{1, 2}, MimeType: mimeType, Size: size, DCID: 2}
	if name != "" {
		doc.Attributes = []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: name}}
	}
	return &tg.MessageMediaDocument{Document: doc}
}

// expectDownload scripts the download of a document's content.
func expectDownload(t *testing.T, env *toolkittest.Env, data []byte) {
	t.Helper()
	expect(t, env.Mock, func(req *tg.UploadGetFileRequest) {
		loc, ok := req.Location.(*tg.InputDocumentFileLocation)
		if !ok || loc.ID != 77 || loc.AccessHash != 88 || !bytes.Equal(loc.FileReference, []byte{1, 2}) || loc.ThumbSize != "" {
			t.Errorf("location = %+v", req.Location)
		}
		if req.Offset != 0 || req.CDNSupported {
			t.Errorf("unexpected request: %+v", req)
		}
	}).ThenResult(&tg.UploadFile{Type: &tg.StorageFileUnknown{}, Bytes: data})
}

// requireInside fails unless path is a file directly inside dir.
func requireInside(t *testing.T, path, dir string) {
	t.Helper()
	// The fake download directory may sit behind a symlink (/tmp on macOS).
	wantDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	gotDir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		t.Fatalf("directory of %s: %v", path, err)
	}
	if gotDir != wantDir {
		t.Fatalf("file was saved to %s, outside of the download directory %s", path, dir)
	}
}

func TestDownloadPhoto(t *testing.T) {
	env := newEnv(t)
	expectMessage(env, &tg.MessageMediaPhoto{Photo: &tg.Photo{
		ID: 11, AccessHash: 22, FileReference: []byte{3}, DCID: 4,
		Sizes: []tg.PhotoSizeClass{
			&tg.PhotoSize{Type: "m", W: 320, H: 240, Size: 900},
			&tg.PhotoSize{Type: "y", W: 1280, H: 960, Size: len(jpegData)},
		},
	}})
	expect(t, env.Mock, func(req *tg.UploadGetFileRequest) {
		// The largest size of the photo is requested.
		loc, ok := req.Location.(*tg.InputPhotoFileLocation)
		if !ok || loc.ID != 11 || loc.AccessHash != 22 || loc.ThumbSize != "y" || !bytes.Equal(loc.FileReference, []byte{3}) {
			t.Errorf("location = %+v", req.Location)
		}
	}).ThenResult(&tg.UploadFile{Type: &tg.StorageFileJpeg{}, Bytes: jpegData})

	res := env.Call("download_media", map[string]any{"chat": superID, "message_id": 5})
	var out downloadOut
	res.Decode(&out)

	dir := env.Account.DownloadDir()
	requireInside(t, out.Path, dir)
	if got := filepath.Base(out.Path); got != "chatm1000000000900_msg5_photo.jpg" {
		t.Errorf("file name = %q", got)
	}
	saved, err := os.ReadFile(out.Path)
	if err != nil || !bytes.Equal(saved, jpegData) {
		t.Fatalf("saved file differs from the download (%v)", err)
	}
	if info, err := os.Stat(out.Path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("file mode = %v (%v), want 0600", info.Mode().Perm(), err)
	}
	if out.Size != int64(len(jpegData)) || out.MimeType != "image/jpeg" || out.MediaType != "photo" || !out.ImageAttached {
		t.Errorf("result = %+v", out)
	}
	// The image itself comes along, after the JSON description.
	images := res.Images()
	if len(images) != 1 || images[0].MIMEType != "image/jpeg" || !bytes.Equal(images[0].Data, jpegData) {
		t.Fatalf("attached images = %d", len(images))
	}
	if !strings.Contains(res.Text, `"path"`) {
		t.Errorf("first content block = %q, want the JSON result", res.Text)
	}
	// No partial file is left behind.
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("download directory holds %d entries, want 1", len(entries))
	}
}

func TestDownloadIsConfinedToDownloadDir(t *testing.T) {
	// The file name is chosen by whoever sent the message. Whatever it is,
	// the file lands directly in the download directory under a tame name.
	for name, want := range map[string]string{
		"../../../../etc/passwd":      "chatm1000000000900_msg5_passwd",
		"/etc/cron.d/evil":            "chatm1000000000900_msg5_evil",
		`..\..\Windows\win.ini`:       "chatm1000000000900_msg5_win.ini",
		"..":                          "chatm1000000000900_msg5_file.pdf",
		".bashrc":                     "chatm1000000000900_msg5_bashrc",
		"отчёт за март (final).pdf":   "chatm1000000000900_msg5_отчёт_за_март_final.pdf",
		"a\x00b\nc;rm -rf $HOME`.txt": "chatm1000000000900_msg5_abcrm_-rf_HOME.txt",
		"":                            "chatm1000000000900_msg5_file.pdf",
	} {
		t.Run(name, func(t *testing.T) {
			env := newEnv(t)
			data := []byte("%PDF-1.7 content")
			expectMessage(env, document(name, "application/pdf", int64(len(data))))
			expectDownload(t, env, data)

			var out downloadOut
			env.Call("download_media", map[string]any{"chat": superID, "message_id": 5}).Decode(&out)
			dir := env.Account.DownloadDir()
			requireInside(t, out.Path, dir)
			if got := filepath.Base(out.Path); got != want {
				t.Errorf("saved as %q, want %q", got, want)
			}
			if saved, err := os.ReadFile(out.Path); err != nil || !bytes.Equal(saved, data) {
				t.Errorf("saved content differs (%v)", err)
			}
			// The sender's name is reported, but only as information.
			if out.FileName != name || out.ImageAttached || out.MediaType != "document" {
				t.Errorf("result = %+v", out)
			}
			// The download directory holds exactly this file, and nothing
			// with the sender's name appeared next to the directory.
			if entries, _ := os.ReadDir(dir); len(entries) != 1 {
				t.Errorf("download directory holds %d entries, want 1", len(entries))
			}
			for _, escaped := range []string{"passwd", "evil", "win.ini", "Windows", "etc"} {
				if _, err := os.Lstat(filepath.Join(filepath.Dir(dir), escaped)); err == nil {
					t.Errorf("found %q next to the download directory", escaped)
				}
			}
		})
	}
}

func TestDownloadRejections(t *testing.T) {
	t.Run("file over the size limit is not requested", func(t *testing.T) {
		env := newEnv(t)
		expectMessage(env, document("movie.mkv", "video/x-matroska", 300<<20))
		env.Call("download_media", map[string]any{"chat": superID, "message_id": 5}).RequireError("300.0 MB", "200.0 MB")
		if entries, _ := os.ReadDir(env.Account.DownloadDir()); len(entries) != 0 {
			t.Errorf("download directory holds %d entries", len(entries))
		}
	})
	t.Run("media that is not a file", func(t *testing.T) {
		env := newEnv(t)
		expectMessage(env, &tg.MessageMediaDice{Emoticon: "🎲", Value: 3})
		env.Call("download_media", map[string]any{"chat": superID, "message_id": 5}).RequireError(`"dice"`, "downloadable")
	})
	t.Run("no media", func(t *testing.T) {
		env := newEnv(t)
		expectMessage(env, nil)
		env.Call("download_media", map[string]any{"chat": superID, "message_id": 5}).RequireError("no attachment")
	})
	t.Run("expired self-destructing photo", func(t *testing.T) {
		env := newEnv(t)
		expectMessage(env, &tg.MessageMediaPhoto{TTLSeconds: 5})
		env.Call("download_media", map[string]any{"chat": superID, "message_id": 5}).RequireError("expired")
	})
	t.Run("missing message", func(t *testing.T) {
		env := newEnv(t)
		env.Mock.ExpectCall(&tg.ChannelsGetMessagesRequest{
			Channel: &tg.InputChannel{ChannelID: 900, AccessHash: 1900},
			ID:      []tg.InputMessageClass{&tg.InputMessageID{ID: 5}},
		}).ThenResult(&tg.MessagesChannelMessages{Chats: allChats, Users: allUsers, Messages: []tg.MessageClass{&tg.MessageEmpty{ID: 5}}})
		env.Call("download_media", map[string]any{"chat": superID, "message_id": 5}).RequireError("no message 5")
	})
	t.Run("failed download leaves nothing behind", func(t *testing.T) {
		env := newEnv(t)
		expectMessage(env, document("a.bin", "application/octet-stream", 10))
		expect[*tg.UploadGetFileRequest](t, env.Mock, nil).ThenRPCErr(tgErr(400, "FILE_REFERENCE_EXPIRED"))
		env.Call("download_media", map[string]any{"chat": superID, "message_id": 5}).RequireError("FILE_REFERENCE_EXPIRED", "get_message")
		if entries, _ := os.ReadDir(env.Account.DownloadDir()); len(entries) != 0 {
			t.Errorf("download directory holds %d entries after a failed download", len(entries))
		}
	})
	t.Run("a file that only claims to be an image is not shown", func(t *testing.T) {
		env := newEnv(t)
		data := []byte("<html><script>alert(1)</script></html>")
		expectMessage(env, document("cat.png", "image/png", int64(len(data))))
		expectDownload(t, env, data)
		res := env.Call("download_media", map[string]any{"chat": superID, "message_id": 5})
		var out downloadOut
		res.Decode(&out)
		if out.ImageAttached || len(res.Images()) != 0 || !strings.Contains(out.Note, "not in an image format") {
			t.Errorf("result = %+v with %d images", out, len(res.Images()))
		}
	})
	t.Run("arguments", func(t *testing.T) {
		env := newEnv(t)
		env.Call("download_media", map[string]any{"chat": superID}).RequireError("message_id")
		// There is no way to choose where the file goes.
		env.Call("download_media", map[string]any{"chat": superID, "message_id": 5, "path": "/tmp/x"}).RequireError("path")
	})
}
