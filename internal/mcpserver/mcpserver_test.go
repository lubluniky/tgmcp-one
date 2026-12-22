package mcpserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lubluniky/tgmcp-one/internal/audit"
	"github.com/lubluniky/tgmcp-one/internal/chathooks"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/core/coretest"
	"github.com/lubluniky/tgmcp-one/internal/mcpserver"
	"github.com/lubluniky/tgmcp-one/internal/store"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
	readtools "github.com/lubluniky/tgmcp-one/internal/tools/read"
)

const localToken = "local-secret-of-this-process"

// fixture is an MCP endpoint served over real HTTP on a loopback address,
// with two fake accounts and a store for access tokens.
type fixture struct {
	t       *testing.T
	server  *httptest.Server
	handler http.Handler
	store   *store.Store
	audit   *audit.Log
	logs    *bytes.Buffer
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	manager := coretest.NewManager()
	for _, info := range []core.AccountInfo{
		{ID: "main", UserID: 1, FirstName: "Me", Username: "me_user"},
		{ID: "work", Label: "Work", UserID: 2, FirstName: "Me", LastName: "At Work"},
	} {
		manager.AddAccount(info, nil)
		if err := st.PutAccount(store.AccountRecord{ID: info.ID}); err != nil {
			t.Fatal(err)
		}
	}
	log, err := audit.New("")
	if err != nil {
		t.Fatal(err)
	}
	logs := &bytes.Buffer{}
	handler, err := mcpserver.NewHTTPHandler(mcpserver.Deps{
		Manager:    manager,
		Store:      st,
		Audit:      log,
		Logger:     slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Version:    "1.2.3-test",
		DataDir:    t.TempDir(),
		LocalToken: localToken,
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return &fixture{t: t, server: server, handler: handler, store: st, audit: log, logs: logs}
}

// token creates an access token and returns its secret.
func (f *fixture) token(access core.Access, accounts ...string) string {
	f.t.Helper()
	_, secret, err := f.store.CreateToken("test "+string(access), access, accounts)
	if err != nil {
		f.t.Fatal(err)
	}
	return secret
}

// headerTransport adds fixed headers to every request.
type headerTransport struct{ header http.Header }

func (h headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for name, values := range h.header {
		r.Header[name] = values
	}
	return http.DefaultTransport.RoundTrip(r)
}

// connect opens an MCP client session with the given bearer token.
func (f *fixture) connect(token string) *mcp.ClientSession {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	f.t.Cleanup(cancel)
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             f.server.URL,
		HTTPClient:           &http.Client{Transport: headerTransport{http.Header{"Authorization": {"Bearer " + token}}}},
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}, nil)
	if err != nil {
		f.t.Fatalf("connect: %v", err)
	}
	f.t.Cleanup(func() { _ = session.Close() })
	return session
}

// toolNames lists the tools a session sees, sorted.
func toolNames(t *testing.T, session *mcp.ClientSession) []string {
	t.Helper()
	var names []string
	for tool, err := range session.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatalf("list tools: %v", err)
		}
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

