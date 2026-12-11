package readtools_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit/toolkittest"
	readtools "github.com/lubluniky/tgmcp-one/internal/tools/read"
)

// heldDownloads is the Telegram API of an account for download_media calls
// that run at the same time, which the scripted mock cannot serve. Every
// message has a file of size bytes. A request for the content of a file is
// announced on arrived and then held until release is closed, so that a test
// can wait until every call has passed the quota check before any of them
// writes. The file of message failID cannot be fetched.
type heldDownloads struct {
	size    int
	failID  int
	arrived chan struct{}
	release chan struct{}
}

func (h *heldDownloads) Invoke(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
	var result bin.Encoder
	switch req := input.(type) {
	case *tg.ChannelsGetMessagesRequest:
		id := req.ID[0].(*tg.InputMessageID).ID
		msg := text(id, superPeerID, 100, 1700000000, "")
		msg.Media = &tg.MessageMediaDocument{Document: &tg.Document{
			ID: int64(id), AccessHash: 88, FileReference: []byte{1}, MimeType: "application/octet-stream", Size: int64(h.size), DCID: 2,
			Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: "f.bin"}},
		}}
		// The chats and users are left out: the account knows them, and the
		// shared fixtures cannot be encoded by several calls at once.
		result = &tg.MessagesChannelMessages{Messages: []tg.MessageClass{msg}}
	case *tg.UploadGetFileRequest:
		h.arrived <- struct{}{}
		select {
		case <-h.release:
		case <-ctx.Done():
			return ctx.Err()
		}
		if loc, ok := req.Location.(*tg.InputDocumentFileLocation); ok && loc.ID == int64(h.failID) {
			return tgErr(400, "FILE_REFERENCE_EXPIRED")
		}
		result = &tg.UploadFile{Type: &tg.StorageFileUnknown{}, Bytes: bytes.Repeat([]byte{0x42}, h.size)}
	default:
		return fmt.Errorf("unexpected Telegram request %T", input)
	}
	var buf bin.Buffer
	if err := result.Encode(&buf); err != nil {
		return err
	}
	return output.Decode(&buf)
}

// TestConcurrentDownloadsShareTheQuota checks the quota of the download
// directory against download_media calls that run at the same time: each of
// them passes the check before any has written, so the check has to count
// what the others are about to write.
func TestConcurrentDownloadsShareTheQuota(t *testing.T) {
	const (
		calls  = 6 // below toolkit.MaxConcurrentCalls
		fit    = 2
		size   = 1000
		failID = 99
	)
	env := newEnv(t)
	api := &heldDownloads{size: size, failID: failID, arrived: make(chan struct{}, 4*calls), release: make(chan struct{})}
	acc := env.Manager.AddAccount(core.AccountInfo{ID: "bulk", UserID: 777000002, FirstName: "Bulk"}, api)
	dir := acc.DownloadDir()
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	env.SeedAccount(acc, allUsers, allChats)

	// The directory is full except for the room of two files. The file that
	// fills it is sparse: it takes no disk space.
	filler, err := os.Create(filepath.Join(dir, "filler.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := filler.Truncate(readtools.MaxDownloadDirBytes - fit*size); err != nil {
		t.Fatal(err)
	}
	if err := filler.Close(); err != nil {
		t.Fatal(err)
	}
	download := func(messageID int) *toolkittest.Result {
		return env.Call("download_media", map[string]any{"account": "bulk", "chat": superID, "message_id": messageID})
	}

	results := make(chan *toolkittest.Result, calls)
	for i := range calls {
		go func() { results <- download(i + 1) }()
	}
	// A call either reaches the download, where it is held, or is refused.
	// Nothing is written before every call has done one of the two.
	var done []*toolkittest.Result
	for held := 0; held+len(done) < calls; {
		select {
		case <-api.arrived:
			held++
		case res := <-results:
			done = append(done, res)
		case <-time.After(30 * time.Second):
			t.Fatalf("%d calls are downloading and %d have returned, %d were started", held, len(done), calls)
		}
	}
	close(api.release)
	for len(done) < calls {
		done = append(done, <-results)
	}
	saved := 0
	for _, res := range done {
		if !res.IsError {
			saved++
			continue
		}
		res.RequireError("was not downloaded", "downloads in progress")
	}
	if saved != fit {
		t.Fatalf("%d of %d concurrent downloads were saved, the directory had room for %d", saved, calls, fit)
	}
	var used int64
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		used += info.Size()
	}
	if used > readtools.MaxDownloadDirBytes {
		t.Fatalf("the download directory holds %d bytes, over its limit of %d", used, int64(readtools.MaxDownloadDirBytes))
	}

	// A download that ended, whichever way, holds no room any more. The
	// directory is full; with one saved file removed there is room for one
	// more, which a download that failed does not use up.
	download(50).RequireError("was not downloaded")
	for _, entry := range entries {
		if entry.Name() != "filler.bin" {
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	download(failID).RequireError("FILE_REFERENCE_EXPIRED")
	download(51).RequireOK()
	download(52).RequireError("was not downloaded")
}
