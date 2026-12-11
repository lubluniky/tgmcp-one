package web

import (
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lubluniky/tgmcp-one/internal/audit"
	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/core"
)

// stateResponse is the body of GET /api/v1/state: everything the UI needs for
// its first paint.
type stateResponse struct {
	Version     string             `json:"version"`
	Credentials credentialsState   `json:"credentials"`
	Accounts    []core.AccountInfo `json:"accounts"`
	// Logins are the interactive logins started from the UI that are still in
	// progress, so that a reloaded page can continue or cancel them.
	Logins []core.LoginStatus `json:"logins"`
	Limits limitsState        `json:"limits"`
	URLs   urlsState          `json:"urls"`
	// Binary is the absolute path of the tgmcp executable, for the connection
	// snippets.
	Binary           string `json:"binary"`
	AdminPasswordSet bool   `json:"admin_password_set"`
}

type credentialsState struct {
	// Set reports whether api_id/api_hash are configured.
	Set bool `json:"set"`
	// FromEnv reports that they come from the environment, not the settings.
	FromEnv bool `json:"from_env"`
}

type limitsState struct {
	MaxAccounts int `json:"max_accounts"`
}

type urlsState struct {
	// Base and MCP are the local URLs of the daemon and its MCP endpoint.
	Base string `json:"base"`
	MCP  string `json:"mcp"`
	// Public and PublicMCP are the external URLs; empty if none is configured.
	Public    string `json:"public"`
	PublicMCP string `json:"public_mcp"`
}

// accounts returns the accounts as a non-nil slice, so that it is encoded as
// a JSON array.
func (s *server) accounts() []core.AccountInfo {
	if accounts := s.deps.Manager.Accounts(); accounts != nil {
		return accounts
	}
	return []core.AccountInfo{}
}

func (s *server) handleState(w http.ResponseWriter, _ *http.Request) {
	_, _, set, fromEnv := s.deps.Store.Credentials()
	urls := urlsState{Base: s.localURL, MCP: s.localURL + "/mcp"}
	if public := s.deps.Store.PublicURL(); public != "" {
		urls.Public, urls.PublicMCP = public, public+"/mcp"
	}
	writeJSON(w, http.StatusOK, stateResponse{
		Version:          s.deps.Version,
		Credentials:      credentialsState{Set: set, FromEnv: fromEnv},
		Accounts:         s.accounts(),
		Logins:           s.activeLogins(),
		Limits:           limitsState{MaxAccounts: core.MaxAccounts},
		URLs:             urls,
		Binary:           s.binary,
		AdminPasswordSet: s.deps.Store.HasAdminPassword(),
	})
}

type accountsResponse struct {
	Accounts []core.AccountInfo `json:"accounts"`
}

func (s *server) handleAccounts(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, accountsResponse{Accounts: s.accounts()})
}

// accountID returns the {id} path value. An ID that could not have been
// issued is answered as "not found" without reaching the Telegram layer,
// which uses account IDs as directory names.
func accountID(r *http.Request) (string, error) {
	id := r.PathValue("id")
	if !config.ValidAccountID(id) {
		return "", &apiError{status: http.StatusNotFound, code: "not_found", msg: "Account not found."}
	}
	return id, nil
}

// maxLabelLength is the longest account label, in characters.
const maxLabelLength = 32

// handleAccountUpdate changes the label and the read-only flag.
func (s *server) handleAccountUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := accountID(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var patch core.AccountPatch
	if err := decodeJSON(w, r, &patch); err != nil {
		s.fail(w, r, err)
		return
	}
	if patch.Label != nil {
		label := strings.TrimSpace(*patch.Label)
		if utf8.RuneCountInString(label) > maxLabelLength || strings.ContainsFunc(label, unicode.IsControl) {
			s.fail(w, r, badRequest("invalid_label", "The label must be at most 32 characters, without line breaks."))
			return
		}
		patch.Label = &label
	}
	info, err := s.deps.Manager.UpdateAccount(id, patch)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *server) handleAccountDefault(w http.ResponseWriter, r *http.Request) {
	id, err := accountID(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.deps.Manager.SetDefault(id); err != nil {
		s.fail(w, r, err)
		return
	}
	noContent(w)
}

// handleAccountRemove signs the account out of Telegram and deletes its local
// data. Asking for confirmation is up to the UI.
func (s *server) handleAccountRemove(w http.ResponseWriter, r *http.Request) {
	id, err := accountID(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx, cancel := operationContext(r)
	defer cancel()
	if err := s.deps.Manager.RemoveAccount(ctx, id); err != nil {
		s.fail(w, r, err)
		return
	}
	s.logins.remove(id)
	s.log.Info("account removed", "account", id)
	noContent(w)
}

type activityResponse struct {
	Entries []audit.Entry `json:"entries"`
}

const (
	defaultActivityLimit = 100
	maxActivityLimit     = 500
)

// handleActivity returns the latest MCP tool calls, newest first.
func (s *server) handleActivity(w http.ResponseWriter, r *http.Request) {
	limit := defaultActivityLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			s.fail(w, r, badRequest("bad_request", "The limit must be a positive number."))
			return
		}
		limit = min(n, maxActivityLimit)
	}
	entries := s.deps.Audit.Recent(limit)
	if entries == nil {
		entries = []audit.Entry{}
	}
	writeJSON(w, http.StatusOK, activityResponse{Entries: entries})
}
