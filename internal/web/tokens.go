package web

import (
	"net/http"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

// The token handlers serve both the REST API of the UI (/api/v1/tokens) and
// the control API of the CLI (/internal/v1/tokens) with the shapes of
// core/control.go.

func (s *server) handleTokens(w http.ResponseWriter, _ *http.Request) {
	tokens := s.deps.Store.Tokens()
	if tokens == nil {
		tokens = []core.TokenInfo{}
	}
	writeJSON(w, http.StatusOK, core.TokenListResponse{Tokens: tokens})
}

// handleTokenCreate creates an MCP access token. The secret is part of this
// one response and cannot be retrieved again.
func (s *server) handleTokenCreate(successStatus int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req core.TokenCreateRequest
		if err := decodeJSON(w, r, &req); err != nil {
			s.fail(w, r, err)
			return
		}
		info, secret, err := s.deps.Store.CreateToken(req.Name, req.Access, req.Accounts)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		s.log.Info("access token created", "token_id", info.ID, "access", string(info.Access))
		writeJSON(w, successStatus, core.TokenCreateResponse{Token: info, Secret: secret})
	}
}

func (s *server) handleTokenRevoke(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.deps.Store.RevokeToken(id); err != nil {
		s.fail(w, r, err)
		return
	}
	s.log.Info("access token revoked", "token_id", id)
	noContent(w)
}