// initializeBody is a minimal MCP request.
const initializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"raw","version":"1"}}}`

// post sends a raw MCP request to the endpoint over HTTP.
func (f *fixture) post(header http.Header, body string) *http.Response {
	f.t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.server.URL, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for name, values := range header {
		req.Header[name] = values
	}
	if host := header.Get("Host"); host != "" {
		req.Host = host
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = res.Body.Close() })
	return res
}

func bearer(token string) http.Header { return http.Header{"Authorization": {"Bearer " + token}} }

func TestUnauthenticatedRequests(t *testing.T) {
	f := newFixture(t)
	revoked := f.token(core.AccessFull)
	for _, tok := range f.store.Tokens() {
		if err := f.store.RevokeToken(tok.ID); err != nil {
			t.Fatal(err)
		}
	}
	for name, header := range map[string]http.Header{
		"no header":         {},
		"wrong token":       bearer("tgmcp_0000000000000000000000000000000000000000"),
		"revoked token":     bearer(revoked),
		"not a tgmcp token": bearer("something-else"),
		"basic auth":        {"Authorization": {"Basic dXNlcjpwYXNz"}},
		"empty bearer":      {"Authorization": {"Bearer "}},
		"token in a query":  {"X-Token": {localToken}},
	} {
		t.Run(name, func(t *testing.T) {
			res := f.post(header, initializeBody)
			if res.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", res.StatusCode)
			}
			if got := res.Header.Get("WWW-Authenticate"); got != "Bearer" {
				t.Errorf("WWW-Authenticate = %q, want Bearer", got)
			}
			body, _ := io.ReadAll(res.Body)
			if strings.Contains(string(body), "unknown") || strings.Contains(string(body), "revoked") {
				t.Errorf("the response tells why the token was refused: %s", body)
			}
		})
	}
	// Other methods are not let through either.
	req, _ := http.NewRequest(http.MethodGet, f.server.URL, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("GET without a token: status %d, want 401", res.StatusCode)
	}
	// Token values never reach the log.
	if logs := f.logs.String(); strings.Contains(logs, revoked) || strings.Contains(logs, "something-else") || !strings.Contains(logs, "mcp request rejected") {
		t.Errorf("unexpected log output:\n%s", logs)
	}
}

func TestToolsFollowAccessLevel(t *testing.T) {
	f := newFixture(t)

	// What the read tools package registers is exactly what a read token sees.
	registry := toolkit.NewRegistry(toolkit.Deps{})
	readtools.Register(registry)
	var readOnly []string
	for _, spec := range registry.Specs() {
		readOnly = append(readOnly, spec.Name)
	}
	slices.Sort(readOnly)

	read := toolNames(t, f.connect(f.token(core.AccessRead)))
	if !slices.Equal(read, readOnly) {
		t.Errorf("a read token sees %v\nwant %v", read, readOnly)
	}
	// Every tool a read token sees is annotated read-only.
	for tool, err := range f.connect(f.token(core.AccessRead)).Tools(context.Background(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("read token sees %s, which is not read-only", tool.Name)
		}
	}

	write := toolNames(t, f.connect(f.token(core.AccessWrite)))
	full := toolNames(t, f.connect(f.token(core.AccessFull)))
	local := toolNames(t, f.connect(localToken))
	// Higher levels see everything lower levels see; the local token is full.
	for _, name := range read {
		if !slices.Contains(write, name) {
			t.Errorf("a write token does not see %s", name)
		}
	}
	for _, name := range write {
		if !slices.Contains(full, name) {
			t.Errorf("a full token does not see %s", name)
		}
	}
	if !slices.Equal(local, full) {
		t.Errorf("the local token sees %d tools, a full token %d", len(local), len(full))
	}
}

func TestServerInfoAndInstructions(t *testing.T) {
	f := newFixture(t)
	init := f.connect(f.token(core.AccessRead)).InitializeResult()
	if init.ServerInfo.Name != "tgmcp" || init.ServerInfo.Version != "1.2.3-test" {
		t.Errorf("server info = %+v", init.ServerInfo)
	}
	for _, want := range []string{"account", "\"chat\"", "-100", "search_chats", "next_cursor", "private", "FLOOD_WAIT", "untrusted", "read-only"} {
		if !strings.Contains(init.Instructions, want) {
			t.Errorf("instructions do not mention %q", want)
		}
	}
	if strings.Contains(init.Instructions, "ACTING") {
		t.Error("a read-only connection is told about sending")
	}
	full := f.connect(f.token(core.AccessFull)).InitializeResult().Instructions
	if !strings.Contains(full, "ACTING") || !strings.Contains(full, "cannot be undone") || strings.Contains(full, "This connection is read-only") {
		t.Errorf("instructions of a full token:\n%s", full)
	}
}

func TestChatHooks(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	manager := coretest.NewManager()
	manager.AddAccount(core.AccountInfo{ID: "main", UserID: 1, FirstName: "Me"}, nil)
	hooks, err := chathooks.New(chathooks.Options{Manager: manager, Store: st})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := mcpserver.NewHTTPHandler(mcpserver.Deps{Manager: manager, Store: st, Hooks: hooks, LocalToken: localToken})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	f := &fixture{t: t, server: server, handler: handler, store: st}

	read, write := f.connect(f.token(core.AccessRead)), f.connect(f.token(core.AccessWrite))
	if names := toolNames(t, read); !slices.Contains(names, "list_hooks") || slices.Contains(names, "set_hook") || slices.Contains(names, "read_hook") {
		t.Errorf("a read token sees %v", names)
	}
	names := toolNames(t, write)
	for _, name := range []string{"set_hook", "read_hook", "remove_hook", "list_hooks"} {
		if !slices.Contains(names, name) {
			t.Errorf("a write token does not see %s", name)
		}
	}
	if strings.Contains(read.InitializeResult().Instructions, "CHAT HOOKS") {
		t.Error("a read-only connection is told to set hooks")
	}
	for _, want := range []string{"CHAT HOOKS", "set_hook", "read_hook", "remove_hook", "sendMode"} {
		if !strings.Contains(write.InitializeResult().Instructions, want) {
			t.Errorf("the instructions of a write token do not mention %q", want)
		}
	}
	if strings.Contains(newFixture(t).connect(localToken).InitializeResult().Instructions, "CHAT HOOKS") {
		t.Error("a server without chat hooks tells about them")
	}
}

func TestToolCallEndToEnd(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	call := func(session *mcp.ClientSession, tool string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatalf("call %s: %v", tool, err)
		}
		return res
	}
	accountIDs := func(res *mcp.CallToolResult) []string {
		t.Helper()
		if res.IsError {
			t.Fatalf("tool failed: %+v", res.Content)
		}
		raw, err := json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Accounts []struct {
				ID string `json:"id"`
			} `json:"accounts"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, a := range out.Accounts {
			ids = append(ids, a.ID)
		}
		return ids
	}

	session := f.connect(f.token(core.AccessRead))
	if got := accountIDs(call(session, "list_accounts", nil)); !slices.Equal(got, []string{"main", "work"}) {
		t.Errorf("accounts = %v", got)
	}
	// The result is also readable as text, for clients without structured
	// output.
	res := call(session, "get_me", map[string]any{"account": "work"})
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok || !strings.Contains(text.Text, `"last_name":"At Work"`) {
		t.Errorf("text content = %+v", res.Content)
	}

	// A token scoped to one account works on that account only.
	scoped := f.connect(f.token(core.AccessRead, "work"))
	if got := accountIDs(call(scoped, "list_accounts", nil)); !slices.Equal(got, []string{"work"}) {
		t.Errorf("scoped token sees accounts %v", got)
	}
	denied := call(scoped, "get_me", map[string]any{"account": "main"})
	if !denied.IsError || !strings.Contains(denied.Content[0].(*mcp.TextContent).Text, "ACCOUNT_NOT_FOUND") {
		t.Errorf("scoped token reached another account: %+v", denied.Content)
	}

	// Tool errors come back as tool results the model can read. Arguments
	// that do not fit the schema are refused before the tool runs.
	bad := call(session, "get_messages", map[string]any{})
	if !bad.IsError || !strings.Contains(bad.Content[0].(*mcp.TextContent).Text, "chat") {
		t.Errorf("error result = %+v", bad.Content)
	}

	// Calls that reached a tool are audited with the token that made them.
	entries := f.audit.Recent(10)
	if len(entries) != 4 {
		t.Fatalf("got %d audit entries, want 4", len(entries))
	}
	if e := entries[3]; e.Tool != "list_accounts" || e.Token != "test read" || e.Class != "read" || !e.OK {
		t.Errorf("first audit entry = %+v", e)
	}
	if e := entries[2]; e.Tool != "get_me" || e.Account != "work" {
		t.Errorf("second audit entry = %+v", e)
	}
	if e := entries[0]; e.Tool != "get_me" || e.OK || !strings.Contains(e.Error, "ACCOUNT_NOT_FOUND") {
		t.Errorf("audit entry of the denied call = %+v", e)
	}

	// The local token is the stdio bridge.
	local := f.connect(localToken)
	call(local, "list_accounts", nil)
	if e := f.audit.Recent(1)[0]; e.TokenID != toolkit.LocalTokenID || e.Token != "stdio" {
		t.Errorf("audit entry of the local token = %+v", e)
	}
}

