package mcpserver_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lubluniky/tgmcp-one/internal/audit"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/core/coretest"
	"github.com/lubluniky/tgmcp-one/internal/mcpserver"
	"github.com/lubluniky/tgmcp-one/internal/store"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
	readtools "github.com/lubluniky/tgmcp-one/internal/tools/read"
	writetools "github.com/lubluniky/tgmcp-one/internal/tools/write"
)

// countingInvoker counts the Telegram requests made on an account and fails
// each of them: the authorization tests only ask whether a request was made.
type countingInvoker struct{ calls atomic.Int64 }

func (c *countingInvoker) Invoke(context.Context, bin.Encoder, bin.Decoder) error {
	c.calls.Add(1)
	return errors.New("authz test: no Telegram here")
}

// authzFixture is the real MCP endpoint over two accounts whose Telegram
// requests are counted: "main" and "work".
type authzFixture struct {
	*fixture
	main, work *countingInvoker
	workAcc    *coretest.Account
	specs      []toolkit.Spec
}

func newAuthzFixture(t *testing.T) *authzFixture {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	f := &authzFixture{main: &countingInvoker{}, work: &countingInvoker{}}
	manager := coretest.NewManager()
	manager.AddAccount(core.AccountInfo{ID: "main", UserID: 1001, FirstName: "Me", Username: "me_user", Phone: "15550001"}, f.main)
	f.workAcc = manager.AddAccount(core.AccountInfo{ID: "work", Label: "Office", UserID: 1002, FirstName: "Me", Username: "work_user", Phone: "15550002"}, f.work)
	for _, id := range []string{"main", "work"} {
		if err := st.PutAccount(store.AccountRecord{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	log, err := audit.New("")
	if err != nil {
		t.Fatal(err)
	}
	handler, err := mcpserver.NewHTTPHandler(mcpserver.Deps{
		Manager:    manager,
		Store:      st,
		Audit:      log,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		Version:    "authz-test",
		DataDir:    t.TempDir(),
		LocalToken: localToken,
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	f.fixture = &fixture{t: t, server: server, handler: handler, store: st, audit: log}

	registry := toolkit.NewRegistry(toolkit.Deps{})
	readtools.Register(registry)
	writetools.Register(registry)
	f.specs = registry.Specs()
	return f
}

// sampleValue makes a value that satisfies a JSON schema of a tool argument.
func sampleValue(name string, schema map[string]any) any {
	kind, _ := schema["type"].(string)
	if kinds, ok := schema["type"].([]any); ok {
		for _, k := range kinds {
			if s, _ := k.(string); s != "" && s != "null" {
				kind = s
			}
		}
	}
	if enum, ok := schema["enum"].([]any); ok && len(enum) > 0 {
		return enum[0]
	}
	switch kind {
	case "integer", "number":
		return 1
	case "boolean":
		return true
	case "array":
		items, _ := schema["items"].(map[string]any)
		return []any{sampleValue(name, items)}
	case "object":
		out := map[string]any{}
		props, _ := schema["properties"].(map[string]any)
		for key, prop := range props {
			if p, ok := prop.(map[string]any); ok {
				out[key] = sampleValue(key, p)
			}
		}
		return out
	}
	if name == "chat" || name == "from_chat" || name == "to_chat" || name == "user" {
		return "me"
	}
	return "1"
}

// sampleArguments fills every argument of a tool with a plausible value, so
// that a call passes the schema and reaches the handler, and names the
// account to act on.
func sampleArguments(t *testing.T, tool *mcp.Tool, account string) map[string]any {
	t.Helper()
	raw, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	args, _ := sampleValue("", schema).(map[string]any)
	if args == nil {
		args = map[string]any{}
	}
	if _, ok := args["account"]; ok {
		args["account"] = account
	}
	return args
}

func resultText(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if text, ok := c.(*mcp.TextContent); ok {
			b.WriteString(text.Text)
		}
	}
	return b.String()
}

func toolsOf(t *testing.T, session *mcp.ClientSession) map[string]*mcp.Tool {
	t.Helper()
	out := map[string]*mcp.Tool{}
	for tool, err := range session.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatalf("list tools: %v", err)
		}
		out[tool.Name] = tool
	}
	return out
}

// A token must not be able to call a tool above its level even when it names
// the tool itself instead of taking it from the list.
func TestTokensCannotCallToolsAboveTheirLevel(t *testing.T) {
	f := newAuthzFixture(t)
	all := toolsOf(t, f.connect(localToken))
	if len(all) != len(f.specs) {
		t.Fatalf("the local token sees %d tools, the registry has %d", len(all), len(f.specs))
	}

	for _, level := range []core.Access{core.AccessRead, core.AccessWrite} {
		session := f.connect(f.token(level))
		for _, spec := range f.specs {
			if level.Allows(spec.Class) {
				continue
			}
			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
				Name: spec.Name, Arguments: sampleArguments(t, all[spec.Name], "main"),
			})
			if err == nil && !res.IsError {
				t.Errorf("a %s token called the %s tool %s", level, spec.Class, spec.Name)
			}
		}
	}
	if n := f.main.calls.Load() + f.work.calls.Load(); n != 0 {
		t.Errorf("%d Telegram requests were made by tools above the token's level", n)
	}
}

