package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"rsc.io/qr"

	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/core"
)

// This file wraps the interactive Telegram login of core.Manager for the UI.
//
// A recoverable mistake (a wrong code, a flood wait) is not an HTTP error:
// the call succeeds and the returned core.LoginStatus carries Error,
// ErrorCode and RetryAfter. HTTP errors are reserved for calls that do not
// fit the state: no_login, login_state, account_limit, no_credentials.

// loginSet remembers which logins were started from the UI. The manager has
// no way to list logins in progress, and the login of a new account occupies
// one of the three account slots until it is finished, canceled or timed out:
// without this list a reloaded page could neither continue nor cancel it.
type loginSet struct {
	mu  sync.Mutex
	ids []string
}

func newLoginSet() *loginSet { return &loginSet{} }

func (l *loginSet) add(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !slices.Contains(l.ids, id) {
		l.ids = append(l.ids, id)
	}
}

func (l *loginSet) remove(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ids = slices.DeleteFunc(l.ids, func(v string) bool { return v == id })
}

func (l *loginSet) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.ids)
}

// loginActive reports whether a login still waits for the user.
func loginActive(st core.LoginStatus) bool {
	return st.Step != core.LoginStepDone && st.Step != core.LoginStepFailed
}

// activeLogins returns the status of every login started from the UI that is
// still in progress, forgetting the others.
func (s *server) activeLogins() []core.LoginStatus {
	out := []core.LoginStatus{}
	for _, id := range s.logins.list() {
		st, err := s.deps.Manager.LoginStatus(id)
		if err != nil || !loginActive(st) {
			s.logins.remove(id)
			continue
		}
		out = append(out, st)
	}
	return out
}

// writeLogin answers with a login status and keeps the list of logins in
// progress up to date.
func (s *server) writeLogin(w http.ResponseWriter, st core.LoginStatus) {
	if loginActive(st) {
		s.logins.add(st.AccountID)
	} else {
		s.logins.remove(st.AccountID)
	}
	writeJSON(w, http.StatusOK, st)
}

type loginBeginRequest struct {
	// AccountID is empty to add a new account, or the ID of an existing
	// account that must sign in again.
	AccountID string `json:"account_id"`
}

