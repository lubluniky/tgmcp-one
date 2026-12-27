package writetools

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
	"github.com/lubluniky/tgmcp-one/internal/toolkit/toolkittest"
)

// writeFile creates a file with the given content and returns its path.
func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// expectUpload scripts the upload of a small file and the message that
// carries it; check inspects the media of the message.
func expectUpload(e *env, content string, check func(req *tg.MessagesSendMediaRequest)) {
	e.t.Helper()
	expect(e, &tg.BoolTrue{}, func(req *tg.UploadSaveFilePartRequest) {
		assert.Equal(e.t, []byte(content), req.Bytes)
	})
	expect(e, sent(900, &tg.PeerUser{UserID: userID}, ""), check)
}

func TestSendFileLocalPath(t *testing.T) {
	t.Run("document by extension", func(t *testing.T) {
		e := newEnv(t)
		path := writeFile(t, t.TempDir(), "report.pdf", "pdf-bytes")
		expectUpload(e, "pdf-bytes", func(req *tg.MessagesSendMediaRequest) {
			assert.Equal(t, userPeer, req.Peer)
			assert.Equal(t, "the report", req.Message)
			assert.Equal(t, []tg.MessageEntityClass{&tg.MessageEntityBold{Offset: 4, Length: 6}}, req.Entities)
			assert.NotZero(t, req.RandomID)
			doc, ok := req.Media.(*tg.InputMediaUploadedDocument)
			if !assert.True(t, ok, "media is %T", req.Media) {
				return
			}
			assert.Equal(t, "application/pdf", doc.MimeType)
			assert.True(t, doc.ForceFile)
			assert.Equal(t, []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: "report.pdf"}}, doc.Attributes)
			file, ok := doc.File.(*tg.InputFile)
			if !assert.True(t, ok, "file is %T", doc.File) {
				return
			}
			// Only the base name leaves the machine, never the path.
			assert.Equal(t, "report.pdf", file.Name)
		})
		out := e.call("send_file", args{"chat": userRef, "path": path, "caption": "the **report**"})
		assert.EqualValues(t, 900, number(t, out, "message", "id"))
	})

	t.Run("photo by extension", func(t *testing.T) {
		e := newEnv(t)
		path := writeFile(t, t.TempDir(), "pic.JPG", "jpeg-bytes")
		expectUpload(e, "jpeg-bytes", func(req *tg.MessagesSendMediaRequest) {
			_, ok := req.Media.(*tg.InputMediaUploadedPhoto)
			assert.True(t, ok, "media is %T", req.Media)
		})
		e.call("send_file", args{"chat": userRef, "path": path})
	})

	t.Run("voice", func(t *testing.T) {
		e := newEnv(t)
		path := writeFile(t, t.TempDir(), "note.ogg", "ogg-bytes")
		expectUpload(e, "ogg-bytes", func(req *tg.MessagesSendMediaRequest) {
			doc, ok := req.Media.(*tg.InputMediaUploadedDocument)
			if !assert.True(t, ok) {
				return
			}
			assert.Equal(t, "audio/ogg", doc.MimeType)
			assert.False(t, doc.ForceFile)
			assert.Contains(t, doc.Attributes, tg.DocumentAttributeClass(&tg.DocumentAttributeAudio{Voice: true}))
		})
		e.call("send_file", args{"chat": userRef, "path": path, "type": "voice"})
	})

	t.Run("video with options", func(t *testing.T) {
		e := newEnv(t)
		path := writeFile(t, t.TempDir(), "clip.mp4", "mp4-bytes")
		expect(e, &tg.BoolTrue{}, func(*tg.UploadSaveFilePartRequest) {})
		expect(e, sent(1, &tg.PeerChannel{ChannelID: superID}, ""), func(req *tg.MessagesSendMediaRequest) {
			assert.Equal(t, superPeer, req.Peer)
			assert.True(t, req.Silent)
			assert.Equal(t, &tg.InputReplyToMessage{ReplyToMsgID: 5}, req.ReplyTo)
			doc, ok := req.Media.(*tg.InputMediaUploadedDocument)
			if !assert.True(t, ok) {
				return
			}
			assert.Equal(t, "video/mp4", doc.MimeType)
			assert.Contains(t, doc.Attributes, tg.DocumentAttributeClass(&tg.DocumentAttributeVideo{SupportsStreaming: true}))
		})
		e.call("send_file", args{"chat": superRef, "path": path, "silent": true, "reply_to": 5})
	})
}

