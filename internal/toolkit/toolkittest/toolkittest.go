// Package toolkittest helps testing MCP tools: it wires a toolkit.Registry to
// a fake Telegram account (internal/core/coretest) whose API is a tgmock
// mock, and calls tools the way an MCP client does — through a real MCP
// server, so argument validation, access control, error translation, the
// audit log and output schema validation all run.
//
//	env := toolkittest.New(t, readtools.Register)
//	env.Seed([]tg.UserClass{alice}, nil)
//	env.Mock.ExpectCall(&tg.MessagesGetHistoryRequest{...}).ThenResult(&tg.MessagesMessages{...})
//	res := env.Call("get_messages", map[string]any{"chat": "100"})
//	var out struct{ Messages []toolkit.Message `json:"messages"` }
//	res.Decode(&out)
//
// Nothing here talks to Telegram or touches the real data directory.
package toolkittest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgmock"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lubluniky/tgmcp-one/internal/audit"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/core/coretest"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// SelfID is the Telegram user ID of the default fake account.
const SelfID int64 = 777000001

// callTimeout bounds one tool call made by a test.
const callTimeout = 30 * time.Second

// schemas caches the JSON schemas of tool arguments and results across the
// servers the tests create (one per call), as the daemon does.
var schemas = mcp.NewSchemaCache()

// Env is a test environment: a registry with the tools under test and one
// ready fake account, the default one.
type Env struct {
	// Manager is the fake account manager. Add more accounts with AddAccount.
	Manager *coretest.Manager
	// Account is the default account: ID "main", user SelfID, @me_user.
	Account *coretest.Account
	// Mock scripts the Telegram API of Account: every request a tool makes
	// must be expected, in order. Unexpected requests fail the test.
	Mock *tgmock.Mock
	// Registry holds the registered tools.
	Registry *toolkit.Registry
	// Audit is the in-memory audit log the tools write to.
	Audit *audit.Log
	// DataDir is a temporary data directory (toolkit.Deps.DataDir).
	DataDir string

	t testing.TB
}

// New returns an environment with the tools added by the register functions,
// e.g. readtools.Register.
func New(t testing.TB, register ...func(*toolkit.Registry)) *Env {
	t.Helper()
	log, err := audit.New("")
	if err != nil {
		t.Fatalf("toolkittest: open audit log: %v", err)
	}
	e := &Env{
		Manager: coretest.NewManager(),
		Audit:   log,
		DataDir: t.TempDir(),
		t:       t,
	}
	e.Account, e.Mock = e.AddAccount(core.AccountInfo{
		ID:        "main",
		UserID:    SelfID,
		FirstName: "Me",
		Username:  "me_user",
		Phone:     "15550000001",
	})
	e.Registry = toolkit.NewRegistry(toolkit.Deps{
		Manager: e.Manager,
		Audit:   e.Audit,
		DataDir: e.DataDir,
	})
	for _, fn := range register {
		fn(e.Registry)
	}
	return e
}

// AddAccount adds a ready fake account with its own API mock. The first
// account added is the default one. The account's download directory is
// removed when the test ends.
func (e *Env) AddAccount(info core.AccountInfo) (*coretest.Account, *tgmock.Mock) {
	e.t.Helper()
	mock := tgmock.New(e.t)
	acc := e.Manager.AddAccount(info, &invoker{t: e.t, mock: mock})
	e.t.Cleanup(func() {
		// coretest creates the directory lazily, outside t.TempDir.
		if dir := acc.DownloadDir(); dir != "" && dir != os.TempDir() {
			_ = os.RemoveAll(dir)
		}
	})
	return acc, mock
}

// invoker guards the mock: a request nobody expected fails the test and
// returns an error instead of crashing inside tgmock.
type invoker struct {
	t    testing.TB
	mock *tgmock.Mock
}

func (i *invoker) Invoke(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
	if i.mock.AllWereMet() {
		i.t.Errorf("toolkittest: unexpected Telegram request %T: %+v", input, input)
		return errors.New("toolkittest: unexpected Telegram request")
	}
	return i.mock.Invoke(ctx, input, output)
}

// Seed stores users and chats in the peer cache of the default account, as if
// Telegram had already sent them, so that tools can resolve them by chat ID or
// @username without a request. Use SeedAccount for other accounts.
func (e *Env) Seed(users []tg.UserClass, chats []tg.ChatClass) {
	e.t.Helper()
	e.SeedAccount(e.Account, users, chats)
}

// SeedAccount is Seed for the given account.
func (e *Env) SeedAccount(acc *coretest.Account, users []tg.UserClass, chats []tg.ChatClass) {
	e.t.Helper()
	if err := acc.Peers().Apply(context.Background(), users, chats); err != nil {
		e.t.Fatalf("toolkittest: seed peers: %v", err)
	}
}

// LocalPrincipal is the caller used by Call: the local stdio bridge, with
// full access to every account.
func LocalPrincipal() toolkit.Principal {
	return toolkit.Principal{TokenID: toolkit.LocalTokenID, Name: "stdio", Access: core.AccessFull}
}

