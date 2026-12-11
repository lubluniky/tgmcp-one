package web

import (
	"net/http"
	"os"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

// This file serves the control API of the CLI, see internal/core/control.go
// for the contract. Token endpoints are shared with the REST API of the UI
// (tokens.go).

func (s *server) handleControlStatus(w http.ResponseWriter, _ *http.Request) {
	_, _, credentialsSet, _ := s.deps.Store.Credentials()
	status := core.StatusResponse{
		Version:        s.deps.Version,
		PID:            os.Getpid(),
		StartedAt:      s.deps.StartedAt,
		URL:            s.localURL,
		MCPURL:         s.localURL + "/mcp",
		CredentialsSet: credentialsSet,
		Accounts:       s.accounts(),
	}
	if public := s.deps.Store.PublicURL(); public != "" {
		status.PublicURL = public
		status.PublicMCPURL = public + "/mcp"
	}
	writeJSON(w, http.StatusOK, status)
}

// handleControlLoginLink mints a one-time URL that signs a browser on this
// machine into the admin UI.
func (s *server) handleControlLoginLink(w http.ResponseWriter, r *http.Request) {
	token, expires, err := s.links.mint(s.now())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, core.LoginLinkResponse{
		URL:       s.localURL + "/auth/exchange?token=" + token,
		ExpiresAt: expires.UTC(),
	})
}

func (s *server) handleControlShutdown(w http.ResponseWriter, _ *http.Request) {
	if s.deps.Shutdown == nil {
		writeError(w, http.StatusNotImplemented, "unavailable", "This daemon cannot be stopped through the control API.")
		return
	}
	noContent(w)
	// Let the answer reach the CLI before the listener goes away.
	_ = http.NewResponseController(w).Flush()
	s.deps.Shutdown()
}