func TestSendFileValidation(t *testing.T) {
	dir := t.TempDir()
	file := writeFile(t, dir, "a.txt", "x")
	empty := writeFile(t, dir, "empty.txt", "")
	cases := []struct {
		name string
		args args
		want string
	}{
		{"neither path nor url", args{"chat": userRef}, "exactly one of path"},
		{"both path and url", args{"chat": userRef, "path": file, "url": "https://example.com/a.png"}, "exactly one of path"},
		{"relative path", args{"chat": userRef, "path": "a.txt"}, "absolute path"},
		{"missing file", args{"chat": userRef, "path": filepath.Join(dir, "nope.txt")}, "file not found"},
		{"directory", args{"chat": userRef, "path": dir}, "is a directory"},
		{"empty file", args{"chat": userRef, "path": empty}, "is empty"},
		{"unknown type", args{"chat": userRef, "path": file, "type": "sticker"}, "type must be"},
		{"caption too long", args{"chat": userRef, "path": file, "caption": strings.Repeat("a", 1025), "format": "plain"}, "limit is 1024"},
		{"url scheme", args{"chat": userRef, "url": "file:///etc/passwd"}, "http:// or https://"},
		{"url without host", args{"chat": userRef, "url": "https:///x.png"}, "http:// or https://"},
		{"url with credentials", args{"chat": userRef, "url": "https://user:pw@example.com/x.png"}, "user name or a password"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Nothing is scripted: no request may reach Telegram.
			newEnv(t).callErr("send_file", tc.args, tc.want)
		})
	}

	t.Run("photo over 10 MB", func(t *testing.T) {
		big := filepath.Join(dir, "big.png")
		f, err := os.Create(big)
		require.NoError(t, err)
		require.NoError(t, f.Truncate(maxPhotoSize+1))
		require.NoError(t, f.Close())
		newEnv(t).callErr("send_file", args{"chat": userRef, "path": big}, "type \"document\"")
	})
}

// TestSendFileURLIsNeverFetched checks that a URL is handed to Telegram as
// external media and that the daemon makes no HTTP request for it.
func TestSendFileURLIsNeverFetched(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("content"))
	}))
	defer srv.Close()

	t.Run("photo", func(t *testing.T) {
		e := newEnv(t)
		link := srv.URL + "/cat.jpg"
		expect(e, sent(1, &tg.PeerUser{UserID: userID}, ""), func(req *tg.MessagesSendMediaRequest) {
			assert.Equal(t, &tg.InputMediaPhotoExternal{URL: link}, req.Media)
			assert.Equal(t, "cat", req.Message)
		})
		e.call("send_file", args{"chat": userRef, "url": link, "caption": "cat"})
	})

	t.Run("document", func(t *testing.T) {
		e := newEnv(t)
		link := srv.URL + "/files/report.pdf?v=2"
		expect(e, sent(1, &tg.PeerUser{UserID: userID}, ""), func(req *tg.MessagesSendMediaRequest) {
			assert.Equal(t, &tg.InputMediaDocumentExternal{URL: link}, req.Media)
		})
		e.call("send_file", args{"chat": userRef, "url": link})
	})

	t.Run("forced type", func(t *testing.T) {
		e := newEnv(t)
		link := srv.URL + "/image"
		expect(e, sent(1, &tg.PeerUser{UserID: userID}, ""), func(req *tg.MessagesSendMediaRequest) {
			assert.Equal(t, &tg.InputMediaPhotoExternal{URL: link}, req.Media)
		})
		e.callAs(remotePrincipal, "send_file", args{"chat": userRef, "url": link, "type": "photo"})
	})

	assert.Zero(t, hits.Load(), "the daemon must not request the URL itself")
}

