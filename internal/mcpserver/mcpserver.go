// Package mcpserver assembles the MCP server: it installs the tools for the
// authenticated caller and serves the Streamable HTTP transport, protected by
// bearer tokens.
package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/time/rate"

	"github.com/lubluniky/tgmcp-one/internal/audit"
	"github.com/lubluniky/tgmcp-one/internal/chathooks"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/store"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
	readtools "github.com/lubluniky/tgmcp-one/internal/tools/read"
	writetools "github.com/lubluniky/tgmcp-one/internal/tools/write"
	"github.com/lubluniky/tgmcp-one/plugins/commands"
)

// Deps are the dependencies of the MCP endpoint.
type Deps struct {
	Commands *commands.Service
	// Hooks are the chat hooks. Nil leaves their tools out.
	Hooks   *chathooks.Service
	Manager core.Manager
	// Store verifies access tokens (store.VerifyToken).
	Store  *store.Store
	Audit  *audit.Log
	Logger *slog.Logger
	// Version is the tgmcp version reported to MCP clients.
	Version string
	// DataDir is the tgmcp data directory (config.Paths.Home), passed to
	// toolkit.Deps.DataDir.
	DataDir string
	// LocalToken is a per-process secret. A request that presents it as the
	// bearer token is the local stdio bridge: it is trusted with full access
	// to all accounts, like the owner of the data directory: its principal
	// has TokenID toolkit.LocalTokenID. It is accepted only from a loopback
	// peer without forwarding headers. Empty disables it.
	LocalToken string
}

// ServerName is the name the MCP server reports to clients.
const ServerName = "tgmcp"

// maxRequestBody limits the body of a request to the MCP endpoint. Tool
// arguments are small: the largest is the text of a message.
const maxRequestBody = 1 << 20

// NewHTTPHandler returns the handler of the MCP endpoint, to be mounted at
// /mcp. Every request must carry "Authorization: Bearer <token>", where the
// token is an access token from the store or Deps.LocalToken.
//
// The endpoint speaks Streamable HTTP in stateless mode and answers with
// plain JSON: there are no sessions and no server-initiated messages, so a
// restart of the daemon is invisible to clients. Each request gets an MCP
// server that holds only the tools its token may call.
//
// FROZEN SIGNATURE: the daemon wires the application through this function.
func NewHTTPHandler(d Deps) (http.Handler, error) {
	if d.Manager == nil {
		return nil, errors.New("mcpserver: Deps.Manager is required")
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	registry := toolkit.NewRegistry(toolkit.Deps{
		Manager: d.Manager,
		Audit:   d.Audit,
		Logger:  d.Logger,
		DataDir: d.DataDir,
	})
	readtools.Register(registry)
	writetools.Register(registry)
	if d.Commands != nil {
		d.Commands.Register(registry)
	}
	if d.Hooks != nil {
		d.Hooks.Register(registry)
	}

	e := &endpoint{
		deps:      d,
		registry:  registry,
		schemas:   mcp.NewSchemaCache(),
		hosts:     newHostPolicy(d.Store),
		sdkLogger: slog.New(minLevelHandler{Handler: d.Logger.Handler(), min: slog.LevelWarn}),
	}
	e.rejections.First, e.rejections.Interval = rejectionLogFirst, rejectionLogInterval
	e.localMisuse.First, e.localMisuse.Interval = rejectionLogFirst, rejectionLogInterval
	// Tool schemas are inferred when a tool is installed, and a type that has
	// no schema panics. Install everything once now, so that such a bug stops
	// the daemon at startup instead of failing every request.
	if err := e.checkTools(); err != nil {
		return nil, err
	}

	transport := mcp.NewStreamableHTTPHandler(e.serverFor, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		JSONResponse:                 true,
		Logger:                       e.sdkLogger,
		MaxRequestBodyBytes:          maxRequestBody,
		PropagateRequestCancellation: true,
		// The SDK's own protection accepts only loopback Host names, which
		// breaks a reverse proxy on the same machine. hostPolicy does the
		// same check with the configured public host allowed.
		DisableLocalhostProtection: true,
	})
	return e.hosts.middleware(e.authenticate(transport)), nil
}