func (s *server) handleLoginBegin(w http.ResponseWriter, r *http.Request) {
	var req loginBeginRequest
	if r.ContentLength != 0 {
		if err := decodeJSON(w, r, &req); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	if req.AccountID != "" && !config.ValidAccountID(req.AccountID) {
		s.fail(w, r, &apiError{status: http.StatusNotFound, code: "not_found", msg: "Account not found."})
		return
	}
	ctx, cancel := operationContext(r)
	defer cancel()
	st, err := s.deps.Manager.LoginBegin(ctx, req.AccountID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeLogin(w, st)
}

func (s *server) handleLoginStatus(w http.ResponseWriter, r *http.Request) {
	id, err := accountID(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	st, err := s.deps.Manager.LoginStatus(id)
	if err != nil {
		if errors.Is(err, core.ErrNoLogin) {
			s.logins.remove(id)
		}
		s.fail(w, r, err)
		return
	}
	s.writeLogin(w, st)
}

func (s *server) handleLoginCancel(w http.ResponseWriter, r *http.Request) {
	id, err := accountID(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx, cancel := operationContext(r)
	defer cancel()
	err = s.deps.Manager.LoginCancel(ctx, id)
	if err != nil && !errors.Is(err, core.ErrNoLogin) {
		s.fail(w, r, err)
		return
	}
	// Canceling a login that is already gone is not an error for the UI.
	s.logins.remove(id)
	noContent(w)
}

// loginStep runs one step of a login and answers with the new status.
func (s *server) loginStep(w http.ResponseWriter, r *http.Request, step func(ctx context.Context, id string) (core.LoginStatus, error)) {
	id, err := accountID(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx, cancel := operationContext(r)
	defer cancel()
	st, err := step(ctx, id)
	if err != nil {
		if errors.Is(err, core.ErrNoLogin) {
			s.logins.remove(id)
		}
		s.fail(w, r, err)
		return
	}
	s.writeLogin(w, st)
}

type loginPhoneRequest struct {
	Phone string `json:"phone"`
}

// handleLoginPhone asks Telegram to send a login code to the phone number.
func (s *server) handleLoginPhone(w http.ResponseWriter, r *http.Request) {
	var req loginPhoneRequest
	if err := decodeJSON(w, r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	phone := strings.TrimSpace(req.Phone)
	if phone == "" || len(phone) > 32 {
		s.fail(w, r, badRequest("invalid_phone", "Enter the phone number in the international format, for example +15551234567."))
		return
	}
	s.loginStep(w, r, func(ctx context.Context, id string) (core.LoginStatus, error) {
		return s.deps.Manager.LoginSendCode(ctx, id, phone)
	})
}

func (s *server) handleLoginResend(w http.ResponseWriter, r *http.Request) {
	s.loginStep(w, r, s.deps.Manager.LoginResendCode)
}

type loginCodeRequest struct {
	Code string `json:"code"`
}

func (s *server) handleLoginCode(w http.ResponseWriter, r *http.Request) {
	var req loginCodeRequest
	if err := decodeJSON(w, r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	code := strings.TrimSpace(req.Code)
	if code == "" || len(code) > 32 {
		s.fail(w, r, badRequest("invalid_code", "Enter the login code."))
		return
	}
	s.loginStep(w, r, func(ctx context.Context, id string) (core.LoginStatus, error) {
		return s.deps.Manager.LoginSubmitCode(ctx, id, code)
	})
}

type loginPasswordRequest struct {
	Password string `json:"password"`
}

func (s *server) handleLoginPassword(w http.ResponseWriter, r *http.Request) {
	var req loginPasswordRequest
	if err := decodeJSON(w, r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if req.Password == "" {
		s.fail(w, r, badRequest("empty_password", "Enter the two-step verification password."))
		return
	}
	s.loginStep(w, r, func(ctx context.Context, id string) (core.LoginStatus, error) {
		return s.deps.Manager.LoginSubmitPassword(ctx, id, req.Password)
	})
}

func (s *server) handleLoginQR(w http.ResponseWriter, r *http.Request) {
	s.loginStep(w, r, s.deps.Manager.LoginStartQR)
}

// handleLoginQRImage renders the current QR login link as an SVG image.
func (s *server) handleLoginQRImage(w http.ResponseWriter, r *http.Request) {
	id, err := accountID(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	st, err := s.deps.Manager.LoginStatus(id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if st.Step != core.LoginStepQR || st.QRURL == "" {
		s.fail(w, r, &apiError{status: http.StatusConflict, code: "login_state", msg: "This login is not waiting for a QR code scan."})
		return
	}
	svg, err := qrSVG(st.QRURL)
	if err != nil {
		s.fail(w, r, fmt.Errorf("render QR code: %w", err))
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/svg+xml")
	h.Set("Cache-Control", "no-store")
	_, _ = w.Write(svg)
}

// qrQuietZone is the white margin around a QR code, in modules, required by
// the standard for reliable scanning.
const qrQuietZone = 4

// qrSVG encodes text as a QR code: black modules on white, whatever the theme
// of the page, with the quiet zone included.
func qrSVG(text string) ([]byte, error) {
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		return nil, err
	}
	side := code.Size + 2*qrQuietZone
	var b bytes.Buffer
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges">`, side, side)
	fmt.Fprintf(&b, `<rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="`, side, side)
	for y := range code.Size {
		for x := 0; x < code.Size; x++ {
			if !code.Black(x, y) {
				continue
			}
			run := 1
			for x+run < code.Size && code.Black(x+run, y) {
				run++
			}
			fmt.Fprintf(&b, "M%d %dh%dv1h-%dz", x+qrQuietZone, y+qrQuietZone, run, run)
			x += run - 1
		}
	}
	b.WriteString(`"/></svg>`)
	return b.Bytes(), nil
}