// TestSendFilePathRules checks which local files each kind of caller may
// send, through the tool: a denied path must not cause any Telegram request.
func TestSendFilePathRules(t *testing.T) {
	local := toolkittest.LocalPrincipal()

	// allowed runs send_file and expects the upload to happen.
	allowed := func(t *testing.T, e *env, p toolkit.Principal, path string) {
		t.Helper()
		expect(e, &tg.BoolTrue{}, func(*tg.UploadSaveFilePartRequest) {})
		expect(e, sent(1, &tg.PeerUser{UserID: userID}, ""), func(*tg.MessagesSendMediaRequest) {})
		e.callAs(p, "send_file", args{"chat": userRef, "path": path})
	}
	// denied runs send_file and expects a refusal before any request.
	denied := func(t *testing.T, e *env, p toolkit.Principal, path, want string) {
		t.Helper()
		e.CallAs(p, "send_file", map[string]any{"chat": userRef, "path": path}).RequireError(want)
	}

	t.Run("local caller may send any file outside the data directory", func(t *testing.T) {
		e := newEnv(t)
		allowed(t, e, local, writeFile(t, t.TempDir(), "any.txt", "x"))
	})

	t.Run("local caller may not send the data directory", func(t *testing.T) {
		e := newEnv(t)
		session := writeFile(t, filepath.Join(e.DataDir, "accounts", "main"), "session.json", "auth key")
		denied(t, e, local, session, "data directory cannot be sent")
		denied(t, e, local, writeFile(t, e.DataDir, "state.json", "{}"), "data directory cannot be sent")
	})

	t.Run("local caller may not reach the data directory through a symlink", func(t *testing.T) {
		e := newEnv(t)
		session := writeFile(t, filepath.Join(e.DataDir, "accounts", "main"), "session.json", "auth key")
		link := filepath.Join(t.TempDir(), "innocent.txt")
		require.NoError(t, os.Symlink(session, link))
		denied(t, e, local, link, "data directory cannot be sent")

		dirLink := filepath.Join(t.TempDir(), "dir")
		require.NoError(t, os.Symlink(e.DataDir, dirLink))
		denied(t, e, local, filepath.Join(dirLink, "accounts", "main", "session.json"), "data directory cannot be sent")
	})

	t.Run("another spelling of the data directory does not get around the rule", func(t *testing.T) {
		e := newEnv(t)
		session := writeFile(t, filepath.Join(e.DataDir, "accounts", "main"), "session.json", "auth key")
		real, err := filepath.EvalSymlinks(session)
		require.NoError(t, err)
		dataDir, err := filepath.EvalSymlinks(e.DataDir)
		require.NoError(t, err)
		// The same file under names that no symlink resolution unifies: a
		// case-insensitive file system (inside, at and above the data
		// directory) and, on macOS, the second mount point of the data volume.
		parent := filepath.Dir(dataDir)
		tail := filepath.Join("accounts", "main", "session.json")
		tested := 0
		for _, alias := range []string{
			filepath.Join(dataDir, "ACCOUNTS", "main", "session.json"),
			filepath.Join(dataDir, "accounts", "main", "SESSION.JSON"),
			filepath.Join(filepath.Dir(parent), strings.ToUpper(filepath.Base(parent)), filepath.Base(dataDir), tail),
			filepath.Join("/System/Volumes/Data", real),
		} {
			info, err := os.Stat(alias)
			if err != nil || alias == real {
				continue // this spelling does not exist on this file system
			}
			require.True(t, info.Mode().IsRegular())
			tested++
			denied(t, e, local, alias, "data directory cannot be sent")
			denied(t, e, remotePrincipal, alias, "files can only be sent")
		}
		t.Logf("%d alternative spellings of the session file exist on this file system", tested)
		// With the data directory listed as an upload directory, a remote
		// caller reaches the same check as a local one.
		t.Setenv(config.EnvUploadDirs, e.DataDir)
		upper := filepath.Join(e.DataDir, "ACCOUNTS", "main", "session.json")
		if _, err := os.Stat(upper); err == nil {
			denied(t, e, remotePrincipal, upper, "data directory cannot be sent")
		}
	})

	t.Run("the downloads of the account inside the data directory are readable", func(t *testing.T) {
		e := newDaemonEnv(t)
		allowed(t, e, local, writeFile(t, e.downloads("main"), "photo.bin", "x"))
		allowed(t, e, remotePrincipal, writeFile(t, e.downloads("main"), "doc.bin", "x"))
	})

	t.Run("a downloads directory that is not the one of the account is not readable", func(t *testing.T) {
		// The account of newEnv keeps its downloads outside the data
		// directory: nothing in the data directory is its own.
		e := newEnv(t)
		denied(t, e, local, writeFile(t, filepath.Join(e.DataDir, "downloads", "main"), "photo.bin", "x"), "data directory cannot be sent")
		denied(t, e, local, writeFile(t, filepath.Join(e.DataDir, "downloads"), "loose.bin", "x"), "data directory cannot be sent")
	})

	t.Run("a symlink in downloads does not open the data directory", func(t *testing.T) {
		e := newDaemonEnv(t)
		session := writeFile(t, filepath.Join(e.DataDir, "accounts", "main"), "session.json", "auth key")
		require.NoError(t, os.MkdirAll(e.downloads("main"), 0o700))
		link := filepath.Join(e.downloads("main"), "photo.bin")
		require.NoError(t, os.Symlink(session, link))
		denied(t, e, local, link, "data directory cannot be sent")
		denied(t, e, remotePrincipal, link, "data directory cannot be sent")
	})

	t.Run("remote caller may send from the download directory of the account", func(t *testing.T) {
		e := newEnv(t)
		allowed(t, e, remotePrincipal, writeFile(t, e.Account.DownloadDir(), "doc.txt", "x"))
	})

	t.Run("remote caller is confined to the allowed directories", func(t *testing.T) {
		e := newEnv(t)
		outside := writeFile(t, t.TempDir(), "secret.txt", "x")
		denied(t, e, remotePrincipal, outside, "files can only be sent from these directories")
		// The answer is the same for a file that does not exist: no hint
		// about what is on the disk.
		denied(t, e, remotePrincipal, filepath.Join(filepath.Dir(outside), "missing.txt"), "files can only be sent from these directories")
		denied(t, e, remotePrincipal, "/etc/hosts", "files can only be sent from these directories")
	})

	t.Run("remote caller cannot escape with dot-dot", func(t *testing.T) {
		e := newEnv(t)
		outside := writeFile(t, t.TempDir(), "secret.txt", "x")
		rel, err := filepath.Rel(e.Account.DownloadDir(), outside)
		require.NoError(t, err)
		denied(t, e, remotePrincipal, e.Account.DownloadDir()+string(filepath.Separator)+rel, "files can only be sent from these directories")
	})

	t.Run("remote caller cannot escape through a symlink", func(t *testing.T) {
		e := newEnv(t)
		outside := writeFile(t, t.TempDir(), "secret.txt", "x")
		link := filepath.Join(e.Account.DownloadDir(), "link.txt")
		require.NoError(t, os.Symlink(outside, link))
		denied(t, e, remotePrincipal, link, "files can only be sent from these directories")

		dirLink := filepath.Join(e.Account.DownloadDir(), "dir")
		require.NoError(t, os.Symlink(filepath.Dir(outside), dirLink))
		denied(t, e, remotePrincipal, filepath.Join(dirLink, "secret.txt"), "files can only be sent from these directories")
	})

	t.Run("remote caller may use TGMCP_UPLOAD_DIRS", func(t *testing.T) {
		e := newEnv(t)
		shared, other := t.TempDir(), t.TempDir()
		// Empty and relative entries are ignored.
		t.Setenv(config.EnvUploadDirs, strings.Join([]string{"", "relative/dir", shared}, string(os.PathListSeparator)))
		allowed(t, e, remotePrincipal, writeFile(t, shared, "ok.txt", "x"))
		denied(t, e, remotePrincipal, writeFile(t, other, "no.txt", "x"), "files can only be sent from these directories")
	})

	t.Run("remote caller never reads the data directory, even if it is listed", func(t *testing.T) {
		e := newEnv(t)
		t.Setenv(config.EnvUploadDirs, e.DataDir)
		session := writeFile(t, filepath.Join(e.DataDir, "accounts", "main"), "session.json", "auth key")
		denied(t, e, remotePrincipal, session, "data directory cannot be sent")
	})
}

