package web

import (
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAssets(t *testing.T) {
	e := newEnv(t)

	// Assets are public.
	resp := e.request(http.MethodGet, "/assets/app.css", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "text/css; charset=utf-8", resp.Header.Get("Content-Type"))
	require.Equal(t, "no-cache", resp.Header.Get("Cache-Control"))
	etag := resp.Header.Get("ETag")
	require.NotEmpty(t, etag)

	cached := e.request(http.MethodGet, "/assets/app.css", nil, func(r *http.Request) { r.Header.Set("If-None-Match", etag) })
	require.Equal(t, http.StatusNotModified, cached.StatusCode)
	require.Empty(t, cached.body)

	js := e.request(http.MethodGet, "/assets/js/main.js", nil)
	require.Equal(t, http.StatusOK, js.StatusCode)
	require.Equal(t, "text/javascript; charset=utf-8", js.Header.Get("Content-Type"))

	for _, missing := range []string{"/assets/", "/assets/nope.js", "/assets/..%2Findex.html", "/assets/js", "/index.html", "/signin.html", "/ui/index.html"} {
		require.Equal(t, http.StatusNotFound, e.request(http.MethodGet, missing, nil).StatusCode, missing)
	}
}

// uiSources returns the embedded UI files by path relative to ui/.
func uiSources(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := fs.WalkDir(uiFS, "ui", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := uiFS.ReadFile(name)
		if err != nil {
			return err
		}
		files[strings.TrimPrefix(name, "ui/")] = string(data)
		return nil
	})
	require.NoError(t, err)
	return files
}

var (
	htmlRefRe   = regexp.MustCompile(`(?:src|href)="([^"]*)"`)
	jsImportRe  = regexp.MustCompile(`(?m)^\s*(?:import|export)\b[^'"\n]*?from\s*['"]([^'"]+)['"]|^\s*import\s*['"]([^'"]+)['"]|\bimport\(\s*['"]([^'"]+)['"]`)
	cssImportRe = regexp.MustCompile(`@import|url\(`)
)

// TestUIIsSelfContained checks what the Content-Security-Policy demands and
// what "works offline" means: no inline script or style, no remote resource,
// and every reference resolves to an embedded file.
func TestUIIsSelfContained(t *testing.T) {
	files := uiSources(t)
	require.Contains(t, files, "index.html")
	require.Contains(t, files, "signin.html")

	for name, src := range files {
		switch path.Ext(name) {
		case ".html":
			require.NotRegexp(t, `(?i)<style`, src, "%s: inline <style>", name)
			require.NotRegexp(t, `(?i)\sstyle\s*=`, src, "%s: inline style attribute", name)
			require.NotRegexp(t, `(?i)\son[a-z]+\s*=`, src, "%s: inline event handler", name)
			require.NotRegexp(t, `(?i)<script(?:\s+type="module")?\s*>`, src, "%s: inline <script>", name)
			require.NotRegexp(t, `(?i)javascript:`, src, name)
			for _, m := range htmlRefRe.FindAllStringSubmatch(src, -1) {
				ref := m[1]
				require.True(t, strings.HasPrefix(ref, "/assets/"), "%s references %q: only embedded assets are allowed", name, ref)
				require.Contains(t, files, strings.TrimPrefix(ref, "/"), "%s references a missing file %q", name, ref)
			}
		case ".css":
			require.NotRegexp(t, cssImportRe, src, "%s must not load other resources", name)
		case ".js":
			for _, m := range jsImportRe.FindAllStringSubmatch(src, -1) {
				ref := m[1] + m[2] + m[3]
				require.True(t, strings.HasPrefix(ref, "./") || strings.HasPrefix(ref, "../"), "%s imports %q: only relative imports are allowed", name, ref)
				require.Contains(t, files, path.Join(path.Dir(name), ref), "%s imports a missing module %q", name, ref)
			}
			// The CSP forbids these, and the UI must not need them.
			require.NotRegexp(t, `\beval\(|new Function\(`, src, name)
			require.NotRegexp(t, `\.innerHTML\b|\.outerHTML\b|insertAdjacentHTML|document\.write`, src,
				"%s: build DOM nodes instead of HTML strings", name)
			require.NotRegexp(t, `setAttribute\(\s*['"]style['"]`, src, "%s: style attributes are blocked by the CSP", name)
		case ".svg":
			require.NotRegexp(t, `(?i)<script|href=`, src, name)
		default:
			require.Failf(t, "unexpected file type", "%s", name)
		}
	}
}

// TestUITranslationsAreComplete checks that the English and Russian
// dictionaries have the same keys.
func TestUITranslationsAreComplete(t *testing.T) {
	src := uiSources(t)["assets/js/i18n.js"]
	require.NotEmpty(t, src)
	en, ru := dictionaryKeys(t, src, "en"), dictionaryKeys(t, src, "ru")
	require.NotEmpty(t, en)
	require.ElementsMatch(t, en, ru)

	// Every key used by the code exists.
	have := map[string]bool{}
	for _, k := range en {
		have[k] = true
	}
	used := regexp.MustCompile(`\bt\(\s*'([a-zA-Z0-9_.]+)'`)
	for name, js := range uiSources(t) {
		if path.Ext(name) != ".js" {
			continue
		}
		for _, m := range used.FindAllStringSubmatch(js, -1) {
			require.True(t, have[m[1]], "%s uses the unknown translation key %q", name, m[1])
		}
	}
	attr := regexp.MustCompile(`data-i18n(?:-[a-z]+)?="([^"]+)"`)
	for name, html := range uiSources(t) {
		if path.Ext(name) != ".html" {
			continue
		}
		for _, m := range attr.FindAllStringSubmatch(html, -1) {
			require.True(t, have[m[1]], "%s uses the unknown translation key %q", name, m[1])
		}
	}
}

// dictionaryKeys extracts the keys of one language block of i18n.js, which
// is written as "  en: {" … "  }," with one 'key': entry per line.
func dictionaryKeys(t *testing.T, src, lang string) []string {
	t.Helper()
	start := strings.Index(src, "\n  "+lang+": {\n")
	require.GreaterOrEqual(t, start, 0, "language block %q", lang)
	block := src[start:]
	end := strings.Index(block, "\n  },\n")
	require.Greater(t, end, 0, "end of language block %q", lang)
	var keys []string
	for _, m := range regexp.MustCompile(`(?m)^    '([a-zA-Z0-9_.]+)':`).FindAllStringSubmatch(block[:end], -1) {
		keys = append(keys, m[1])
	}
	return keys
}
