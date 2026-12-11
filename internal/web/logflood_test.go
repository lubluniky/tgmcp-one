package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Requests that need no session must not be able to grow the log of the
// daemon without bound: the log is not rotated while it runs.
func TestUnauthenticatedRequestsDoNotFloodTheLog(t *testing.T) {
	e := newEnv(t)
	require.NoError(t, e.store.SetAdminPassword("correct horse battery"))

	const requests = 300
	for range requests {
		res := e.request(http.MethodGet, "/auth/exchange?token=not-a-link", nil)
		require.Equal(t, http.StatusUnauthorized, res.StatusCode)
		res = e.request(http.MethodPost, "/auth/login", map[string]string{"password": "a wrong guess"})
		require.Contains(t, []int{http.StatusUnauthorized, http.StatusTooManyRequests}, res.StatusCode)
	}
	logs := e.logs.String()
	for _, message := range []string{"login link rejected", "password attempt rate limited"} {
		lines := strings.Count(logs, message)
		require.NotZero(t, lines, "%q is not logged at all", message)
		require.LessOrEqual(t, lines, 50, "%d requests wrote %d lines of %q", requests, lines, message)
	}
}

// deadlineRecorder is a ResponseWriter that records the write deadlines a
// handler sets through http.ResponseController.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (d *deadlineRecorder) SetWriteDeadline(t time.Time) error {
	d.deadlines = append(d.deadlines, t)
	return nil
}

// The write deadline of the server keeps a client that does not read its
// answers from holding a connection forever. The MCP endpoint needs it lifted
// for its long calls, but that is for the MCP handler to do once it knows the
// caller: this package must not lift it for whoever asks for /mcp.
func TestMCPWriteDeadlineIsNotLiftedBeforeAuthentication(t *testing.T) {
	mcp := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
	e := newEnv(t, func(d *Deps) { d.MCP = mcp })

	for _, path := range []string{"/mcp", "/mcp/", "/healthz", "/", "/auth/exchange?token=x", "/api/v1/state"} {
		req := httptest.NewRequest(http.MethodPost, e.srv.URL+path, nil)
		if path != "/mcp" && path != "/mcp/" {
			req.Method = http.MethodGet
		}
		rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		e.s.ServeHTTP(rec, req)
		require.Empty(t, rec.deadlines, "%s changed the write deadline without authentication", path)
	}
}
