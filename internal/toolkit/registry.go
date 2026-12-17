package toolkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/gotd/td/telegram/peers"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lubluniky/tgmcp-one/internal/audit"
	"github.com/lubluniky/tgmcp-one/internal/core"
)

// Principal is the authenticated caller of the MCP endpoint.
type Principal struct {
	// TokenID and Name identify the access token ("local"/"stdio" for the
	// local stdio bridge).
	TokenID string
	Name    string
	// Access is what the caller may do.
	Access core.Access
	// Accounts restricts the caller to these account IDs; empty means all.
	Accounts []string
}

// LocalTokenID is the Principal.TokenID of the local stdio bridge: the caller
// is a process of the owner of the data directory, on the same machine.
const LocalTokenID = "local"

// Deps are the dependencies of tools.
type Deps struct {
	Manager core.Manager
	Audit   *audit.Log
	Logger  *slog.Logger
	// DataDir is the tgmcp data directory (config.Paths.Home). Tools must never
	// read or send files from it, except from the download directory of the
	// account a call acts on.
	DataDir string
}

// Spec describes a tool.
type Spec struct {
	// LocalOnly hides tools from all HTTP tokens.
	LocalOnly bool
	// Name is the MCP tool name: snake_case, verb first, e.g. "send_message".
	Name string
	// Title is a short human-readable name, e.g. "Send message".
	Title string
	// Description tells the model what the tool does, when to use it and what
	// it returns.
	Description string
	// Class is the side-effect class. It drives access control and the MCP
	// readOnlyHint/destructiveHint annotations.
	Class core.ToolClass
	// Idempotent marks tools that can be repeated with the same arguments
	// without additional effect.
	Idempotent bool
	// Timeout bounds one call of the tool; zero means DefaultCallTimeout. Set
	// it for tools that are known to be quick or slow: a tight bound for
	// plain requests, a generous one for transfers of large files.
	Timeout time.Duration
}

// DefaultCallTimeout bounds a tool call whose Spec sets no Timeout. The
// context passed to the handler is canceled when it expires, because the
// transport does not always tie it to the lifetime of the HTTP request. It
// is generous, so that it only stops calls that hang; file transfers that
// can take longer set their own Spec.Timeout.
const DefaultCallTimeout = 10 * time.Minute

func (s Spec) timeout() time.Duration {
	if s.Timeout > 0 {
		return s.Timeout
	}
	return DefaultCallTimeout
}

// Handler implements a tool. In must be a struct (its JSON schema is inferred,
// with property descriptions from `jsonschema:"..."` tags); Out is the
// structured result, typically a struct.
//
// An error returned by the handler is shown to the model as a tool error, so
// it must say what went wrong and, if possible, how to fix it. Use UserError
// for errors caused by the arguments; Telegram RPC errors are translated by
// TranslateError automatically.
type Handler[In, Out any] func(ctx context.Context, c *Call, in In) (Out, error)

// Registry collects tools.
type Registry struct {
	deps  Deps
	tools []registered
	// calls bounds the calls in progress per access token.
	calls *callLimiter
}

// MaxConcurrentCalls is how many tool calls one access token may have in
// progress at a time. It bounds what a single token can cost: every call holds
// a goroutine, may wait for Telegram (wait_for_messages blocks for up to a
// minute) and spends the request budget of the account.
const MaxConcurrentCalls = 8

// callLimiter counts the tool calls in progress per access token.
type callLimiter struct {
	mu     sync.Mutex
	active map[string]int
}

// acquire reserves a slot for a call of the token. It reports false if the
// token already has MaxConcurrentCalls calls in progress.
func (l *callLimiter) acquire(tokenID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active[tokenID] >= MaxConcurrentCalls {
		return false
	}
	l.active[tokenID]++
	return true
}

// release frees the slot reserved by acquire.
func (l *callLimiter) release(tokenID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active[tokenID] <= 1 {
		delete(l.active, tokenID)
		return
	}
	l.active[tokenID]--
}

type registered struct {
	spec    Spec
	install func(s *mcp.Server, p Principal)
}

// NewRegistry returns an empty registry.
func NewRegistry(d Deps) *Registry {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	return &Registry{deps: d, calls: &callLimiter{active: map[string]int{}}}
}

