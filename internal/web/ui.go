package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// The UI is plain HTML, CSS and JavaScript modules: no build step and no
// external resources, so it works offline and under the strict
// Content-Security-Policy.
//
//go:embed ui
var uiFS embed.FS

// uiFile is one embedded static file.
type uiFile struct {
	data        []byte
	contentType string
	etag        string
}

// uiFiles is the embedded UI, loaded once.
type uiFiles struct {
	// index is the application shell, served at "/" to a signed-in browser.
	index uiFile
	// signIn is the page served at "/" without a session.
	signIn *template.Template
	// assets are the files under /assets/, by URL path.
	assets map[string]uiFile
}

var contentTypes = map[string]string{
	".css":  "text/css; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".svg":  "image/svg+xml",
	".html": "text/html; charset=utf-8",
}

func newUIFile(name string, data []byte) (uiFile, error) {
	contentType, ok := contentTypes[path.Ext(name)]
	if !ok {
		return uiFile{}, fmt.Errorf("embedded file %s has an unknown type", name)
	}
	sum := sha256.Sum256(data)
	return uiFile{data: data, contentType: contentType, etag: `"` + hex.EncodeToString(sum[:12]) + `"`}, nil
}

func loadUI() (*uiFiles, error) {
	ui := &uiFiles{assets: map[string]uiFile{}}

	index, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		return nil, err
	}
	if ui.index, err = newUIFile("index.html", index); err != nil {
		return nil, err
	}
	if ui.signIn, err = template.ParseFS(uiFS, "ui/signin.html"); err != nil {
		return nil, err
	}
	err = fs.WalkDir(uiFS, "ui/assets", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := uiFS.ReadFile(name)
		if err != nil {
			return err
		}
		file, err := newUIFile(name, data)
		if err != nil {
			return err
		}
		ui.assets[strings.TrimPrefix(name, "ui")] = file
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ui, nil
}

// handleAsset serves a static file of the UI. Assets are public and hold no
// secrets. Their URLs are not versioned, so browsers revalidate them on every
// load and pick up a new tgmcp version at once.
func (s *server) handleAsset(w http.ResponseWriter, r *http.Request) {
	file, ok := s.ui.assets[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", file.contentType)
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", file.etag)
	if match := r.Header.Get("If-None-Match"); match != "" && strings.Contains(match, file.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(file.data)
}

// handleIndex serves the application to a signed-in browser and the sign-in
// page to everyone else. The session cookie decides: the shell is static and
// holds no data, which the page then fetches from the REST API with the
// session key.
func (s *server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if !s.hasSessionCookie(r) {
		s.serveSignIn(w, noticeNone)
		return
	}
	h := w.Header()
	h.Set("Content-Type", s.ui.index.contentType)
	h.Set("Cache-Control", "no-store")
	_, _ = w.Write(s.ui.index.data)
}

// Notices of the sign-in page.
const (
	noticeNone = ""
	// noticeBadLink: the one-time login link was invalid, expired or used.
	noticeBadLink = "bad-link"
)

// signInData is the input of ui/signin.html.
type signInData struct {
	// PasswordLogin reports that an admin password is set, so the page offers
	// the password form.
	PasswordLogin bool
	Notice        string
	Version       string
}

// serveSignIn renders the page that explains how to get in.
func (s *server) serveSignIn(w http.ResponseWriter, notice string) {
	var page bytes.Buffer
	err := s.ui.signIn.Execute(&page, signInData{
		PasswordLogin: s.deps.Store.HasAdminPassword(),
		Notice:        notice,
		Version:       s.deps.Version,
	})
	if err != nil {
		s.log.Error("render the sign-in page", "err", err)
		http.Error(w, "Sign in with \"tgmcp open\".", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write(page.Bytes())
}
