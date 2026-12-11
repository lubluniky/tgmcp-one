package daemon

import (
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/store"
)

// Client calls the control API of a running daemon, see
// internal/core/control.go.
type Client struct {
	baseURL string
	secret  string
	http    *http.Client
}

// Client returns a client of the control API of the daemon.
func (rt *Runtime) Client() *Client {
	return &Client{
		baseURL: strings.TrimRight(rt.URL, "/"),
		secret:  rt.AdminSecret,
		http: &http.Client{
			Timeout: 15 * time.Second,
			// The daemon is local: never go through a proxy from the
			// environment, which would also receive the admin secret.
			Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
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
var errNotTheDaemon = errors.New("the program that answers is not the tgmcp daemon of this data directory")

// healthNonceLength is the length of the challenge of a health check, within
// the 16 to 128 characters of core.HealthResponse.
const healthNonceLength = 32

// Health checks that the daemon answers and that it is the daemon: it must
// prove that it knows the admin secret of the runtime file by answering a
// fresh challenge, see core.HealthResponse.Proof. The runtime file may be
// stale and its port taken by another program, which must not be handed the
// secrets of the file or the MCP traffic of the bridge.
//
// The request itself carries no secret: the nonce is random and the proof
// reveals nothing to a peer that does not know the secret already.
func (c *Client) Health(ctx context.Context) (*core.HealthResponse, error) {
	if c.secret == "" {
		return nil, fmt.Errorf("%w: the runtime file holds no admin secret to verify it with", errNotTheDaemon)
	}
	nonce, err := store.NewSecret(healthNonceLength)
	if err != nil {
		return nil, err
	}
	var out core.HealthResponse
	if err := c.request(ctx, http.MethodGet, "/healthz?nonce="+url.QueryEscape(nonce), nil, &out, false); err != nil {
		return nil, err
	}
	if !out.OK {
		return nil, &APIError{Status: http.StatusOK, Message: "the tgmcp daemon reports that it is not healthy"}
	}
	if !hmac.Equal([]byte(out.Proof), []byte(core.HealthProof(c.secret, nonce))) {
		return nil, fmt.Errorf("%w (%s)", errNotTheDaemon, c.baseURL)
	}
	return &out, nil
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
// the response into out, if out is not nil.
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	return c.request(ctx, method, path, in, out, true)
}

// request sends a request and decodes the response into out, if out is not
// nil. authenticate adds the admin secret: never for the health check, which
// is what decides whether the peer is the tgmcp daemon at all.
func (c *Client) request(ctx context.Context, method, path string, in, out any, authenticate bool) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if authenticate && c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	resp, err := c.http.Do(req)
	if err != nil {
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