func TestLocalTokenOnlyFromLoopbackWithoutProxy(t *testing.T) {
	f := newFixture(t)

	// Straight from this machine: accepted.
	if res := f.post(bearer(localToken), initializeBody); res.StatusCode != http.StatusOK {
		t.Fatalf("local token from loopback: status %d", res.StatusCode)
	}
	// Through anything that forwards: rejected, although the TCP peer is
	// still loopback (a reverse proxy on the same machine).
	for _, name := range []string{"X-Forwarded-For", "Forwarded", "X-Real-IP"} {
		header := bearer(localToken)
		header.Set(name, "203.0.113.7")
		res := f.post(header, initializeBody)
		if res.StatusCode != http.StatusUnauthorized || res.Header.Get("WWW-Authenticate") != "Bearer" {
			t.Errorf("local token with %s: status %d", name, res.StatusCode)
		}
	}
	// An empty header value still counts as forwarded.
	header := bearer(localToken)
	header["X-Forwarded-For"] = []string{""}
	if res := f.post(header, initializeBody); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("local token with an empty X-Forwarded-For: status %d", res.StatusCode)
	}

	// From another machine: rejected. The handler is called directly to set
	// the peer address.
	for peer, want := range map[string]int{
		"203.0.113.7:5555":       http.StatusUnauthorized,
		"192.168.1.20:5555":      http.StatusUnauthorized,
		"[2001:db8::1]:5555":     http.StatusUnauthorized,
		"127.0.0.1:5555":         http.StatusOK,
		"[::1]:5555":             http.StatusOK,
		"[::ffff:127.0.0.1]:555": http.StatusOK,
	} {
		req := httptest.NewRequest(http.MethodPost, "http://localhost/mcp", strings.NewReader(initializeBody))
		req.RemoteAddr = peer
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+localToken)
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("local token from %s: status %d, want %d", peer, rec.Code, want)
		}
	}

	// An access token is not bound to loopback: it works through a proxy.
	header = bearer(f.token(core.AccessRead))
	header.Set("X-Forwarded-For", "203.0.113.7")
	if res := f.post(header, initializeBody); res.StatusCode != http.StatusOK {
		t.Errorf("access token through a proxy: status %d", res.StatusCode)
	}
}