// The read-only switch of an account holds for every tool that is not of the
// read class, also for a full token and for the local stdio bridge, and
// before anything is sent to Telegram.
func TestReadOnlyAccountRefusesEveryChangingTool(t *testing.T) {
	f := newAuthzFixture(t)
	f.workAcc.Update(func(info *core.AccountInfo) { info.ReadOnly = true })

	for name, token := range map[string]string{"full token": f.token(core.AccessFull), "local token": localToken} {
		session := f.connect(token)
		tools := toolsOf(t, session)
		for _, spec := range f.specs {
			if spec.Class == core.ClassRead {
				continue
			}
			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
				Name: spec.Name, Arguments: sampleArguments(t, tools[spec.Name], "work"),
			})
			if err != nil {
				t.Errorf("%s, %s: %v", name, spec.Name, err)
				continue
			}
			if !res.IsError || !strings.Contains(resultText(res), "read-only") {
				t.Errorf("%s: %s on a read-only account answered %q (error: %v)", name, spec.Name, resultText(res), res.IsError)
			}
		}
	}
	if n := f.work.calls.Load(); n != 0 {
		t.Errorf("%d Telegram requests were made on the read-only account", n)
	}
}

// A token limited to one account reaches no other account, whatever name of
// it the caller uses, with any tool.
func TestScopedTokenReachesNoOtherAccount(t *testing.T) {
	f := newAuthzFixture(t)
	session := f.connect(f.token(core.AccessFull, "main"))
	tools := toolsOf(t, session)

	// What a call answers for an account that does not exist: an account
	// outside the scope must look exactly the same.
	const missing = "no-such-account"
	unknown := map[string]string{}
	for _, spec := range f.specs {
		args := sampleArguments(t, tools[spec.Name], missing)
		if _, ok := args["account"]; !ok {
			continue // list_accounts: checked below
		}
		res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: spec.Name, Arguments: args})
		if err != nil || !res.IsError {
			t.Fatalf("%s on a missing account: %v %v", spec.Name, err, res)
		}
		unknown[spec.Name] = resultText(res)
	}

	for _, ref := range []string{"work", "WORK", "Office", "@work_user", "work_user", "+15550002", "15550002", "1002", " work "} {
		for _, spec := range f.specs {
			want, ok := unknown[spec.Name]
			if !ok {
				continue
			}
			args := sampleArguments(t, tools[spec.Name], ref)
			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: spec.Name, Arguments: args})
			if err != nil {
				t.Errorf("%s as %q: %v", spec.Name, ref, err)
				continue
			}
			if !res.IsError {
				t.Errorf("%s reached the account outside the token's scope as %q: %s", spec.Name, ref, resultText(res))
				continue
			}
			if got := resultText(res); got != strings.ReplaceAll(want, missing, ref) {
				t.Errorf("%s as %q tells an account outside the scope from a missing one:\n got: %s\nwant: %s",
					spec.Name, ref, got, strings.ReplaceAll(want, missing, ref))
			}
		}
	}
	if n := f.work.calls.Load(); n != 0 {
		t.Errorf("%d Telegram requests were made on the account outside the token's scope", n)
	}

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_accounts", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("list_accounts: %v %v", err, res)
	}
	if text := resultText(res); strings.Contains(text, "work") || strings.Contains(text, "Office") || !strings.Contains(text, "main") {
		t.Errorf("list_accounts of a scoped token: %s", text)
	}

	// Without an account argument the token acts on its own account, also
	// when another one is the default.
	scopedToWork := f.connect(f.token(core.AccessRead, "work"))
	before := f.main.calls.Load()
	res, err = scopedToWork.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_me", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("get_me: %v %v", err, res)
	}
	if text := resultText(res); !strings.Contains(text, "work_user") || strings.Contains(text, "me_user\"") {
		t.Errorf("get_me of a token limited to work: %s", text)
	}
	if f.main.calls.Load() != before {
		t.Error("a token limited to work made requests on main")
	}
}

