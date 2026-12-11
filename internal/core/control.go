package core

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// This file defines the JSON shapes of the daemon's control API used by the
// CLI. The endpoints are served by internal/web under /internal/v1/ and are
// authenticated with "Authorization: Bearer <admin secret>", where the admin
// secret is the per-process secret from the daemon's runtime file.
//
//	GET    /healthz                      no auth      -> HealthResponse
//	GET    /internal/v1/status                        -> StatusResponse
//	POST   /internal/v1/login-link                    -> LoginLinkResponse
//	POST   /internal/v1/shutdown                      -> 204
//	GET    /internal/v1/tokens                        -> TokenListResponse
//	POST   /internal/v1/tokens   TokenCreateRequest   -> TokenCreateResponse
//	DELETE /internal/v1/tokens/{id}                   -> 204
//
// Errors are returned with a non-2xx status and an ErrorResponse body.

// HealthResponse is the body of GET /healthz.
type HealthResponse struct {
	OK      bool   `json:"ok"`
	Version string `json:"version"`
	// Proof authenticates the daemon to the CLI and the stdio bridge. It is
	// set when the request carries a "nonce" query parameter (16 to 128
	// characters of [A-Za-z0-9_-]) and equals HealthProof(admin secret, nonce).
	//
	// The runtime file may be stale: the daemon died and another local program
	// listens on its port. Such a program does not know the admin secret, so
	// it cannot produce the proof, and the CLI and the bridge refuse to send it
	// secrets, MCP traffic or to open a link it returns.
	Proof string `json:"proof,omitempty"`
}

// HealthProof returns the proof of GET /healthz for a nonce: the hex
// HMAC-SHA256, keyed with the admin secret, of "tgmcp-healthz-v1:" + nonce.
// Compare proofs with hmac.Equal.
func HealthProof(adminSecret, nonce string) string {
	mac := hmac.New(sha256.New, []byte(adminSecret))
	mac.Write([]byte("tgmcp-healthz-v1:" + nonce))
	return hex.EncodeToString(mac.Sum(nil))
}

// StatusResponse is the body of GET /internal/v1/status.
type StatusResponse struct {
	Version   string    `json:"version"`
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"started_at"`
	// URL is the base URL of the daemon, e.g. "http://127.0.0.1:8484".
	URL string `json:"url"`
	// MCPURL is the MCP endpoint, e.g. "http://127.0.0.1:8484/mcp".
	MCPURL string `json:"mcp_url"`
	// PublicURL and PublicMCPURL are the external base URL and MCP endpoint
	// when the daemon is published behind a reverse proxy (TGMCP_PUBLIC_URL or
	// the public URL setting); empty otherwise. Remote MCP clients use these.
	PublicURL    string `json:"public_url,omitempty"`
	PublicMCPURL string `json:"public_mcp_url,omitempty"`
	// CredentialsSet reports whether api_id/api_hash are configured.
	CredentialsSet bool          `json:"credentials_set"`
	Accounts       []AccountInfo `json:"accounts"`
}

// LoginLinkResponse is the body of POST /internal/v1/login-link: a one-time
// URL that signs the browser into the admin UI.
type LoginLinkResponse struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// TokenInfo describes an MCP access token without its secret.
type TokenInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Prefix is the beginning of the secret, to recognize the token.
	Prefix string `json:"prefix"`
	Access Access `json:"access"`
	// Accounts restricts the token to these account IDs; empty means all.
	Accounts   []string  `json:"accounts,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at,omitzero"`
}

// TokenListResponse is the body of GET /internal/v1/tokens.
type TokenListResponse struct {
	Tokens []TokenInfo `json:"tokens"`
}

// TokenCreateRequest is the body of POST /internal/v1/tokens.
type TokenCreateRequest struct {
	Name     string   `json:"name"`
	Access   Access   `json:"access"`
	Accounts []string `json:"accounts,omitempty"`
}

// TokenCreateResponse returns the new token. Secret is shown only once.
type TokenCreateResponse struct {
	Token  TokenInfo `json:"token"`
	Secret string    `json:"secret"`
}

// ErrorResponse is the body of a failed control or admin API request.
type ErrorResponse struct {
	Error string `json:"error"`
	// Code is a machine-readable error code, e.g. "unauthorized",
	// "account_limit", "not_found", "bad_request", "internal".
	Code string `json:"code,omitempty"`
}