// Call calls a tool as the local principal (full access, all accounts).
//
// args are the tool arguments: a JSON document as a string, []byte or
// json.RawMessage, or any value that marshals to a JSON object (a map, the
// tool's input struct); nil means no arguments.
func (e *Env) Call(tool string, args any) *Result {
	e.t.Helper()
	return e.CallAs(LocalPrincipal(), tool, args)
}

// CallAs calls a tool as the given principal. Calling a tool the principal
// may not see (or that does not exist) fails the test: use Tools to assert
// visibility.
func (e *Env) CallAs(p toolkit.Principal, tool string, args any) *Result {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	session := e.connect(ctx, p)
	raw, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: e.arguments(args)})
	if err != nil {
		e.t.Fatalf("toolkittest: call %s: %v", tool, err)
	}
	res := &Result{Raw: raw, IsError: raw.IsError, t: e.t}
	for _, c := range raw.Content {
		if text, ok := c.(*mcp.TextContent); ok {
			res.Text = text.Text
			break
		}
	}
	if raw.StructuredContent != nil {
		data, err := json.Marshal(raw.StructuredContent)
		if err != nil {
			e.t.Fatalf("toolkittest: encode structured content of %s: %v", tool, err)
		}
		res.JSON = data
	}
	return res
}

// Tools lists the names of the tools the principal can see.
func (e *Env) Tools(p toolkit.Principal) []string {
	e.t.Helper()
	var names []string
	for _, tool := range e.ToolDefinitions(p) {
		names = append(names, tool.Name)
	}
	return names
}

// ToolDefinitions lists the MCP definitions (name, description, schemas,
// annotations) of the tools the principal can see.
func (e *Env) ToolDefinitions(p toolkit.Principal) []*mcp.Tool {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	session := e.connect(ctx, p)
	var tools []*mcp.Tool
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			e.t.Fatalf("toolkittest: list tools: %v", err)
		}
		tools = append(tools, tool)
	}
	return tools
}

// connect starts an MCP server with the tools of the principal and returns a
// client session to it. Both ends are closed when the test ends.
func (e *Env) connect(ctx context.Context, p toolkit.Principal) *mcp.ClientSession {
	e.t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "tgmcp-test", Version: "test"}, &mcp.ServerOptions{SchemaCache: schemas})
	e.Registry.Install(server, p)
	serverSide, clientSide := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverSide, nil)
	if err != nil {
		e.t.Fatalf("toolkittest: start server: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "toolkittest", Version: "test"}, nil)
	session, err := client.Connect(ctx, clientSide, nil)
	if err != nil {
		e.t.Fatalf("toolkittest: connect client: %v", err)
	}
	e.t.Cleanup(func() {
		_ = session.Close()
		_ = serverSession.Wait()
	})
	return session
}

// arguments converts the args of Call to what the MCP client sends.
func (e *Env) arguments(args any) any {
	e.t.Helper()
	var raw []byte
	switch v := args.(type) {
	case nil:
		return map[string]any{}
	case string:
		raw = []byte(v)
	case []byte:
		raw = v
	case json.RawMessage:
		raw = v
	default:
		return args
	}
	if strings.TrimSpace(string(raw)) == "" {
		return map[string]any{}
	}
	if !json.Valid(raw) {
		e.t.Fatalf("toolkittest: tool arguments are not valid JSON: %s", raw)
	}
	return json.RawMessage(raw)
}

// Result is the outcome of a tool call.
type Result struct {
	// IsError reports that the tool returned an error; Text is its message.
	IsError bool
	// Text is the first text block of the result: the error message, or the
	// JSON rendering of the output.
	Text string
	// JSON is the structured output; empty when the tool failed.
	JSON json.RawMessage
	// Raw is the complete MCP result, with all content blocks.
	Raw *mcp.CallToolResult

	t testing.TB
}

// Decode unmarshals the structured output into v, failing the test if the
// tool returned an error.
func (r *Result) Decode(v any) {
	r.t.Helper()
	r.RequireOK()
	if err := json.Unmarshal(r.JSON, v); err != nil {
		r.t.Fatalf("toolkittest: decode tool output: %v\n%s", err, r.JSON)
	}
}

// RequireOK fails the test if the tool returned an error.
func (r *Result) RequireOK() {
	r.t.Helper()
	if r.IsError {
		r.t.Fatalf("toolkittest: tool returned an error: %s", r.Text)
	}
}

// RequireError fails the test unless the tool returned an error whose message
// contains every given substring. It returns the message.
func (r *Result) RequireError(contains ...string) string {
	r.t.Helper()
	if !r.IsError {
		r.t.Fatalf("toolkittest: tool succeeded, an error was expected; output: %s", r.JSON)
	}
	for _, want := range contains {
		if !strings.Contains(r.Text, want) {
			r.t.Fatalf("toolkittest: tool error %q does not contain %q", r.Text, want)
		}
	}
	return r.Text
}

// Images returns the image blocks attached to the result.
func (r *Result) Images() []*mcp.ImageContent {
	var out []*mcp.ImageContent
	for _, c := range r.Raw.Content {
		if img, ok := c.(*mcp.ImageContent); ok {
			out = append(out, img)
		}
	}
	return out
}
