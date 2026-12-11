package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/proven"
)

// Client calls the control API of a running daemon, see
// internal/core/control.go.
//
// The address of the daemon comes from a runtime file, which may be stale,
// or turn stale between two requests: the daemon died and another local
// program listens on its port. That program must not be handed the admin
// secret, and nothing it answers may be taken for an answer of the daemon. So
// every request goes over a connection of its own, on which the peer first
// proved that it knows the admin secret (package proven): never through a
// proxy, never following a redirect.
type Client struct {
	baseURL string
	secret  string
}

// requestTimeout bounds one request of the control API, with its answer.
const requestTimeout = 15 * time.Second

// Client returns a client of the control API of the daemon.
func (rt *Runtime) Client() *Client {
	return &Client{
		baseURL: strings.TrimRight(rt.URL, "/"),
		secret:  rt.AdminSecret,
	}
}

// APIError is a failed control API request.
type APIError struct {
	// Status is the HTTP status.
	Status int
	// Code is the machine-readable code of core.ErrorResponse, if any.
	Code string
	// Message describes the failure.
	Message string
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("the tgmcp daemon answered HTTP %d %s", e.Status, http.StatusText(e.Status))
}

// errNotTheDaemon is the failure of a health check that was answered, but not
// by the daemon of the runtime file.
var errNotTheDaemon = proven.ErrNotTheDaemon

// Health checks that the daemon answers and that it is the daemon: it must
// prove that it knows the admin secret of the runtime file by answering a
// fresh challenge, see core.HealthResponse.Proof.
//
// The check carries no secret: the nonce is random and the proof reveals
// nothing to a peer that does not know the secret already. It tells whether
// the daemon runs, and nothing about a later connection to the same address:
// the requests of this client prove their own connections.
func (c *Client) Health(ctx context.Context) (*core.HealthResponse, error) {
	health, err := proven.Health(ctx, c.baseURL, c.secret)
	switch {
	case errors.Is(err, errNotTheDaemon):
		return nil, err
	case err != nil:
		return nil, fmt.Errorf("cannot reach the tgmcp daemon at %s: %w", c.baseURL, err)
	}
	if !health.OK {
		return nil, &APIError{Status: http.StatusOK, Message: "the tgmcp daemon reports that it is not healthy"}
	}
	return health, nil
}

// Status returns the state of the daemon and of its accounts.
func (c *Client) Status(ctx context.Context) (*core.StatusResponse, error) {
	var out core.StatusResponse
	if err := c.do(ctx, http.MethodGet, "/internal/v1/status", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// LoginLink creates a one-time URL that signs a browser into the admin UI.
func (c *Client) LoginLink(ctx context.Context) (*core.LoginLinkResponse, error) {
	var out core.LoginLinkResponse
	if err := c.do(ctx, http.MethodPost, "/internal/v1/login-link", nil, &out); err != nil {
		return nil, err
	}
	if out.URL == "" {
		return nil, &APIError{Status: http.StatusOK, Message: "the tgmcp daemon returned an empty login link"}
	}
	// The link is handed to the browser launcher of the system, which also
	// opens local files and applications. The address in the runtime file may
	// belong to another program by now (a stale file and a reused port): take
	// nothing but a link to the sign-in endpoint of that very address.
	if !c.isLoginLink(out.URL) {
		return nil, &APIError{Status: http.StatusOK, Message: "the tgmcp daemon at " + c.baseURL +
			" returned a login link that does not point at itself; it is not opened"}
	}
	return &out, nil
}

// loginLinkPath is the path of the endpoint that consumes a login link.
const loginLinkPath = "/auth/exchange"

// isLoginLink reports whether raw is a login link of the daemon this client
// talks to: same scheme, host and port, the sign-in path, no credentials.
func (c *Client) isLoginLink(raw string) bool {
	base, err := url.Parse(c.baseURL)
	if err != nil {
		return false
	}
	link, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return (link.Scheme == "http" || link.Scheme == "https") && link.Scheme == base.Scheme &&
		link.Host == base.Host && link.User == nil && link.Opaque == "" &&
		link.EscapedPath() == loginLinkPath
}

// Shutdown asks the daemon to stop. It returns as soon as the daemon accepted
// the request, before it has stopped.
func (c *Client) Shutdown(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/internal/v1/shutdown", nil, nil)
}

// Tokens lists the MCP access tokens.
func (c *Client) Tokens(ctx context.Context) ([]core.TokenInfo, error) {
	var out core.TokenListResponse
	if err := c.do(ctx, http.MethodGet, "/internal/v1/tokens", nil, &out); err != nil {
		return nil, err
	}
	return out.Tokens, nil
}

// CreateToken creates an MCP access token. The secret in the response cannot
// be retrieved again.
func (c *Client) CreateToken(ctx context.Context, req core.TokenCreateRequest) (*core.TokenCreateResponse, error) {
	var out core.TokenCreateResponse
	if err := c.do(ctx, http.MethodPost, "/internal/v1/tokens", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RevokeToken deletes an MCP access token.
func (c *Client) RevokeToken(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/internal/v1/tokens/"+url.PathEscape(id), nil, nil)
}

// do sends a request of the control API, with the admin secret, and decodes
// the response into out, if out is not nil. The secret is written only after
// the peer of the connection proved that it knows it already.
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.secret)
	resp, err := proven.Do(req, c.secret)
	switch {
	case errors.Is(err, errNotTheDaemon):
		// The CLI checks that the daemon runs before it uses this client, so
		// the program that failed the proof took the address since then.
		return fmt.Errorf("%w; nothing was sent to it. If tgmcp has just stopped, run the command again", err)
	case err != nil:
		return fmt.Errorf("cannot reach the tgmcp daemon at %s: %w", c.baseURL, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("read the answer of the tgmcp daemon: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		apiErr := &APIError{Status: resp.StatusCode}
		var failure core.ErrorResponse
		if json.Unmarshal(data, &failure) == nil {
			apiErr.Code, apiErr.Message = failure.Code, failure.Error
		}
		return apiErr
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("unexpected answer of the tgmcp daemon to %s %s: %w", method, path, err)
	}
	return nil
}