// endpoint is the state shared by all requests.
type endpoint struct {
	deps     Deps
	registry *toolkit.Registry
	// schemas caches the JSON schemas of the tools: a server is built for
	// every request, and inferring them each time would be wasteful.
	schemas *mcp.SchemaCache
	hosts   *hostPolicy
	// sdkLogger is the logger given to the MCP SDK. In stateless mode the SDK
	// logs a session being connected and disconnected at INFO for every single
	// request, which would drown the daemon log: only its warnings and errors
	// are kept.
	sdkLogger *slog.Logger
	// rejections limits the log lines about rejected requests. Such requests
	// need no token, and the log of the daemon is not rotated while it runs:
	// one line each would let anybody who reaches the port fill the disk.
	rejections rate.Sometimes
	// localMisuse limits, separately, the lines about the local token being
	// presented from elsewhere: only a holder of that token can cause them,
	// and they are the one sign that it has leaked, so requests without a
	// token must not be able to crowd them out.
	localMisuse rate.Sometimes
}

// Rejected requests are logged for the first few, then at most once per
// interval.
const (
	rejectionLogFirst    = 10
	rejectionLogInterval = time.Second
)

// minLevelHandler drops log records below a minimum level.
type minLevelHandler struct {
	slog.Handler
	min slog.Level
}

// Enabled implements slog.Handler.
func (h minLevelHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= h.min && h.Handler.Enabled(ctx, level)
}

// WithAttrs implements slog.Handler, keeping the minimum level.
func (h minLevelHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return minLevelHandler{Handler: h.Handler.WithAttrs(attrs), min: h.min}
}

// WithGroup implements slog.Handler, keeping the minimum level.
func (h minLevelHandler) WithGroup(name string) slog.Handler {
	return minLevelHandler{Handler: h.Handler.WithGroup(name), min: h.min}
}

// checkTools installs every tool into a throwaway server and reports a tool
// whose input or output type has no JSON schema.
func (e *endpoint) checkTools() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("mcpserver: invalid tool definition: %v", r)
		}
	}()
	e.newServer(toolkit.Principal{TokenID: toolkit.LocalTokenID, Name: "startup check", Access: core.AccessFull})
	return nil
}

// newServer builds the MCP server for one caller: only the tools the
// principal may call are installed, so the model never sees the others.
func (e *endpoint) newServer(p toolkit.Principal) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{
		Name:    ServerName,
		Title:   "Telegram (tgmcp)",
		Version: e.deps.Version,
	}, &mcp.ServerOptions{
		Instructions: instructions(p, e.deps.Hooks != nil),
		Logger:       e.sdkLogger,
		SchemaCache:  e.schemas,
		// Stateless: no log messages and no list-changed notifications.
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
	e.registry.Install(server, p)
	return server
}

// request is the per-request state put into the context by authenticate.
type request struct {
	principal toolkit.Principal
	once      sync.Once
	server    *mcp.Server
}

type requestKey struct{}

// serverFor returns the MCP server of an authenticated request. The transport
// asks for it more than once per request; it is built on the first call.
func (e *endpoint) serverFor(r *http.Request) *mcp.Server {
	req, ok := r.Context().Value(requestKey{}).(*request)
	if !ok {
		// Unreachable behind authenticate; without a principal there is no
		// server, and the transport answers 400.
		return nil
	}
	req.once.Do(func() { req.server = e.newServer(req.principal) })
	return req.server
}

// authenticate lets through only requests with a valid bearer token and
// attaches the caller's principal.
func (e *endpoint) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := e.principal(r)
		if err != nil {
			// The reason goes to the log only; token values never do.
			limit := &e.rejections
			if errors.Is(err, errLocalNotDirect) {
				limit = &e.localMisuse
			}
			limit.Do(func() {
				e.deps.Logger.Warn("mcp request rejected", "reason", err.Error(), "remote", r.RemoteAddr)
			})
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "Unauthorized: send a tgmcp access token as \"Authorization: Bearer <token>\".", http.StatusUnauthorized)
			return
		}
		// A tool call may run for minutes before its answer is written: lift
		// the write deadline of the server, now that the caller is known. An
		// unauthenticated request keeps it.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		ctx := context.WithValue(r.Context(), requestKey{}, &request{principal: p})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
