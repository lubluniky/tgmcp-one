package writetools

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
	"github.com/lubluniky/tgmcp-one/internal/toolkit/toolkittest"
)

// refused is the answer of send_file for a file of the protected part of the
// data directory.
const refused = "data directory cannot be sent"

// sendFileAs calls send_file with a local path.
func sendFileAs(e *env, p toolkit.Principal, account, path string) *toolkittest.Result {
	e.t.Helper()
	return e.CallAs(p, "send_file", map[string]any{"account": account, "chat": userRef, "path": path})
}

// TestSendFileReadsOnlyTheDownloadsOfItsAccount checks that the data
// directory stays closed whatever the owner allowed, except for the downloads
// of the account the call acts on: an access token limited to one account
// must not send what another account downloaded.
func TestSendFileReadsOnlyTheDownloadsOfItsAccount(t *testing.T) {
	mainOnly := toolkit.Principal{TokenID: "tok-main", Name: "main only", Access: core.AccessWrite, Accounts: []string{"main"}}

	// setup returns an environment with a second account, a file each account
	// downloaded and the session file of the second account.
	setup := func(t *testing.T) (e *env, mine, foreign, session string) {
		t.Helper()
		e = newDaemonEnv(t)
		mine = writeFile(t, e.downloads("main"), "chat10_msg1_photo.jpg", "x")
		foreign = writeFile(t, e.downloads("other"), "chat10_msg2_private.jpg", "x")
		session = writeFile(t, filepath.Join(e.DataDir, "accounts", "other"), "session.json", "auth key")

		// The file of the second account is not broken, only closed to the
		// first one: the second account sends it.
		other, otherAPI := e.AddAccount(core.AccountInfo{ID: "other", UserID: 777000002, FirstName: "Other"})
		e.SeedAccount(other, []tg.UserClass{&tg.User{ID: userID, AccessHash: userHash, FirstName: "Alice"}}, nil)
		otherAPI.ExpectFunc(typed(e, func(*tg.UploadSaveFilePartRequest) {})).ThenResult(&tg.BoolTrue{})
		otherAPI.ExpectFunc(typed(e, func(*tg.MessagesSendMediaRequest) {})).ThenResult(sent(2, &tg.PeerUser{UserID: userID}, ""))
		sendFileAs(e, remotePrincipal, "other", foreign).RequireOK()
		return e, mine, foreign, session
	}
	expectSend := func(e *env) {
		expect(e, &tg.BoolTrue{}, func(*tg.UploadSaveFilePartRequest) {})
		expect(e, sent(1, &tg.PeerUser{UserID: userID}, ""), func(*tg.MessagesSendMediaRequest) {})
	}

	t.Run("an upload directory that contains the data directory", func(t *testing.T) {
		e, mine, foreign, session := setup(t)
		// The owner allowed a directory above the data directory, as their
		// home directory is.
		t.Setenv(config.EnvUploadDirs, filepath.Dir(e.DataDir))
		expectSend(e)
		sendFileAs(e, mainOnly, "", mine).RequireOK()
		sendFileAs(e, mainOnly, "", foreign).RequireError(refused, e.downloads("main"))
		sendFileAs(e, mainOnly, "", session).RequireError(refused)
		// The answer is the same for a file that does not exist: the token
		// cannot find out what the other account downloaded.
		sendFileAs(e, mainOnly, "", filepath.Join(e.downloads("other"), "chat10_msg3_missing.jpg")).RequireError(refused)
	})

	t.Run("the downloads directory listed as an upload directory", func(t *testing.T) {
		e, mine, foreign, _ := setup(t)
		t.Setenv(config.EnvUploadDirs, filepath.Join(e.DataDir, "downloads"))
		expectSend(e)
		sendFileAs(e, mainOnly, "", mine).RequireOK()
		sendFileAs(e, mainOnly, "", foreign).RequireError(refused)
	})

	t.Run("the stdio bridge with any file allowed", func(t *testing.T) {
		e, mine, foreign, session := setup(t)
		local := toolkittest.LocalPrincipal()
		expectSend(e)
		sendFileAs(e, local, "", mine).RequireOK()
		sendFileAs(e, local, "", foreign).RequireError(refused)
		sendFileAs(e, local, "", session).RequireError(refused)
	})

	t.Run("the account of the call decides", func(t *testing.T) {
		e, mine, _, _ := setup(t)
		t.Setenv(config.EnvUploadDirs, filepath.Dir(e.DataDir))
		// The same token, acting on the second account: now the file of the
		// first account is the one that is closed.
		sendFileAs(e, remotePrincipal, "other", mine).RequireError(refused, e.downloads("other"))
	})
}