func TestUploadPolicyWithin(t *testing.T) {
	sep := string(filepath.Separator)
	root := sep + "data"
	assert.True(t, within(root, root))
	assert.True(t, within(filepath.Join(root, "a", "b"), root))
	assert.False(t, within(sep+"database", root), "a path prefix is not a parent directory")
	assert.False(t, within(sep+"other", root))
	assert.False(t, within(sep, root))
}

// openAnyFile opens a file as send_file does for a caller that may send any
// file: there are no allowed directories and no data directory.
func openAnyFile(file string) (*os.File, int64, error) {
	return uploadPolicy{local: true}.open(file)
}

func TestOpenRegularRefusesSpecialFiles(t *testing.T) {
	dir := t.TempDir()
	_, _, err := openAnyFile(dir)
	require.Error(t, err)
	assert.True(t, toolkit.IsUserError(err))
	assert.Contains(t, err.Error(), "directory")

	// The root of the file system is its own directory.
	_, _, err = openAnyFile(filepath.VolumeName(dir) + string(filepath.Separator))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is a directory")

	f, size, err := openAnyFile(writeFile(t, dir, "ok.bin", "12345"))
	require.NoError(t, err)
	defer f.Close()
	assert.EqualValues(t, 5, size)

	// A sparse file: over the limit without using disk space.
	huge := filepath.Join(dir, "huge.bin")
	h, err := os.Create(huge)
	require.NoError(t, err)
	require.NoError(t, h.Truncate(maxUploadSize+1))
	require.NoError(t, h.Close())
	_, _, err = openAnyFile(huge)
	require.Error(t, err)
	assert.True(t, toolkit.IsUserError(err))
	assert.Contains(t, err.Error(), "the limit is 2000 MB")
}