// Register adds a tool to the registry. It panics on an invalid or duplicate
// spec, which is a programming error.
func Register[In, Out any](r *Registry, spec Spec, h Handler[In, Out]) {
	if spec.Name == "" || spec.Description == "" {
		panic("toolkit: tool must have a name and a description")
	}
	switch spec.Class {
	case core.ClassRead, core.ClassWrite, core.ClassDestructive:
	default:
		panic(fmt.Sprintf("toolkit: tool %q has invalid class %q", spec.Name, spec.Class))
	}
	if slices.ContainsFunc(r.tools, func(t registered) bool { return t.spec.Name == spec.Name }) {
		panic(fmt.Sprintf("toolkit: duplicate tool %q", spec.Name))
	}
	deps, calls := r.deps, r.calls
	r.tools = append(r.tools, registered{
		spec: spec,
		install: func(s *mcp.Server, p Principal) {
			mcp.AddTool(s, toolDefinition(spec), func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
				c := &Call{Principal: p, Tool: spec, deps: deps}
				start := time.Now()
				if !calls.acquire(p.TokenID) {
					// Nothing was started, so this is not an uncertain outcome
					// even for a tool that sends.
					var zero Out
					err := UserError("this access token already has %d tool calls in progress, which is the limit: "+
						"wait for one of them to finish, then call %s again. Nothing was done by this call (BUSY).",
						MaxConcurrentCalls, spec.Name)
					deps.Audit.Record(audit.Entry{
						Time:    start.UTC(),
						Tool:    spec.Name,
						Class:   string(spec.Class),
						Token:   p.Name,
						TokenID: p.TokenID,
						Error:   err.Error(),
					})
					return nil, zero, err
				}
				defer calls.release(p.TokenID)
				ctx, cancel := context.WithTimeout(ctx, spec.timeout())
				defer cancel()
				out, err := run(ctx, c, h, in)
				var res *mcp.CallToolResult
				if err == nil {
					res, err = c.result(out)
				}
				if err != nil {
					err = TranslateError(err)
					if spec.Class != core.ClassRead && !spec.Idempotent {
						err = uncertainOutcome(err)
					}
				}
				entry := audit.Entry{
					Time:       start.UTC(),
					Tool:       spec.Name,
					Class:      string(spec.Class),
					Token:      p.Name,
					TokenID:    p.TokenID,
					Account:    c.account,
					Target:     c.target,
					OK:         err == nil,
					DurationMS: time.Since(start).Milliseconds(),
				}
				if err != nil {
					entry.Error = err.Error()
				}
				deps.Audit.Record(entry)
				return res, out, err
			})
		},
	})
}

// run calls the handler, turning a panic into an error: a bug in one tool
// must not take the daemon down with every Telegram session.
func run[In, Out any](ctx context.Context, c *Call, h Handler[In, Out], in In) (out Out, err error) {
	defer func() {
		if r := recover(); r != nil {
			c.deps.Logger.Error("tool panicked", "tool", c.Tool.Name, "panic", r, "stack", string(debug.Stack()))
			err = fmt.Errorf("internal error in tool %q: the call was aborted, details are in the tgmcp log", c.Tool.Name)
		}
	}()
	return h(ctx, c, in)
}

func toolDefinition(spec Spec) *mcp.Tool {
	ann := &mcp.ToolAnnotations{
		Title:          spec.Title,
		ReadOnlyHint:   spec.Class == core.ClassRead,
		IdempotentHint: spec.Idempotent,
	}
	destructive := spec.Class == core.ClassDestructive
	ann.DestructiveHint = &destructive
	// Every tool talks to Telegram: an open world of external entities.
	openWorld := true
	ann.OpenWorldHint = &openWorld
	return &mcp.Tool{
		Name:        spec.Name,
		Title:       spec.Title,
		Description: spec.Description,
		Annotations: ann,
	}
}

// Specs lists the registered tools in registration order.
func (r *Registry) Specs() []Spec {
	out := make([]Spec, len(r.tools))
	for i, t := range r.tools {
		out[i] = t.spec
	}
	return out
}

// Install adds to the server every tool the principal may call. Tools above
// the principal's access level are not installed at all, so the model does
// not see them.
func (r *Registry) Install(s *mcp.Server, p Principal) {
	for _, t := range r.tools {
		if (!t.spec.LocalOnly || p.TokenID == LocalTokenID) && p.Access.Allows(t.spec.Class) {
			t.install(s, p)
		}
	}
}

// Call is the context of one tool invocation.
type Call struct {
	// Principal is the caller.
	Principal Principal
	// Tool is the spec of the tool being called.
	Tool Spec

	deps    Deps
	account string
	target  string
	content []mcp.Content
}

// MaxImageBytes is the largest image AttachImage accepts. Images are sent
// base64-encoded inside the tool result, so they must stay small.
const MaxImageBytes = 4 << 20

// AttachImage adds an image to the result of the call, next to the structured
// output, so that a model with vision can look at it. mimeType is e.g.
// "image/jpeg"; data is the raw file content, at most MaxImageBytes.
func (c *Call) AttachImage(mimeType string, data []byte) error {
	if len(data) > MaxImageBytes {
		return fmt.Errorf("image of %d bytes exceeds the limit of %d bytes for inline content", len(data), MaxImageBytes)
	}
	c.content = append(c.content, &mcp.ImageContent{MIMEType: mimeType, Data: data})
	return nil
}

