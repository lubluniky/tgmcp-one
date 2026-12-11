package writetools

import (
	"path/filepath"
	"testing"

	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/toolkit/toolkittest"
)

// TestSendFileConfinesTheStdioBridgeByDefault checks the default policy: the
// model that drives the stdio bridge also reads messages written by strangers,
// so without the owner's opt-in it may send files only from the download
// directory and the allowed directories, like a remote access token.
func TestSendFileConfinesTheStdioBridgeByDefault(t *testing.T) {
	local := toolkittest.LocalPrincipal()
	send := func(e *env, path string) *toolkittest.Result {
		return e.CallAs(local, "send_file", map[string]any{"chat": userRef, "path": path})
	}
	expectUpload := func(e *env) {
		expect(e, &tg.BoolTrue{}, func(*tg.UploadSaveFilePartRequest) {})
		expect(e, sent(1, &tg.PeerUser{UserID: userID}, ""), func(*tg.MessagesSendMediaRequest) {})
	}

	t.Run("a private file of the owner is refused", func(t *testing.T) {
		e := newEnv(t)
		t.Setenv(config.EnvStdioAnyFile, "")
		private := writeFile(t, t.TempDir(), "id_rsa", "private key")
		// No request is expected: a refusal must not reach Telegram.
		send(e, private).RequireError("files can only be sent from these directories")
	})

	t.Run("any value but 1 keeps the confinement", func(t *testing.T) {
		e := newEnv(t)
		t.Setenv(config.EnvStdioAnyFile, "true")
		send(e, writeFile(t, t.TempDir(), "notes.txt", "x")).RequireError("files can only be sent from these directories")
	})

	t.Run("the download directory is allowed", func(t *testing.T) {
		e := newEnv(t)
		t.Setenv(config.EnvStdioAnyFile, "")
		acc, err := e.Manager.Account("")
		if err != nil {
			t.Fatal(err)
		}
		expectUpload(e)
		send(e, writeFile(t, acc.DownloadDir(), "photo.bin", "x")).RequireOK()
	})

	t.Run("a directory the owner allowed is allowed", func(t *testing.T) {
		e := newEnv(t)
		t.Setenv(config.EnvStdioAnyFile, "")
		shared := t.TempDir()
		t.Setenv(config.EnvUploadDirs, shared)
		expectUpload(e)
		send(e, writeFile(t, filepath.Join(shared, "docs"), "report.pdf", "x")).RequireOK()
	})

	t.Run("the opt-in lifts the confinement but not the data directory rule", func(t *testing.T) {
		e := newEnv(t)
		t.Setenv(config.EnvStdioAnyFile, "1")
		session := writeFile(t, filepath.Join(e.DataDir, "accounts", "main"), "session.json", "auth key")
		send(e, session).RequireError("data directory cannot be sent")
		expectUpload(e)
		send(e, writeFile(t, t.TempDir(), "any.txt", "x")).RequireOK()
	})
}