// TestUploadPolicyDataDirectory checks the rule for the data directory on the
// layout of the real daemon, with the home directory of the owner allowed: an
// allowed directory that contains the data directory opens nothing of it but
// the downloads of the account.
func TestUploadPolicyDataDirectory(t *testing.T) {
	home := t.TempDir()
	dataDir := filepath.Join(home, ".tgmcp")
	own := filepath.Join(dataDir, "downloads", "aaaa")
	mine := writeFile(t, own, "photo.jpg", "x")
	nested := writeFile(t, filepath.Join(own, "album"), "photo.jpg", "x")
	foreign := writeFile(t, filepath.Join(dataDir, "downloads", "bbbb"), "private.jpg", "x")
	session := writeFile(t, filepath.Join(dataDir, "accounts", "bbbb"), "session.json", "auth key")
	state := writeFile(t, dataDir, "state.json", "{}")
	notes := writeFile(t, home, "notes.txt", "x")

	// send resolves and opens a file as send_file does.
	send := func(p uploadPolicy, file string) error {
		resolved, err := p.resolve(file)
		if err != nil {
			return err
		}
		f, _, err := p.open(resolved)
		if err != nil {
			return err
		}
		return f.Close()
	}
	for name, policy := range map[string]uploadPolicy{
		"an access token":                   {dataDir: dataDir, downloadDir: own, allowed: []string{own, home}},
		"the stdio bridge with any file":    {dataDir: dataDir, downloadDir: own, allowed: []string{own}, local: true},
		"the data directory itself allowed": {dataDir: dataDir, downloadDir: own, allowed: []string{own, dataDir, filepath.Dir(own)}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.NoError(t, send(policy, mine))
			assert.NoError(t, send(policy, nested))
			for _, file := range []string{foreign, session, state, filepath.Join(filepath.Dir(foreign), "missing.jpg")} {
				err := send(policy, file)
				if assert.Error(t, err, file) {
					assert.True(t, toolkit.IsUserError(err))
					assert.Contains(t, err.Error(), "data directory cannot be sent", file)
					assert.Contains(t, err.Error(), own, "the error names the directory that is readable")
				}
			}
		})
	}
	assert.NoError(t, send(uploadPolicy{dataDir: dataDir, downloadDir: own, allowed: []string{own, home}}, notes))

	// A download directory that is the data directory, or contains it, would
	// exempt all of it: it exempts nothing.
	for _, downloads := range []string{dataDir, home} {
		policy := uploadPolicy{dataDir: dataDir, downloadDir: downloads, allowed: []string{downloads}}
		for _, file := range []string{session, mine} {
			err := send(policy, file)
			if assert.Error(t, err, "download directory %s, file %s", downloads, file) {
				assert.Contains(t, err.Error(), "data directory cannot be sent")
			}
		}
	}
}

// TestDataDirHolds checks the comparison of an open directory with the
// directories of the data directory, which decides about the file that is
// really read.
func TestDataDirHolds(t *testing.T) {
	home := t.TempDir()
	dataDir := filepath.Join(home, ".tgmcp")
	own := filepath.Join(dataDir, "downloads", "aaaa")
	outside := filepath.Join(home, "documents")
	want := map[string]bool{
		dataDir:                                           true,
		filepath.Join(dataDir, "accounts"):                true,
		filepath.Join(dataDir, "accounts", "bb"):          true,
		filepath.Join(dataDir, "downloads"):               true,
		filepath.Join(dataDir, "downloads", "bb", "deep"): true,
		own:                         false,
		filepath.Join(own, "album"): false,
		home:                        false,
		outside:                     false,
	}
	for dir := range want {
		require.NoError(t, os.MkdirAll(dir, 0o700))
	}
	// A link to a directory is not a directory of the data directory.
	require.NoError(t, os.Symlink(outside, filepath.Join(dataDir, "link")))

	policy := uploadPolicy{dataDir: dataDir, downloadDir: own}
	for dir, held := range want {
		info, err := os.Stat(dir)
		require.NoError(t, err)
		got, err := policy.dataDirHolds(info)
		require.NoError(t, err)
		assert.Equal(t, held, got, dir)
	}

	// Without a data directory there is nothing to protect.
	info, err := os.Stat(dataDir)
	require.NoError(t, err)
	for _, policy := range []uploadPolicy{{}, {dataDir: filepath.Join(home, "missing")}} {
		got, err := policy.dataDirHolds(info)
		require.NoError(t, err)
		assert.False(t, got)
	}
}