// result builds the MCP result of a successful call. Without attachments it
// is nil and the SDK renders the structured output on its own. With
// attachments the output comes first as JSON text, so that clients which only
// read the unstructured content still get it, followed by the attachments.
func (c *Call) result(out any) (*mcp.CallToolResult, error) {
	if len(c.content) == 0 {
		return nil, nil
	}
	text, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("encode tool output: %w", err)
	}
	content := make([]mcp.Content, 0, len(c.content)+1)
	content = append(content, &mcp.TextContent{Text: string(text)})
	return &mcp.CallToolResult{Content: append(content, c.content...)}, nil
}

// Manager returns the account manager.
func (c *Call) Manager() core.Manager { return c.deps.Manager }

// DataDir returns the tgmcp data directory, see Deps.DataDir.
func (c *Call) DataDir() string { return c.deps.DataDir }

// IsLocal reports whether the caller is the local stdio bridge, i.e. a process
// that already runs on this machine as the owner of the data directory.
// Remote callers (access tokens over HTTP) must not be given access to the
// local file system beyond the downloads and upload directories.
func (c *Call) IsLocal() bool { return c.Principal.TokenID == LocalTokenID }

// Logger returns the logger.
func (c *Call) Logger() *slog.Logger { return c.deps.Logger }

// SetTarget records, for the audit log, a short description of what the call
// acts on, e.g. a chat ID. Never pass message texts.
func (c *Call) SetTarget(target string) { c.target = target }

// Account resolves the account a tool acts on and enforces access rules:
//
//   - the account must be allowed for the principal;
//   - the account must be ready (signed in);
//   - a read-only account rejects every tool that is not of the read class.
//
// An empty ref selects the default account, restricted to the accounts the
// principal may use.
func (c *Call) Account(ref string) (core.Account, error) {
	acc, err := c.resolveAccount(ref)
	if err != nil {
		return nil, err
	}
	c.account = acc.ID()
	if err := acc.Ready(); err != nil {
		return nil, err
	}
	if c.Tool.Class != core.ClassRead && acc.Info().ReadOnly {
		return nil, UserError("account %q is read-only: tool %q is not allowed on it. "+
			"The owner can change this in the tgmcp settings.", acc.Info().DisplayName(), c.Tool.Name)
	}
	return acc, nil
}

func (c *Call) resolveAccount(ref string) (core.Account, error) {
	allowed := c.Principal.Accounts
	if ref == "" && len(allowed) > 0 {
		// The default account, if this token may use it; otherwise the only
		// account it may use.
		if def, err := c.deps.Manager.Account(""); err == nil && slices.Contains(allowed, def.ID()) {
			return def, nil
		}
		if len(allowed) == 1 {
			// The manager also matches labels and usernames: make sure the
			// account it found is the allowed one, not another account that
			// happens to be named like its ID.
			acc, err := c.deps.Manager.Account(allowed[0])
			if err != nil || acc.ID() != allowed[0] {
				return nil, fmt.Errorf("%w: the account of this access token is not available", core.ErrAccountNotFound)
			}
			return acc, nil
		}
		return nil, UserError("this access token can use several accounts: pass the \"account\" argument. " +
			"Call list_accounts to see them.")
	}
	acc, err := c.deps.Manager.Account(ref)
	if err != nil {
		if len(allowed) > 0 && errors.Is(err, core.ErrAmbiguousAccount) {
			// "Matches several accounts" would tell a scoped token about
			// accounts it may not see.
			return nil, fmt.Errorf("%w: %q", core.ErrAccountNotFound, ref)
		}
		return nil, err
	}
	if len(allowed) > 0 && !slices.Contains(allowed, acc.ID()) {
		// Do not reveal whether the account exists.
		return nil, fmt.Errorf("%w: %q", core.ErrAccountNotFound, ref)
	}
	return acc, nil
}

// AllowsAccount reports whether the principal may see the account. Tools that
// list accounts use it to filter.
func (c *Call) AllowsAccount(id string) bool {
	return len(c.Principal.Accounts) == 0 || slices.Contains(c.Principal.Accounts, id)
}

// Peer resolves a chat reference on the account (see core.Account.ResolvePeer)
// and records it as the audit target.
func (c *Call) Peer(ctx context.Context, acc core.Account, ref string) (peers.Peer, error) {
	if ref == "" {
		return nil, UserError("chat is required: pass a chat ID from list_chats, an @username, a phone number, or \"me\"")
	}
	p, err := acc.ResolvePeer(ctx, ref)
	if err != nil {
		return nil, err
	}
	c.target = fmt.Sprintf("%d", int64(p.TDLibPeerID()))
	return p, nil
}
