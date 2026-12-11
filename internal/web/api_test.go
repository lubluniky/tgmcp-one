package web

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/audit"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/store"
)

type storeSettings = store.Settings

// storeAccount is the store record of a fake account. The fake manager keeps
// accounts in memory only, while the store validates token scopes against its
// own records.
func storeAccount(id string) store.AccountRecord {
	return store.AccountRecord{ID: id}
}

func keys(m map[string]json.RawMessage) []string {
	return slices.Collect(maps.Keys(m))
}

// newEnvClient returns another browser: its own cookies, no redirects.
func newEnvClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	return &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// decodeAs parses a JSON body into a fresh value: decoding into a used one
// would keep the fields that the new body omits.
func decodeAs[T any](t *testing.T, r response) T {
	t.Helper()
	var v T
	r.decode(t, &v)
	return v
}

func doRequest(t *testing.T, client *http.Client, method, url string) response {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return response{Response: resp, body: body}
}

func TestState(t *testing.T) {
	e := newEnv(t)
	e.signIn()

	resp := e.request(http.MethodGet, "/api/v1/state", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	// Empty lists are arrays, never null.
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(resp.body, &raw))
	require.JSONEq(t, `[]`, string(raw["accounts"]))
	require.JSONEq(t, `[]`, string(raw["logins"]))

	var state stateResponse
	resp.decode(t, &state)
	require.Equal(t, "1.2.3-test", state.Version)
	require.Equal(t, credentialsState{}, state.Credentials)
	require.Equal(t, core.MaxAccounts, state.Limits.MaxAccounts)
	require.Equal(t, urlsState{Base: e.srv.URL, MCP: e.srv.URL + "/mcp"}, state.URLs)
	require.NotEmpty(t, state.Binary)
	require.True(t, strings.HasPrefix(state.Binary, "/") || strings.Contains(state.Binary, `:\`), "binary must be an absolute path: %s", state.Binary)
	require.False(t, state.AdminPasswordSet)

	// Credentials from the environment are reported as such.
	t.Setenv("TGMCP_API_ID", "4242")
	t.Setenv("TGMCP_API_HASH", "0123456789abcdef0123456789abcdef")
	t.Setenv("TGMCP_PUBLIC_URL", "https://tg.example.com/")
	e.mgr.AddAccount(core.AccountInfo{FirstName: "Ada"}, nil)
	resp = e.request(http.MethodGet, "/api/v1/state", nil)
	resp.decode(t, &state)
	require.Equal(t, credentialsState{Set: true, FromEnv: true}, state.Credentials)
	require.Equal(t, "https://tg.example.com", state.URLs.Public)
	require.Equal(t, "https://tg.example.com/mcp", state.URLs.PublicMCP)
	require.Len(t, state.Accounts, 1)
	require.NotContains(t, string(resp.body), "0123456789abcdef0123456789abcdef")
}

func TestAccounts(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	first := e.mgr.AddAccount(core.AccountInfo{FirstName: "Ada", Username: "ada"}, nil).ID()
	second := e.mgr.AddAccount(core.AccountInfo{FirstName: "Bob"}, nil).ID()

	var list accountsResponse
	e.request(http.MethodGet, "/api/v1/accounts", nil).decode(t, &list)
	require.Len(t, list.Accounts, 2)
	require.True(t, list.Accounts[0].IsDefault)

	// Rename and make read-only; fields that are not sent are kept.
	resp := e.request(http.MethodPatch, "/api/v1/accounts/"+second, map[string]any{"label": "  work  "})
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", resp.body)
	var info core.AccountInfo
	resp.decode(t, &info)
	require.Equal(t, "work", info.Label)
	require.False(t, info.ReadOnly)
	resp = e.request(http.MethodPatch, "/api/v1/accounts/"+second, map[string]any{"read_only": true})
	resp.decode(t, &info)
	require.Equal(t, "work", info.Label)
	require.True(t, info.ReadOnly)

	// Invalid input.
	resp = e.request(http.MethodPatch, "/api/v1/accounts/"+second, map[string]any{"label": strings.Repeat("я", maxLabelLength+1)})
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	require.Equal(t, "invalid_label", resp.errorCode(t))
	require.Equal(t, http.StatusOK, e.request(http.MethodPatch, "/api/v1/accounts/"+second,
		map[string]any{"label": strings.Repeat("я", maxLabelLength)}).StatusCode)
	resp = e.request(http.MethodPatch, "/api/v1/accounts/"+second, map[string]any{"state": "ready"})
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	resp = e.request(http.MethodPatch, "/api/v1/accounts/"+second, nil, func(r *http.Request) {
		r.Body = io.NopCloser(strings.NewReader(`{"label":"a"} {"label":"b"}`))
		r.ContentLength = -1
		r.Header.Set("Content-Type", "application/json")
	})
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)

	// Default.
	require.Equal(t, http.StatusNoContent, e.request(http.MethodPost, "/api/v1/accounts/"+second+"/default", nil).StatusCode)
	e.request(http.MethodGet, "/api/v1/accounts", nil).decode(t, &list)
	require.False(t, list.Accounts[0].IsDefault)
	require.True(t, list.Accounts[1].IsDefault)

	// Unknown and malformed IDs.
	for _, id := range []string{"zzzzzz", "bad.id", "A", "x%2Fy"} {
		for _, probe := range [][2]string{
			{http.MethodPatch, "/api/v1/accounts/" + id},
			{http.MethodPost, "/api/v1/accounts/" + id + "/default"},
			{http.MethodDelete, "/api/v1/accounts/" + id},
		} {
			var body any
			if probe[0] == http.MethodPatch {
				body = map[string]any{"label": "x"}
			}
			resp := e.request(probe[0], probe[1], body)
			require.Equal(t, http.StatusNotFound, resp.StatusCode, probe)
			require.Equal(t, "not_found", resp.errorCode(t), probe)
		}
	}

	// Remove.
	require.Equal(t, http.StatusNoContent, e.request(http.MethodDelete, "/api/v1/accounts/"+second, nil).StatusCode)
	e.request(http.MethodGet, "/api/v1/accounts", nil).decode(t, &list)
	require.Len(t, list.Accounts, 1)
	require.Equal(t, first, list.Accounts[0].ID)
	require.True(t, list.Accounts[0].IsDefault)
}

func TestRequestBodyIsBounded(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	id := e.mgr.AddAccount(core.AccountInfo{FirstName: "Ada"}, nil).ID()
	resp := e.request(http.MethodPatch, "/api/v1/accounts/"+id, map[string]any{"label": strings.Repeat("a", maxBodyBytes)})
	require.Equal(t, http.StatusRequestEntityTooLarge, resp.StatusCode)
	require.Equal(t, "too_large", resp.errorCode(t))
}

// TestLoginWithPhone walks the whole login: phone, wrong code, code, wrong
// password, password, done.
func TestLoginWithPhone(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	e.mgr.Password = "two-step"

	var st core.LoginStatus
	resp := e.request(http.MethodPost, "/api/v1/logins", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", resp.body)
	st = decodeAs[core.LoginStatus](t, resp)
	require.Equal(t, core.LoginStepStart, st.Step)
	require.NotEmpty(t, st.AccountID)
	base := "/api/v1/logins/" + st.AccountID

	// The login in progress is part of the state, the account is not yet.
	var state stateResponse
	e.request(http.MethodGet, "/api/v1/state", nil).decode(t, &state)
	require.Empty(t, state.Accounts)
	require.Len(t, state.Logins, 1)
	require.Equal(t, st.AccountID, state.Logins[0].AccountID)

	// A step that does not fit the state.
	resp = e.request(http.MethodPost, base+"/code", map[string]any{"code": "12345"})
	require.Equal(t, http.StatusConflict, resp.StatusCode)
	require.Equal(t, "login_state", resp.errorCode(t))

	// Malformed input never reaches Telegram.
	resp = e.request(http.MethodPost, base+"/phone", map[string]any{"phone": "  "})
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	require.Equal(t, "invalid_phone", resp.errorCode(t))

	// A recoverable mistake is a 200 with the error in the status.
	resp = e.request(http.MethodPost, base+"/phone", map[string]any{"phone": "123"})
	require.Equal(t, http.StatusOK, resp.StatusCode)
	st = decodeAs[core.LoginStatus](t, resp)
	require.Equal(t, core.LoginStepStart, st.Step)
	require.Equal(t, "PHONE_NUMBER_INVALID", st.ErrorCode)
	require.NotEmpty(t, st.Error)

	resp = e.request(http.MethodPost, base+"/phone", map[string]any{"phone": "+1 555 000 1111"})
	require.Equal(t, http.StatusOK, resp.StatusCode)
	st = decodeAs[core.LoginStatus](t, resp)
	require.Equal(t, core.LoginStepCode, st.Step)
	require.Equal(t, "15550001111", st.Phone)
	require.Equal(t, "app", st.CodeType)
	require.Equal(t, 5, st.CodeLength)
	require.Equal(t, "sms", st.NextCodeType)
	require.False(t, st.ResendAt.IsZero())
	require.Empty(t, st.ErrorCode)

	resp = e.request(http.MethodPost, base+"/code", map[string]any{"code": "00000"})
	require.Equal(t, http.StatusOK, resp.StatusCode)
	st = decodeAs[core.LoginStatus](t, resp)
	require.Equal(t, core.LoginStepCode, st.Step)
	require.Equal(t, "PHONE_CODE_INVALID", st.ErrorCode)

	resp = e.request(http.MethodPost, base+"/resend", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	st = decodeAs[core.LoginStatus](t, resp)
	require.Equal(t, "sms", st.CodeType)
	require.Empty(t, st.NextCodeType)

	resp = e.request(http.MethodPost, base+"/code", map[string]any{"code": " 12345 "})
	require.Equal(t, http.StatusOK, resp.StatusCode)
	st = decodeAs[core.LoginStatus](t, resp)
	require.Equal(t, core.LoginStepPassword, st.Step)
	require.Equal(t, "fake hint", st.PasswordHint)

	resp = e.request(http.MethodPost, base+"/password", map[string]any{"password": "nope"})
	require.Equal(t, http.StatusOK, resp.StatusCode)
	st = decodeAs[core.LoginStatus](t, resp)
	require.Equal(t, core.LoginStepPassword, st.Step)
	require.Equal(t, "PASSWORD_HASH_INVALID", st.ErrorCode)

	resp = e.request(http.MethodGet, base, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	st = decodeAs[core.LoginStatus](t, resp)
	require.Equal(t, core.LoginStepPassword, st.Step)

	resp = e.request(http.MethodPost, base+"/password", map[string]any{"password": "two-step"})
	require.Equal(t, http.StatusOK, resp.StatusCode)
	st = decodeAs[core.LoginStatus](t, resp)
	require.Equal(t, core.LoginStepDone, st.Step)
	require.NotNil(t, st.Account)
	require.Equal(t, core.StateReady, st.Account.State)
	require.Equal(t, "15550001111", st.Account.Phone)
	// The status never carries what the user typed.
	require.NotContains(t, string(resp.body), "two-step")

	e.request(http.MethodGet, "/api/v1/state", nil).decode(t, &state)
	require.Len(t, state.Accounts, 1)
	require.Empty(t, state.Logins, "a finished login is no longer in progress")
}

func TestLoginWithQR(t *testing.T) {
	e := newEnv(t)
	e.signIn()

	var st core.LoginStatus
	st = decodeAs[core.LoginStatus](t, e.request(http.MethodPost, "/api/v1/logins", map[string]any{}))
	base := "/api/v1/logins/" + st.AccountID

	// No QR code before the login is in QR mode.
	resp := e.request(http.MethodGet, base+"/qr.svg", nil)
	require.Equal(t, http.StatusConflict, resp.StatusCode)
	require.Equal(t, "login_state", resp.errorCode(t))

	resp = e.request(http.MethodPost, base+"/qr", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", resp.body)
	st = decodeAs[core.LoginStatus](t, resp)
	require.Equal(t, core.LoginStepQR, st.Step)
	require.True(t, strings.HasPrefix(st.QRURL, "tg://login?token="))
	require.False(t, st.QRExpires.IsZero())

	img := e.request(http.MethodGet, base+"/qr.svg", nil)
	require.Equal(t, http.StatusOK, img.StatusCode)
	require.Equal(t, "image/svg+xml", img.Header.Get("Content-Type"))
	require.Equal(t, "no-store", img.Header.Get("Cache-Control"))
	require.True(t, strings.HasPrefix(string(img.body), "<svg "))
	require.Contains(t, string(img.body), `fill="#fff"`)

	require.NoError(t, e.mgr.ScanQR(st.AccountID))
	resp = e.request(http.MethodGet, base, nil)
	st = decodeAs[core.LoginStatus](t, resp)
	require.Equal(t, core.LoginStepDone, st.Step)
	require.NotNil(t, st.Account)

	resp = e.request(http.MethodGet, base+"/qr.svg", nil)
	require.Equal(t, http.StatusConflict, resp.StatusCode)

	var list accountsResponse
	e.request(http.MethodGet, "/api/v1/accounts", nil).decode(t, &list)
	require.Len(t, list.Accounts, 1)
}

func TestLoginCancel(t *testing.T) {
	e := newEnv(t)
	e.signIn()

	var st core.LoginStatus
	st = decodeAs[core.LoginStatus](t, e.request(http.MethodPost, "/api/v1/logins", nil))
	base := "/api/v1/logins/" + st.AccountID

	require.Equal(t, http.StatusNoContent, e.request(http.MethodDelete, base, nil).StatusCode)
	// Canceling twice is fine; the login is gone.
	require.Equal(t, http.StatusNoContent, e.request(http.MethodDelete, base, nil).StatusCode)

	for _, probe := range [][2]string{
		{http.MethodGet, base}, {http.MethodPost, base + "/resend"}, {http.MethodPost, base + "/qr"}, {http.MethodGet, base + "/qr.svg"},
	} {
		resp := e.request(probe[0], probe[1], nil)
		require.Equal(t, http.StatusNotFound, resp.StatusCode, probe)
		require.Equal(t, "no_login", resp.errorCode(t), probe)
	}
	var state stateResponse
	e.request(http.MethodGet, "/api/v1/state", nil).decode(t, &state)
	require.Empty(t, state.Logins)
}

func TestLoginErrors(t *testing.T) {
	e := newEnv(t)
	e.signIn()

	// No Telegram API credentials.
	e.mgr.NoCredentials = true
	resp := e.request(http.MethodPost, "/api/v1/logins", nil)
	require.Equal(t, http.StatusConflict, resp.StatusCode)
	require.Equal(t, "no_credentials", resp.errorCode(t))
	e.mgr.NoCredentials = false

	// The account limit counts logins in progress.
	var pending core.LoginStatus
	e.request(http.MethodPost, "/api/v1/logins", nil).decode(t, &pending)
	var ids []string
	for range core.MaxAccounts - 1 {
		ids = append(ids, e.mgr.AddAccount(core.AccountInfo{FirstName: "A"}, nil).ID())
	}
	resp = e.request(http.MethodPost, "/api/v1/logins", nil)
	require.Equal(t, http.StatusConflict, resp.StatusCode)
	require.Equal(t, "account_limit", resp.errorCode(t))

	// Unknown account.
	resp = e.request(http.MethodPost, "/api/v1/logins", map[string]any{"account_id": "zzzzzz"})
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
	require.Equal(t, "not_found", resp.errorCode(t))
	resp = e.request(http.MethodPost, "/api/v1/logins", map[string]any{"account_id": "../x"})
	require.Equal(t, http.StatusNotFound, resp.StatusCode)

	// Signing an existing account in again does not need a free slot.
	acc, err := e.mgr.Account(ids[0])
	require.NoError(t, err)
	resp = e.request(http.MethodPost, "/api/v1/logins", map[string]any{"account_id": acc.ID()})
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", resp.body)
	var st core.LoginStatus
	st = decodeAs[core.LoginStatus](t, resp)
	require.Equal(t, acc.ID(), st.AccountID)

	var state stateResponse
	e.request(http.MethodGet, "/api/v1/state", nil).decode(t, &state)
	require.Len(t, state.Logins, 2)
}

func TestTokens(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	acc := e.mgr.AddAccount(core.AccountInfo{FirstName: "Ada"}, nil).ID()
	require.NoError(t, e.store.PutAccount(storeAccount(acc)))

	resp := e.request(http.MethodGet, "/api/v1/tokens", nil)
	require.JSONEq(t, `{"tokens":[]}`, string(resp.body))

	resp = e.request(http.MethodPost, "/api/v1/tokens", map[string]any{"name": "Claude Desktop", "access": "read", "accounts": []string{acc}})
	require.Equal(t, http.StatusCreated, resp.StatusCode, "body: %s", resp.body)
	var created core.TokenCreateResponse
	resp.decode(t, &created)
	require.True(t, strings.HasPrefix(created.Secret, store.TokenPrefix))
	require.Equal(t, core.AccessRead, created.Token.Access)
	require.Equal(t, []string{acc}, created.Token.Accounts)

	resp = e.request(http.MethodPost, "/api/v1/tokens", map[string]any{"name": "all", "access": "full"})
	require.Equal(t, http.StatusCreated, resp.StatusCode)

	// The secret is shown once: the list has only the prefix.
	resp = e.request(http.MethodGet, "/api/v1/tokens", nil)
	var list core.TokenListResponse
	resp.decode(t, &list)
	require.Len(t, list.Tokens, 2)
	require.Equal(t, created.Token.Prefix, list.Tokens[0].Prefix)
	require.NotContains(t, string(resp.body), created.Secret)

	for name, body := range map[string]map[string]any{
		"no name":         {"name": " ", "access": "read"},
		"unknown access":  {"name": "x", "access": "admin"},
		"unknown account": {"name": "x", "access": "read", "accounts": []string{"zzzzzz"}},
		"unknown field":   {"name": "x", "access": "read", "secret": "chosen"},
	} {
		resp := e.request(http.MethodPost, "/api/v1/tokens", body)
		require.Equal(t, http.StatusBadRequest, resp.StatusCode, name)
		require.Equal(t, "bad_request", resp.errorCode(t), name)
	}

	require.Equal(t, http.StatusNoContent, e.request(http.MethodDelete, "/api/v1/tokens/"+created.Token.ID, nil).StatusCode)
	_, ok := e.store.VerifyToken(created.Secret)
	require.False(t, ok)
	resp = e.request(http.MethodDelete, "/api/v1/tokens/"+created.Token.ID, nil)
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
	require.Equal(t, "not_found", resp.errorCode(t))
	require.Len(t, e.store.Tokens(), 1)
}

func TestSettings(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	const apiHash = "0123456789ABCDEF0123456789abcdef"

	var view settingsResponse
	view = decodeAs[settingsResponse](t, e.request(http.MethodGet, "/api/v1/settings", nil))
	require.Equal(t, settingsResponse{ListenEffective: "127.0.0.1:8484"}, view)

	// Credentials: api_hash is write-only.
	resp := e.request(http.MethodPatch, "/api/v1/settings", map[string]any{"api_id": 4242, "api_hash": " " + apiHash + " "})
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", resp.body)
	view = decodeAs[settingsResponse](t, resp)
	require.Equal(t, 4242, view.APIID)
	require.True(t, view.APIHashSet)
	require.True(t, view.CredentialsSet)
	require.False(t, view.RestartRequired)
	require.NotContains(t, strings.ToLower(string(resp.body)), strings.ToLower(apiHash))
	require.EqualValues(t, 1, e.mgr.reloads.Load(), "new credentials restart the Telegram clients")
	require.Equal(t, strings.ToLower(apiHash), e.store.Settings().APIHash)

	resp = e.request(http.MethodGet, "/api/v1/settings", nil)
	require.NotContains(t, strings.ToLower(string(resp.body)), strings.ToLower(apiHash))
	var state stateResponse
	e.request(http.MethodGet, "/api/v1/state", nil).decode(t, &state)
	require.True(t, state.Credentials.Set)

	// The proxy password is write-only too, and an unrelated update keeps
	// both secrets.
	resp = e.request(http.MethodPatch, "/api/v1/settings", map[string]any{"proxy": "socks5://user:s3cret@10.0.0.1:1080"})
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", resp.body)
	view = decodeAs[settingsResponse](t, resp)
	require.Equal(t, "socks5://user@10.0.0.1:1080", view.Proxy)
	require.True(t, view.ProxyPasswordSet)
	require.NotContains(t, string(resp.body), "s3cret")
	require.EqualValues(t, 2, e.mgr.reloads.Load())

	resp = e.request(http.MethodPatch, "/api/v1/settings", map[string]any{"public_url": "https://tg.example.com/"})
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", resp.body)
	view = decodeAs[settingsResponse](t, resp)
	require.Equal(t, "https://tg.example.com", view.PublicURL)
	require.Equal(t, "https://tg.example.com", view.PublicURLEffective)
	require.False(t, view.RestartRequired)
	require.EqualValues(t, 2, e.mgr.reloads.Load(), "the public URL does not concern Telegram")
	stored := e.store.Settings()
	require.Equal(t, strings.ToLower(apiHash), stored.APIHash)
	require.Equal(t, "socks5://user:s3cret@10.0.0.1:1080", stored.Proxy)

	// The listen address needs a restart.
	resp = e.request(http.MethodPatch, "/api/v1/settings", map[string]any{"listen": "0.0.0.0:9000"})
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", resp.body)
	view = decodeAs[settingsResponse](t, resp)
	require.True(t, view.RestartRequired)
	require.Equal(t, "0.0.0.0:9000", view.ListenEffective)

	// Invalid input changes nothing.
	for code, body := range map[string]map[string]any{
		"invalid_api_id":      {"api_id": -1},
		"invalid_api_hash":    {"api_hash": "not-a-hash"},
		"invalid_credentials": {"api_hash": ""},
		"invalid_proxy":       {"proxy": "http://10.0.0.1:8080"},
		"invalid_listen":      {"listen": "localhost"},
		"invalid_public_url":  {"public_url": "tg.example.com"},
		"bad_request":         {"test_dc": true},
	} {
		resp := e.request(http.MethodPatch, "/api/v1/settings", body)
		require.Equal(t, http.StatusBadRequest, resp.StatusCode, code)
		require.Equal(t, code, resp.errorCode(t))
	}
	for _, public := range []string{"https://tg.example.com/path", "https://user@tg.example.com", "ftp://tg.example.com", "https://tg.example.com?x=1"} {
		resp := e.request(http.MethodPatch, "/api/v1/settings", map[string]any{"public_url": public})
		require.Equal(t, "invalid_public_url", resp.errorCode(t), public)
	}
	for _, proxy := range []string{"socks5://10.0.0.1", "socks5://:1080", "socks5://10.0.0.1:0", "socks5://10.0.0.1:1080/x"} {
		resp := e.request(http.MethodPatch, "/api/v1/settings", map[string]any{"proxy": proxy})
		require.Equal(t, "invalid_proxy", resp.errorCode(t), proxy)
	}
	require.Equal(t, stored.APIHash, e.store.Settings().APIHash)
	require.Equal(t, stored.Proxy, e.store.Settings().Proxy)

	// Clearing.
	resp = e.request(http.MethodPatch, "/api/v1/settings", map[string]any{"api_id": 0, "api_hash": "", "proxy": "", "listen": "", "public_url": ""})
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", resp.body)
	view = decodeAs[settingsResponse](t, resp)
	require.Equal(t, settingsResponse{ListenEffective: "127.0.0.1:8484", RestartRequired: true}, view)
}

func TestRedactProxy(t *testing.T) {
	for in, want := range map[string]struct {
		out      string
		password bool
	}{
		"":                                 {"", false},
		"socks5://10.0.0.1:1080":           {"socks5://10.0.0.1:1080", false},
		"socks5://user@10.0.0.1:1080":      {"socks5://user@10.0.0.1:1080", false},
		"socks5://user:pw@10.0.0.1:1080":   {"socks5://user@10.0.0.1:1080", true},
		"socks5://user:p w@10.0.0.1:1080":  {"", false},
		"socks5://user:pw@10.0.0.1:port%%": {"", false},
	} {
		out, password := redactProxy(in)
		require.Equal(t, want.out, out, in)
		require.Equal(t, want.password, password, in)
		require.NotContains(t, out, "pw", in)
	}
}

func TestSettingsFromEnvironment(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	t.Setenv("TGMCP_LISTEN", "127.0.0.1:9999")
	t.Setenv("TGMCP_PUBLIC_URL", "https://env.example.com")

	resp := e.request(http.MethodPatch, "/api/v1/settings", map[string]any{"listen": "127.0.0.1:7000"})
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", resp.body)
	var view settingsResponse
	view = decodeAs[settingsResponse](t, resp)
	require.True(t, view.ListenFromEnv)
	require.Equal(t, "127.0.0.1:7000", view.Listen)
	require.Equal(t, "127.0.0.1:9999", view.ListenEffective)
	require.False(t, view.RestartRequired, "the environment wins: nothing changes on restart")
	require.True(t, view.PublicURLFromEnv)
	require.Equal(t, "https://env.example.com", view.PublicURLEffective)
}

func TestAdminPassword(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	other, otherKey, err := e.s.sessions.create(e.clock.Now())
	require.NoError(t, err)

	resp := e.request(http.MethodPut, "/api/v1/settings/password", map[string]any{"password": "short"})
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	require.Equal(t, "weak_password", resp.errorCode(t))
	require.False(t, e.store.HasAdminPassword())

	// The first password needs no current one.
	resp = e.request(http.MethodPut, "/api/v1/settings/password", map[string]any{"password": "long enough password"})
	require.Equal(t, http.StatusNoContent, resp.StatusCode, "body: %s", resp.body)
	require.True(t, e.store.CheckAdminPassword("long enough password"))

	// This browser stays signed in, the others are signed out.
	var state stateResponse
	e.request(http.MethodGet, "/api/v1/state", nil).decode(t, &state)
	require.True(t, state.AdminPasswordSet)
	got, _ := e.s.sessions.touch(other, otherKey, e.clock.Now())
	require.Equal(t, sessionNone, got)

	require.Equal(t, http.StatusNoContent, e.request(http.MethodDelete, "/api/v1/settings/password",
		map[string]any{"current_password": "long enough password"}).StatusCode)
	require.False(t, e.store.HasAdminPassword())
	require.Equal(t, http.StatusOK, e.request(http.MethodGet, "/api/v1/state", nil).StatusCode)
	// Removing what is not set needs nothing.
	require.Equal(t, http.StatusNoContent, e.request(http.MethodDelete, "/api/v1/settings/password", nil).StatusCode)
}

// A session must not be able to replace or remove the admin password
// silently: whoever holds a session for a while (a borrowed browser) would
// keep the way in after the owner signs everything out.
func TestAdminPasswordChangeNeedsTheCurrentOne(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	const current, next = "the current password", "the next password"
	require.NoError(t, e.store.SetAdminPassword(current))
	other, otherKey, err := e.s.sessions.create(e.clock.Now())
	require.NoError(t, err)

	for name, body := range map[string]map[string]any{
		"no current password":    {"password": next},
		"empty current password": {"password": next, "current_password": ""},
		"wrong current password": {"password": next, "current_password": "a wrong guess"},
		"the new one as current": {"password": next, "current_password": next},
	} {
		resp := e.request(http.MethodPut, "/api/v1/settings/password", body)
		require.Equal(t, http.StatusForbidden, resp.StatusCode, name)
		require.Equal(t, "invalid_current_password", resp.errorCode(t), name)
		e.clock.Advance(time.Minute) // not the rate limit
	}
	for name, body := range map[string]any{
		"no body":                nil,
		"empty object":           map[string]any{},
		"wrong current password": map[string]any{"current_password": "a wrong guess"},
	} {
		resp := e.request(http.MethodDelete, "/api/v1/settings/password", body)
		require.Equal(t, http.StatusForbidden, resp.StatusCode, name)
		require.Equal(t, "invalid_current_password", resp.errorCode(t), name)
		e.clock.Advance(time.Minute)
	}
	// Nothing changed: the password, this session, the other sessions.
	require.True(t, e.store.CheckAdminPassword(current))
	require.False(t, e.store.CheckAdminPassword(next))
	require.Equal(t, http.StatusOK, e.request(http.MethodGet, "/api/v1/state", nil).StatusCode,
		"a wrong current password is not the end of the session")
	got, _ := e.s.sessions.touch(other, otherKey, e.clock.Now())
	require.Equal(t, sessionValid, got)

	// A password too weak is refused before the current one is looked at.
	weak := e.request(http.MethodPut, "/api/v1/settings/password", map[string]any{"password": "short", "current_password": current})
	require.Equal(t, "weak_password", weak.errorCode(t))

	// With the current password both work.
	require.Equal(t, http.StatusNoContent, e.request(http.MethodPut, "/api/v1/settings/password",
		map[string]any{"password": next, "current_password": current}).StatusCode)
	require.True(t, e.store.CheckAdminPassword(next))
	require.Equal(t, http.StatusNoContent, e.request(http.MethodDelete, "/api/v1/settings/password",
		map[string]any{"current_password": next}).StatusCode)
	require.False(t, e.store.HasAdminPassword())
}

// Guessing the current password through the settings is limited like
// guessing it on the sign-in page.
func TestAdminPasswordChangeIsRateLimited(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	const current = "the current password"
	require.NoError(t, e.store.SetAdminPassword(current))

	for i := range passwordAttemptBurst {
		resp := e.request(http.MethodPut, "/api/v1/settings/password",
			map[string]any{"password": "the next password", "current_password": "a wrong guess"})
		require.Equal(t, http.StatusForbidden, resp.StatusCode, "attempt %d", i)
	}
	limited := e.request(http.MethodPut, "/api/v1/settings/password",
		map[string]any{"password": "the next password", "current_password": current})
	require.Equal(t, http.StatusTooManyRequests, limited.StatusCode)
	require.Equal(t, "rate_limited", limited.errorCode(t))
	limited = e.request(http.MethodDelete, "/api/v1/settings/password", map[string]any{"current_password": current})
	require.Equal(t, http.StatusTooManyRequests, limited.StatusCode)
	require.True(t, e.store.CheckAdminPassword(current))
}

func TestActivity(t *testing.T) {
	e := newEnv(t)
	e.signIn()

	resp := e.request(http.MethodGet, "/api/v1/activity", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.JSONEq(t, `{"entries":[]}`, string(resp.body))

	for i := range 5 {
		e.audit.Record(audit.Entry{Tool: "tool" + string(rune('a'+i)), Class: "read", Token: "stdio", OK: i != 2, DurationMS: int64(i)})
	}
	var activity activityResponse
	e.request(http.MethodGet, "/api/v1/activity?limit=3", nil).decode(t, &activity)
	require.Len(t, activity.Entries, 3)
	require.Equal(t, "toole", activity.Entries[0].Tool, "newest first")
	require.Equal(t, "toolc", activity.Entries[2].Tool)
	require.False(t, activity.Entries[2].OK)

	e.request(http.MethodGet, "/api/v1/activity?limit=100000", nil).decode(t, &activity)
	require.Len(t, activity.Entries, 5)
	require.Equal(t, http.StatusBadRequest, e.request(http.MethodGet, "/api/v1/activity?limit=x", nil).StatusCode)
}

func TestActivityWithoutAuditLog(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Audit = nil })
	e.signIn()
	resp := e.request(http.MethodGet, "/api/v1/activity", nil)
	require.JSONEq(t, `{"entries":[]}`, string(resp.body))
}

// eventStream is an open /api/v1/events stream.
type eventStream struct {
	lines  chan string
	cancel context.CancelFunc
}

// openEvents opens the event stream and waits until the server has
// subscribed, which it signals with the first comment.
func (e *env) openEvents() *eventStream {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	e.t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.srv.URL+"/api/v1/events", nil)
	require.NoError(e.t, err)
	req.Header.Set(sessionKeyHeader, e.key)
	resp, err := e.client.Do(req)
	require.NoError(e.t, err)
	require.Equal(e.t, http.StatusOK, resp.StatusCode)
	require.Equal(e.t, "text/event-stream", resp.Header.Get("Content-Type"))
	require.Equal(e.t, "no-store", resp.Header.Get("Cache-Control"))

	stream := &eventStream{lines: make(chan string, 64), cancel: cancel}
	go func() {
		defer resp.Body.Close()
		defer close(stream.lines)
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			stream.lines <- scanner.Text()
		}
	}()
	stream.expect(e.t, ": connected")
	return stream
}

// expect reads lines until one equals want.
func (s *eventStream) expect(t *testing.T, want string) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case line, ok := <-s.lines:
			require.True(t, ok, "the stream ended before %q", want)
			if line == want {
				return
			}
		case <-timeout:
			require.FailNow(t, "timed out", "waiting for %q", want)
		}
	}
}

func TestEvents(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	e.s.keepAlive = 20 * time.Millisecond
	stream := e.openEvents()

	id := e.mgr.AddAccount(core.AccountInfo{FirstName: "Ada"}, nil).ID()
	stream.expect(t, `data: {"kind":"account","account_id":"`+id+`"}`)

	var st core.LoginStatus
	st = decodeAs[core.LoginStatus](t, e.request(http.MethodPost, "/api/v1/logins", nil))
	stream.expect(t, `data: {"kind":"login","account_id":"`+st.AccountID+`"}`)

	stream.expect(t, ": keep-alive")

	// The stream is released when the browser goes away.
	require.EqualValues(t, 1, e.s.streams.Load())
	stream.cancel()
	require.Eventually(t, func() bool { return e.s.streams.Load() == 0 }, 5*time.Second, 5*time.Millisecond)
}

func TestEventStreamsAreBounded(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	e.s.streams.Store(maxEventStreams)
	resp := e.request(http.MethodGet, "/api/v1/events", nil)
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	require.Equal(t, "too_many_streams", resp.errorCode(t))
	require.EqualValues(t, maxEventStreams, e.s.streams.Load())
}

// closingManager closes its subscriptions on demand, like a manager that
// shuts down.
type closingManager struct {
	core.Manager
	cancels chan func()
}

func (m *closingManager) Subscribe() (<-chan core.Notification, func()) {
	events, cancel := m.Manager.Subscribe()
	m.cancels <- cancel
	return events, cancel
}

func TestEventsEndWhenTheManagerCloses(t *testing.T) {
	var manager *closingManager
	e := newEnv(t, func(d *Deps) {
		manager = &closingManager{Manager: d.Manager, cancels: make(chan func(), 1)}
		d.Manager = manager
	})
	e.signIn()
	stream := e.openEvents()
	(<-manager.cancels)()
	timeout := time.After(5 * time.Second)
	for open := true; open; {
		select {
		case _, open = <-stream.lines:
		case <-timeout:
			require.FailNow(t, "the stream stayed open after the subscription was closed")
		}
	}
	require.Eventually(t, func() bool { return e.s.streams.Load() == 0 }, 5*time.Second, 5*time.Millisecond)
}