// Telegram takes at most 4000 parts of 512 KB from a non-Premium account
// (upload_max_fileparts_default): a bigger file would be refused only after
// the whole upload. And an upload needs more time than an ordinary tool call.
func TestSendFileLimits(t *testing.T) {
	assert.EqualValues(t, 4000*524288, maxUploadSize)

	e := newEnv(t)
	found := map[string]bool{}
	for _, spec := range e.Registry.Specs() {
		if spec.Name == "send_file" || spec.Name == "send_album" {
			assert.Equal(t, sendFileTimeout, spec.Timeout, spec.Name)
			assert.Greater(t, spec.Timeout, toolkit.DefaultCallTimeout, spec.Name)
			found[spec.Name] = true
		}
	}
	assert.True(t, found["send_file"], "send_file is not registered")
	assert.True(t, found["send_album"], "send_album is not registered")
}

func TestSendFilePremiumCaptionLimit(t *testing.T) {
	dir := t.TempDir()
	file := writeFile(t, dir, "pic.png", "png-bytes")
	longCaption := strings.Repeat("a", 2000)

	t.Run("standard account enforces 1024", func(t *testing.T) {
		newEnv(t).callErr("send_file", args{"chat": userRef, "path": file, "caption": longCaption, "format": "plain"}, "limit is 1024")
	})

	t.Run("premium account allows up to 4096", func(t *testing.T) {
		e := newEnv(t)
		e.Account.Update(func(info *core.AccountInfo) { info.Premium = true })
		expectUpload(e, "png-bytes", func(req *tg.MessagesSendMediaRequest) {
			assert.Equal(t, longCaption, req.Message)
		})
		e.call("send_file", args{"chat": userRef, "path": file, "caption": longCaption, "format": "plain"})

		tooLong := strings.Repeat("a", maxPremiumCaptionLength+1)
		e.callErr("send_file", args{"chat": userRef, "path": file, "caption": tooLong, "format": "plain"}, "limit is 4096")
	})
}

func uploadedPhotoResult(id, hash int64) *tg.MessageMediaPhoto {
	return &tg.MessageMediaPhoto{
		Photo: &tg.Photo{
			ID:            id,
			AccessHash:    hash,
			FileReference: []byte("ref"),
			DCID:          2,
		},
	}
}

func uploadedDocResult(id, hash int64) *tg.MessageMediaDocument {
	return &tg.MessageMediaDocument{
		Document: &tg.Document{
			ID:            id,
			AccessHash:    hash,
			FileReference: []byte("ref"),
			MimeType:      "application/pdf",
			DCID:          2,
		},
	}
}

