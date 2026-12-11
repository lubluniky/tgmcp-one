package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/store"
)

// maxBodyBytes bounds every request body read by this package.
const maxBodyBytes = 64 << 10

// operationTimeout bounds calls into the Telegram layer made for a request.
const operationTimeout = 2 * time.Minute

// apiError is an error with a ready HTTP status and machine-readable code.
type apiError struct {
	status int
	code   string
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func badRequest(code, msg string) *apiError {
	return &apiError{status: http.StatusBadRequest, code: code, msg: msg}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, core.ErrorResponse{Error: msg, Code: code})
}

func noContent(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// sentinels maps the errors of the core and store contracts to HTTP.
var sentinels = []struct {
	err    error
	status int
	code   string
}{
	{core.ErrAccountLimit, http.StatusConflict, "account_limit"},
	{core.ErrAccountNotFound, http.StatusNotFound, "not_found"},
	{core.ErrNoAccounts, http.StatusNotFound, "no_accounts"},
	{core.ErrNotReady, http.StatusConflict, "not_ready"},
	{core.ErrNoCredentials, http.StatusConflict, "no_credentials"},
	{core.ErrNoLogin, http.StatusNotFound, "no_login"},
	{core.ErrLoginState, http.StatusConflict, "login_state"},
	{core.ErrAccountExists, http.StatusConflict, "account_exists"},
	{core.ErrAmbiguousAccount, http.StatusConflict, "ambiguous_account"},
	{store.ErrNotFound, http.StatusNotFound, "not_found"},
	{store.ErrInvalidInput, http.StatusBadRequest, "bad_request"},
	{context.DeadlineExceeded, http.StatusGatewayTimeout, "timeout"},
}

// fail writes err as a core.ErrorResponse. Unknown errors are logged and
// answered with a generic message: their text is not meant for the browser.
func (s *server) fail(w http.ResponseWriter, r *http.Request, err error) {
	var ae *apiError
	if errors.As(err, &ae) {
		writeError(w, ae.status, ae.code, ae.msg)
		return
	}
	for _, m := range sentinels {
		if errors.Is(err, m.err) {
			writeError(w, m.status, m.code, sentence(err.Error()))
			return
		}
	}
	s.log.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	writeError(w, http.StatusInternalServerError, "internal", "Internal error. See the tgmcp log for details.")
}

// sentence turns a Go error message into a sentence for the user.
func sentence(msg string) string {
	if msg == "" {
		return msg
	}
	if c := msg[0]; c >= 'a' && c <= 'z' {
		msg = string(c-'a'+'A') + msg[1:]
	}
	switch msg[len(msg)-1] {
	case '.', '!', '?':
		return msg
	}
	return msg + "."
}

// decodeJSON reads the request body as exactly one JSON object into dst.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return &apiError{status: http.StatusRequestEntityTooLarge, code: "too_large", msg: "The request body is too large."}
		}
		// The decoder error may quote the input: do not echo it.
		return badRequest("bad_request", "The request body is not valid JSON for this endpoint.")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return badRequest("bad_request", "The request body must be a single JSON object.")
	}
	return nil
}

// operationContext returns a context for a call into the Telegram layer. It
// is detached from the request: a browser that reloads the page in the middle
// of a sign-in must not abort it halfway.
func operationContext(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), operationTimeout)
}