// TestSendFileSendsTheFileItChecked covers the time between the check of a
// path and the open of the file. Another user of the machine who can write to
// a directory on the path can turn it into a link to another directory in
// that time: the file that is then found under the same path must not be
// sent.
func TestSendFileSendsTheFileItChecked(t *testing.T) {
	// afterCheck runs change once the path of the upload has been checked.
	afterCheck := func(t *testing.T, change func()) {
		t.Helper()
		prev := uploadChecked
		t.Cleanup(func() { uploadChecked = prev })
		uploadChecked = func(string) { change() }
	}
	// relink replaces a directory by a link to another one. The link is
	// relative: os.Root follows no absolute link, wherever it points.
	relink := func(t *testing.T, dir, target string) func() {
		return func() {
			rel, err := filepath.Rel(filepath.Dir(dir), target)
			assert.NoError(t, err)
			assert.NoError(t, os.Rename(dir, dir+".moved"))
			assert.NoError(t, os.Symlink(rel, dir))
		}
	}
	send := func(e *env, p toolkit.Principal, path string) *toolkittest.Result {
		return sendFileAs(e, p, "", path)
	}
	local := toolkittest.LocalPrincipal()

	t.Run("a path that did not change is sent", func(t *testing.T) {
		e := newEnv(t)
		shared := t.TempDir()
		t.Setenv(config.EnvUploadDirs, shared)
		checked := false
		afterCheck(t, func() { checked = true })
		expect(e, &tg.BoolTrue{}, func(*tg.UploadSaveFilePartRequest) {})
		expect(e, sent(1, &tg.PeerUser{UserID: userID}, ""), func(*tg.MessagesSendMediaRequest) {})
		send(e, remotePrincipal, writeFile(t, filepath.Join(shared, "inbox"), "report.txt", "harmless")).RequireOK()
		assert.True(t, checked, "the hook between check and open did not run")
	})

	// No request is scripted in the tests below: an upload fails them.

	t.Run("a directory relinked out of the allowed directory", func(t *testing.T) {
		e := newEnv(t)
		shared := t.TempDir()
		t.Setenv(config.EnvUploadDirs, shared)
		file := writeFile(t, filepath.Join(shared, "inbox"), "report.txt", "harmless")
		private := writeFile(t, t.TempDir(), "report.txt", "private")
		afterCheck(t, relink(t, filepath.Dir(file), filepath.Dir(private)))
		send(e, remotePrincipal, file).RequireError("cannot open the file", "inside the allowed directory")
	})

	t.Run("a directory relinked into the data directory, inside an allowed directory", func(t *testing.T) {
		e := newEnv(t)
		// The allowed directory contains the data directory: the link does
		// not leave it.
		home := filepath.Dir(e.DataDir)
		t.Setenv(config.EnvUploadDirs, home)
		file := writeFile(t, filepath.Join(home, "inbox"), "session.json", "harmless")
		session := writeFile(t, filepath.Join(e.DataDir, "accounts", "main"), "session.json", "auth key")
		afterCheck(t, relink(t, filepath.Dir(file), filepath.Dir(session)))
		send(e, remotePrincipal, file).RequireError(refused)
	})

	t.Run("a directory relinked into the data directory, any file allowed", func(t *testing.T) {
		e := newEnv(t)
		file := writeFile(t, filepath.Join(t.TempDir(), "inbox"), "session.json", "harmless")
		session := writeFile(t, filepath.Join(e.DataDir, "accounts", "main"), "session.json", "auth key")
		afterCheck(t, relink(t, filepath.Dir(file), filepath.Dir(session)))
		send(e, local, file).RequireError(refused)
	})

	t.Run("a directory relinked into the downloads of another account", func(t *testing.T) {
		e := newDaemonEnv(t)
		file := writeFile(t, filepath.Join(t.TempDir(), "inbox"), "photo.jpg", "harmless")
		foreign := writeFile(t, e.downloads("other"), "photo.jpg", "private")
		afterCheck(t, relink(t, filepath.Dir(file), filepath.Dir(foreign)))
		send(e, local, file).RequireError(refused)
	})

	t.Run("a directory relinked into the downloads of the account is no secret", func(t *testing.T) {
		e := newDaemonEnv(t)
		file := writeFile(t, filepath.Join(t.TempDir(), "inbox"), "photo.jpg", "harmless")
		mine := writeFile(t, e.downloads("main"), "photo.jpg", "mine")
		afterCheck(t, relink(t, filepath.Dir(file), filepath.Dir(mine)))
		expectUpload(e, "mine", func(*tg.MessagesSendMediaRequest) {})
		send(e, local, file).RequireOK()
	})

	t.Run("the file replaced by a link", func(t *testing.T) {
		e := newEnv(t)
		file := writeFile(t, t.TempDir(), "report.txt", "harmless")
		private := writeFile(t, t.TempDir(), "private.txt", "private")
		afterCheck(t, func() {
			require.NoError(t, os.Remove(file))
			require.NoError(t, os.Symlink(private, file))
		})
		send(e, local, file).RequireError("not a regular file")
	})
}