func TestSendAlbumLocalFiles(t *testing.T) {
	t.Run("two local photos with caption on first item", func(t *testing.T) {
		e := newEnv(t)
		dir := t.TempDir()
		p1 := writeFile(t, dir, "01.png", "png-one")
		p2 := writeFile(t, dir, "02.png", "png-two")

		expect(e, &tg.BoolTrue{}, func(req *tg.UploadSaveFilePartRequest) {
			assert.Equal(t, []byte("png-one"), req.Bytes)
		})
		expect(e, uploadedPhotoResult(101, 201), func(req *tg.MessagesUploadMediaRequest) {
			assert.Equal(t, superPeer, req.Peer)
			_, ok := req.Media.(*tg.InputMediaUploadedPhoto)
			assert.True(t, ok, "media is %T", req.Media)
		})
		expect(e, &tg.BoolTrue{}, func(req *tg.UploadSaveFilePartRequest) {
			assert.Equal(t, []byte("png-two"), req.Bytes)
		})
		expect(e, uploadedPhotoResult(102, 202), func(req *tg.MessagesUploadMediaRequest) {
			assert.Equal(t, superPeer, req.Peer)
			_, ok := req.Media.(*tg.InputMediaUploadedPhoto)
			assert.True(t, ok, "media is %T", req.Media)
		})
		expect(e, &tg.Updates{Updates: []tg.UpdateClass{
			&tg.UpdateNewChannelMessage{Message: &tg.Message{ID: 501, PeerID: &tg.PeerChannel{ChannelID: superID}, Message: "hello album", Out: true, Date: 1700000000}},
			&tg.UpdateNewChannelMessage{Message: &tg.Message{ID: 502, PeerID: &tg.PeerChannel{ChannelID: superID}, Out: true, Date: 1700000000}},
		}}, func(req *tg.MessagesSendMultiMediaRequest) {
			assert.Equal(t, superPeer, req.Peer)
			assert.True(t, req.Silent)
			assert.Equal(t, &tg.InputReplyToMessage{ReplyToMsgID: 9}, req.ReplyTo)
			if !assert.Len(t, req.MultiMedia, 2) {
				return
			}
			assert.Equal(t, "hello album", req.MultiMedia[0].Message)
			assert.Equal(t, []tg.MessageEntityClass{&tg.MessageEntityBold{Offset: 6, Length: 5}}, req.MultiMedia[0].Entities)
			assert.Empty(t, req.MultiMedia[1].Message)
			assert.Empty(t, req.MultiMedia[1].Entities)
			assert.NotZero(t, req.MultiMedia[0].RandomID)
			assert.NotZero(t, req.MultiMedia[1].RandomID)
			assert.NotEqual(t, req.MultiMedia[0].RandomID, req.MultiMedia[1].RandomID)
			m0, ok0 := req.MultiMedia[0].Media.(*tg.InputMediaPhoto)
			m1, ok1 := req.MultiMedia[1].Media.(*tg.InputMediaPhoto)
			if assert.True(t, ok0) && assert.True(t, ok1) {
				assert.Equal(t, &tg.InputPhoto{ID: 101, AccessHash: 201, FileReference: []byte("ref")}, m0.ID)
				assert.Equal(t, &tg.InputPhoto{ID: 102, AccessHash: 202, FileReference: []byte("ref")}, m1.ID)
			}
		})

		out := e.call("send_album", args{
			"chat":     superRef,
			"files":    []args{{"path": p1}, {"path": p2}},
			"caption":  "hello **album**",
			"silent":   true,
			"reply_to": 9,
		})
		msgs, ok := out["messages"].([]any)
		require.True(t, ok)
		require.Len(t, msgs, 2)
		assert.EqualValues(t, 501, number(t, msgs[0], "id"))
		assert.EqualValues(t, 502, number(t, msgs[1], "id"))
	})

	t.Run("premium account allows 2000-char album caption", func(t *testing.T) {
		e := newEnv(t)
		e.Account.Update(func(info *core.AccountInfo) { info.Premium = true })
		dir := t.TempDir()
		p1 := writeFile(t, dir, "a.pdf", "pdf-1")
		p2 := writeFile(t, dir, "b.pdf", "pdf-2")
		caption := strings.Repeat("b", 2000)

		expect(e, &tg.BoolTrue{}, func(*tg.UploadSaveFilePartRequest) {})
		expect(e, uploadedDocResult(201, 301), func(*tg.MessagesUploadMediaRequest) {})
		expect(e, &tg.BoolTrue{}, func(*tg.UploadSaveFilePartRequest) {})
		expect(e, uploadedDocResult(202, 302), func(*tg.MessagesUploadMediaRequest) {})
		expect(e, &tg.Updates{Updates: []tg.UpdateClass{
			&tg.UpdateNewMessage{Message: &tg.Message{ID: 601, PeerID: &tg.PeerUser{UserID: userID}, Message: caption, Out: true, Date: 1700000000}},
			&tg.UpdateNewMessage{Message: &tg.Message{ID: 602, PeerID: &tg.PeerUser{UserID: userID}, Out: true, Date: 1700000000}},
		}}, func(req *tg.MessagesSendMultiMediaRequest) {
			if assert.Len(t, req.MultiMedia, 2) {
				assert.Equal(t, caption, req.MultiMedia[0].Message)
			}
		})
		e.call("send_album", args{
			"chat":    userRef,
			"files":   []args{{"path": p1}, {"path": p2}},
			"caption": caption,
			"format":  "plain",
		})
	})
}