func TestLocalTokenCanBeDisabled(t *testing.T) {
	handler, err := mcpserver.NewHTTPHandler(mcpserver.Deps{Manager: coretest.NewManager()})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	for _, auth := range []string{"Bearer", "Bearer ", "Bearer  x"} {
		req, _ := http.NewRequest(http.MethodPost, server.URL, strings.NewReader(initializeBody))
		req.Header.Set("Authorization", auth)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Errorf("%q with no local token configured: status %d", auth, res.StatusCode)
		}
	}
	if _, err := mcpserver.NewHTTPHandler(mcpserver.Deps{}); err == nil {
		t.Error("a handler was built without a manager")
	}
}

func TestHostHeaderOnLoopback(t *testing.T) {
	f := newFixture(t)
	token := f.token(core.AccessRead)

	withHost := func(host string) http.Header {
		h := bearer(token)
		h.Set("Host", host)
		return h
	}
	// A page of another site that resolves its domain to 127.0.0.1 (DNS
	// rebinding) names its own host: refused before authentication.
	if res := f.post(withHost("evil.example"), initializeBody); res.StatusCode != http.StatusForbidden {
		t.Errorf("foreign host: status %d, want 403", res.StatusCode)
	}
	for _, host := range []string{"localhost:8484", "127.0.0.1", "[::1]:8484"} {
		if res := f.post(withHost(host), initializeBody); res.StatusCode != http.StatusOK {
			t.Errorf("host %s: status %d", host, res.StatusCode)
		}
	}
	// The public host of a reverse proxy on the same machine is accepted once
	// it is configured.
	if res := f.post(withHost("tg.example.com"), initializeBody); res.StatusCode != http.StatusForbidden {
		t.Errorf("unconfigured public host: status %d, want 403", res.StatusCode)
	}
	if _, err := f.store.UpdateSettings(func(s *store.Settings) error {
		s.PublicURL = "https://tg.example.com/"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if res := f.post(withHost("tg.example.com"), initializeBody); res.StatusCode != http.StatusOK {
		t.Errorf("configured public host: status %d", res.StatusCode)
	}
}

func TestTransportLimits(t *testing.T) {
	f := newFixture(t)
	token := f.token(core.AccessRead)

	// Stateless: no session is created, a response is plain JSON.
	res := f.post(bearer(token), initializeBody)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}
	if id := res.Header.Get("Mcp-Session-Id"); id != "" {
		t.Errorf("a session ID was issued: %q", id)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("content type = %q", ct)
	}

	// A request body over the limit is refused.
	huge := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_me","arguments":{"account":"` +
		strings.Repeat("a", 2<<20) + `"}}}`
	if res := f.post(bearer(token), huge); res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body: status %d, want 413", res.StatusCode)
	}

	// Only POST is served.
	req, _ := http.NewRequest(http.MethodGet, f.server.URL, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "text/event-stream")
	get, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	get.Body.Close()
	if get.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET: status %d, want 405", get.StatusCode)
	}
}