// Rejected requests need no token, so they must not be able to grow the log
// of the daemon without bound: the log is not rotated while it runs.
func TestRejectedRequestsDoNotFloodTheLog(t *testing.T) {
	f := newFixture(t)
	const requests = 300
	for range requests {
		res := f.post(nil, initializeBody)
		if res.StatusCode != 401 {
			t.Fatalf("status = %d, want 401", res.StatusCode)
		}
		_ = res.Body.Close()
	}
	lines := strings.Count(f.logs.String(), "mcp request rejected")
	if lines == 0 {
		t.Error("rejected requests are not logged at all")
	}
	if lines > 50 {
		t.Errorf("%d requests without a token wrote %d log lines", requests, lines)
	}

	// The flood must not hide the one line that matters: the local token
	// presented through a proxy, which means that it has leaked.
	res := f.post(http.Header{"Authorization": {"Bearer " + localToken}, "X-Forwarded-For": {"203.0.113.9"}}, initializeBody)
	if res.StatusCode != 401 {
		t.Fatalf("status = %d, want 401", res.StatusCode)
	}
	if !strings.Contains(f.logs.String(), "local token used from a non-loopback peer or through a proxy") {
		t.Error("the misuse of the local token is not logged after a flood of rejected requests")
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

// A tool call may run for minutes, so the endpoint lifts the write deadline of
// the server, but only for a caller it has authenticated: a request without a
// valid token keeps the deadline, or anybody could hold connections forever
// by not reading the answers.
func TestWriteDeadlineIsLiftedOnlyForAuthenticatedCallers(t *testing.T) {
	f := newFixture(t)
	serve := func(header http.Header) *deadlineRecorder {
		req := httptest.NewRequest(http.MethodPost, f.server.URL, strings.NewReader(initializeBody))
		req.RemoteAddr = "127.0.0.1:40000"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		for name, values := range header {
			req.Header[name] = values
		}
		rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		f.handler.ServeHTTP(rec, req)
		return rec
	}

	for name, header := range map[string]http.Header{
		"no token":                  {},
		"unknown token":             bearer("tgmcp_0000000000000000000000000000000000000000"),
		"local token through proxy": {"Authorization": {"Bearer " + localToken}, "X-Forwarded-For": {"203.0.113.9"}},
	} {
		rec := serve(header)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", name, rec.Code)
		}
		if len(rec.deadlines) != 0 {
			t.Errorf("%s: the write deadline was changed for an unauthenticated request: %v", name, rec.deadlines)
		}
	}

	for name, token := range map[string]string{"access token": f.token(core.AccessRead), "local token": localToken} {
		rec := serve(bearer(token))
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status %d, want 200: %s", name, rec.Code, rec.Body)
		}
		if len(rec.deadlines) != 1 || !rec.deadlines[0].IsZero() {
			t.Errorf("%s: write deadlines set = %v, want the deadline lifted once", name, rec.deadlines)
		}
	}
}