func TestSendAlbumValidationAndPathRules(t *testing.T) {
	dir := t.TempDir()
	img := writeFile(t, dir, "a.png", "x")
	vid := writeFile(t, dir, "b.mp4", "x")
	doc := writeFile(t, dir, "c.pdf", "x")

	many := make([]args, maxAlbumFiles+1)
	for i := range many {
		many[i] = args{"path": img}
	}

	cases := []struct {
		name string
		args args
		want string
	}{
		{"too few files", args{"chat": userRef, "files": []args{{"path": img}}}, "at least 2"},
		{"too many files", args{"chat": userRef, "files": many}, "at most 10"},
		{"missing path and url", args{"chat": userRef, "files": []args{{"path": img}, {}}}, "exactly one of path"},
		{"both path and url", args{"chat": userRef, "files": []args{{"path": img}, {"path": img, "url": "https://example.com/a.png"}}}, "exactly one of path"},
		{"voice disallowed", args{"chat": userRef, "files": []args{{"path": img}, {"path": img, "type": "voice"}}}, "voice messages cannot be sent in an album"},
		{"mixed photo and document", args{"chat": userRef, "files": []args{{"path": img}, {"path": doc}}}, "cannot be mixed"},
		{"mixed video and document", args{"chat": userRef, "files": []args{{"path": vid}, {"path": doc}}}, "cannot be mixed"},
		{"caption too long on standard account", args{"chat": userRef, "files": []args{{"path": img}, {"path": img}}, "caption": strings.Repeat("a", 1025), "format": "plain"}, "limit is 1024"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			newEnv(t).callErr("send_album", tc.args, tc.want)
		})
	}

	t.Run("second forbidden file aborts before any upload", func(t *testing.T) {
		e := newEnv(t)
		session := writeFile(t, filepath.Join(e.DataDir, "accounts", "main"), "session.json", "auth key")
		// No Telegram requests are scripted: even the first allowed file must not upload.
		e.callErr("send_album", args{
			"chat":  userRef,
			"files": []args{{"path": img, "type": "document"}, {"path": session, "type": "document"}},
		}, "data directory cannot be sent")
	})

	t.Run("second file that cannot be sent aborts before any upload", func(t *testing.T) {
		empty := writeFile(t, dir, "empty.pdf", "")
		folder := filepath.Join(dir, "folder.pdf")
		require.NoError(t, os.Mkdir(folder, 0o700))
		for path, want := range map[string]string{empty: "empty", folder: "is a directory"} {
			// No Telegram requests are scripted: the first file must not upload.
			newEnv(t).callErr("send_album", args{"chat": userRef, "files": []args{{"path": doc}, {"path": path}}}, want)
		}
	})

	t.Run("second photo over 10 MB aborts before any upload", func(t *testing.T) {
		big := filepath.Join(dir, "big.png")
		f, err := os.Create(big)
		require.NoError(t, err)
		require.NoError(t, f.Truncate(maxPhotoSize+1))
		require.NoError(t, f.Close())
		// No Telegram requests are scripted: the first photo must not upload.
		newEnv(t).callErr("send_album", args{"chat": userRef, "files": []args{{"path": img}, {"path": big}}}, "files[1]: the file is 10 MB")
	})
}

func TestKindByExtension(t *testing.T) {
	for ext, want := range map[string]string{
		".jpg": filePhoto, ".PNG": filePhoto, ".mp4": fileVideo, ".mp3": fileAudio,
		".ogg": fileAudio, ".pdf": fileDocument, "": fileDocument, ".webp": fileDocument,
	} {
		assert.Equal(t, want, kindByExtension(ext), ext)
	}
}

// A file saved by download_media is sent under its own name, without the
// prefix that names the chat it came from.
func TestSentFileNameDropsTheDownloadPrefix(t *testing.T) {
	for name, want := range map[string]string{
		"chatm1001636471201_msg2788_report.pdf": "report.pdf",
		"chat5715546725_msg12_photo.jpg":        "photo.jpg",
		"chatm100_msg1_":                        "chatm100_msg1_",
		"report.pdf":                            "report.pdf",
		"chat_notes.txt":                        "chat_notes.txt",
		"mychat1_msg2_a.txt":                    "mychat1_msg2_a.txt",
	} {
		if got := sentFileName(name); got != want {
			t.Errorf("sentFileName(%q) = %q, want %q", name, got, want)
		}
	}
}
