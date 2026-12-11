package bridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

const (
	testToken = "local-token"
	// recvTimeout bounds every wait of a test, so that the failure this
	// package exists to prevent — a response that never comes — fails the test
	// instead of hanging it.
	recvTimeout = 10 * time.Second
)

// rpc is a decoded JSON-RPC message as seen by the stdio client.
type rpc struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// harness runs a bridge and plays the stdio client.
type harness struct {
	t      *testing.T
	in     *io.PipeWriter
	cancel context.CancelFunc
	done   chan error

	mu      sync.Mutex
	pending []rpc
	arrived chan struct{}
	closed  chan struct{}
	raw     []string
}

// startBridge runs a bridge against the endpoint. tune may adjust the relay
// before it starts.
func startBridge(t *testing.T, opts Options, tune func(*relay)) *harness {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	h := &harness{
		t:       t,
		in:      inW,
		cancel:  cancel,
		done:    make(chan error, 1),
		arrived: make(chan struct{}, 1),
		closed:  make(chan struct{}),
	}
	opts.In, opts.Out = inR, outW
	if opts.Token == "" {
		opts.Token = testToken
	}
	r := newRelay(opts)
	if tune != nil {
		tune(r)
	}
	go func() {
		h.done <- r.run(ctx, opts.In)
		outW.Close()
	}()
	go func() {
		defer close(h.closed)
		br := bufio.NewReader(outR)
		for {
			line, err := br.ReadString('\n')
			if line != "" {
				h.record(line)
			}
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		inW.Close()
		select {
		case <-h.closed:
		case <-time.After(recvTimeout):
			t.Error("the bridge did not stop")
		}
		h.requireCleanOutput()
	})
	return h
}

func (h *harness) record(line string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.raw = append(h.raw, line)
	var msg rpc
	if err := json.Unmarshal([]byte(line), &msg); err == nil {
		h.pending = append(h.pending, msg)
	}
	select {
	case h.arrived <- struct{}{}:
	default:
	}
}

// requireCleanOutput checks the invariant of the stdio transport: the output
// holds nothing but JSON-RPC messages, one per line.
func (h *harness) requireCleanOutput() {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, line := range h.raw {
		if !strings.HasSuffix(line, "\n") || strings.Count(line, "\n") != 1 {
			h.t.Errorf("output is not newline-delimited: %q", line)
			continue
		}
		var value any
		if err := json.Unmarshal([]byte(line), &value); err != nil {
			h.t.Errorf("output line is not JSON: %q", line)
			continue
		}
		items, isBatch := value.([]any)
		if !isBatch {
			items = []any{value}
		}
		for _, item := range items {
			obj, ok := item.(map[string]any)
			if !ok || obj["jsonrpc"] != "2.0" {
				h.t.Errorf("output line is not a JSON-RPC message: %q", line)
			}
		}
	}
}

func (h *harness) send(format string, args ...any) {
	h.t.Helper()
	line := format
	if len(args) > 0 {
		line = fmt.Sprintf(format, args...)
	}
	_, err := io.WriteString(h.in, line+"\n")
	require.NoError(h.t, err)
}

// next returns the first message that matches, removing it from the queue,
// and fails the test if none arrives in time.
func (h *harness) next(what string, match func(rpc) bool) rpc {
	h.t.Helper()
	deadline := time.After(recvTimeout)
	for {
		h.mu.Lock()
		for i, msg := range h.pending {
			if match(msg) {
				h.pending = append(h.pending[:i], h.pending[i+1:]...)
				h.mu.Unlock()
				return msg
			}
		}
		h.mu.Unlock()
		select {
		case <-h.arrived:
		case <-h.closed:
			h.t.Fatalf("the bridge stopped without %s", what)
		case <-deadline:
			h.t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// response waits for the response with the given ID, written as in JSON.
func (h *harness) response(id string) rpc {
	h.t.Helper()
	return h.next("the response to request "+id, func(m rpc) bool {
		return m.Method == "" && string(m.ID) == id
	})
}

// requireNoOutput checks that nothing else was written.
func (h *harness) requireNoOutput() {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	require.Empty(h.t, h.pending, "unexpected output")
}

// wait closes the input and returns the result of Run.
func (h *harness) wait() error {
	h.t.Helper()
	h.in.Close()
	select {
	case err := <-h.done:
		<-h.closed
		return err
	case <-time.After(recvTimeout):
		h.t.Fatal("the bridge did not stop after its input was closed")
		return nil
	}
}

// daemon is a test MCP endpoint: the real SDK handler in stateless mode, as
// the tgmcp daemon serves it, behind bearer authentication.
type daemon struct {
	*httptest.Server
	token atomic.Value // string

	mu       sync.Mutex
	requests []*http.Request
	// canceled receives a value for every "wait" tool call whose context
	// ended.
	canceled chan struct{}
	// stop ends the "wait" tool calls that are still running when the test
	// is over.
	stop chan struct{}
}

type textArgs struct {
	Text string `json:"text"`
}

type waitArgs struct {
	Millis int `json:"millis"`
}

func newDaemon(t *testing.T) *daemon {
	t.Helper()
	d := &daemon{canceled: make(chan struct{}, 16), stop: make(chan struct{})}
	d.token.Store(testToken)

	server := mcp.NewServer(&mcp.Implementation{Name: "bridge-test", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "returns its input"},
		func(_ context.Context, _ *mcp.CallToolRequest, in textArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: in.Text}}}, nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "wait", Description: "answers after a delay"},
		func(ctx context.Context, _ *mcp.CallToolRequest, in waitArgs) (*mcp.CallToolResult, any, error) {
			select {
			case <-time.After(time.Duration(in.Millis) * time.Millisecond):
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "waited"}}}, nil, nil
			case <-ctx.Done():
				d.canceled <- struct{}{}
				return nil, nil, ctx.Err()
			case <-d.stop:
				return nil, nil, errors.New("test is over")
			}
		})
	mcp.AddTool(server, &mcp.Tool{Name: "progress", Description: "reports progress, then answers"},
		func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			err := req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
				ProgressToken: req.Params.GetProgressToken(),
				Progress:      1,
				Total:         2,
				Message:       "half way",
			})
			if err != nil {
				return nil, nil, err
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "done"}}}, nil, nil
		})
	handler := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server },
		// The SDK stops a tool whose HTTP request is gone only on request, and
		// only for calls of protocol 2026-07-28 or later.
		&mcp.StreamableHTTPOptions{Stateless: true, PropagateRequestCancellation: true},
	)

	d.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.requests = append(d.requests, r.Clone(context.Background()))
		d.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+d.token.Load().(string) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		close(d.stop)
		d.Close()
	})
	return d
}

// headersOf returns the headers of every request for the MCP method.
func (d *daemon) headersOf(method string) []http.Header {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []http.Header
	for _, r := range d.requests {
		if r.Header.Get(headerMethod) == method {
			out = append(out, r.Header)
		}
	}
	return out
}

func (d *daemon) requestCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.requests)
}

const initializeRequest = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test-client","version":"1"}}}`

// newProtocolMeta is the per-request metadata of protocol version 2026-07-28,
// which has no initialize handshake.
const newProtocolMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"test-client","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}`

func resultText(t *testing.T, msg rpc) string {
	t.Helper()
	require.Nil(t, msg.Error, "unexpected error response: %+v", msg.Error)
	var result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	require.NoError(t, json.Unmarshal(msg.Result, &result))
	require.False(t, result.IsError, "tool error: %s", msg.Result)
	require.Len(t, result.Content, 1)
	return result.Content[0].Text
}

func TestInitializeListCall(t *testing.T) {
	d := newDaemon(t)
	h := startBridge(t, Options{Endpoint: d.URL}, nil)

	h.send(initializeRequest)
	init := h.response("1")
	require.Nil(t, init.Error)
	var initResult struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
	}
	require.NoError(t, json.Unmarshal(init.Result, &initResult))
	require.Equal(t, "2025-06-18", initResult.ProtocolVersion)
	require.Equal(t, "bridge-test", initResult.ServerInfo.Name)

	h.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	h.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	list := h.response("2")
	require.Nil(t, list.Error)
	var tools struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	require.NoError(t, json.Unmarshal(list.Result, &tools))
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	require.ElementsMatch(t, []string{"echo", "wait", "progress"}, names)

	h.send(`{"jsonrpc":"2.0","id":"call-1","method":"tools/call","params":{"name":"echo","arguments":{"text":"hello"}}}`)
	require.Equal(t, "hello", resultText(t, h.response(`"call-1"`)))

	require.NoError(t, h.wait())
	h.requireNoOutput()

	// The negotiated version is sent once it is known, and never with the
	// initialize request itself.
	d.mu.Lock()
	defer d.mu.Unlock()
	require.Len(t, d.requests, 4)
	require.Empty(t, d.requests[0].Header.Get(headerProtocolVersion))
	for _, r := range d.requests[1:] {
		require.Equal(t, "2025-06-18", r.Header.Get(headerProtocolVersion))
		require.Empty(t, r.Header.Get(headerMethod), "standard headers are for 2026-07-28 and later")
	}
	for _, r := range d.requests {
		require.Empty(t, r.Header.Get(headerSessionID), "the stateless server sets no session")
	}
}

func TestUnknownToolGetsErrorResponse(t *testing.T) {
	d := newDaemon(t)

	t.Run("handshake protocol", func(t *testing.T) {
		h := startBridge(t, Options{Endpoint: d.URL}, nil)
		h.send(initializeRequest)
		h.response("1")
		h.send(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"nope","arguments":{}}}`)
		resp := h.response("7")
		require.NotNil(t, resp.Error)
		require.Contains(t, resp.Error.Message, "nope")
	})

	// With per-request metadata the server answers an unknown tool with HTTP
	// 400: the status that used to kill the connection of the SDK client.
	t.Run("stateless protocol", func(t *testing.T) {
		h := startBridge(t, Options{Endpoint: d.URL}, nil)
		h.send(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"nope","arguments":{},` + newProtocolMeta + `}}`)
		resp := h.response("7")
		require.NotNil(t, resp.Error)
		require.Equal(t, -32602, resp.Error.Code)
		require.Contains(t, resp.Error.Message, "nope")

		// The bridge keeps working afterwards.
		h.send(`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"echo","arguments":{"text":"still here"},` + newProtocolMeta + `}}`)
		require.Equal(t, "still here", resultText(t, h.response("8")))
	})
}

func TestStatelessProtocolHeaders(t *testing.T) {
	d := newDaemon(t)
	h := startBridge(t, Options{Endpoint: d.URL}, nil)

	h.send(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{` + newProtocolMeta + `}}`)
	require.Nil(t, h.response("1").Error)
	h.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","arguments":{"text":"привет"},` + newProtocolMeta + `}}`)
	require.Equal(t, "привет", resultText(t, h.response("2")))
	// An unknown method is HTTP 404 in this protocol.
	h.send(`{"jsonrpc":"2.0","id":3,"method":"no/such","params":{` + newProtocolMeta + `}}`)
	resp := h.response("3")
	require.NotNil(t, resp.Error)
	require.Equal(t, -32601, resp.Error.Code)

	call := d.headersOf("tools/call")
	require.Len(t, call, 1)
	require.Equal(t, "2026-07-28", call[0].Get(headerProtocolVersion))
	require.Equal(t, "echo", call[0].Get(headerName))
}

func TestHeaderValue(t *testing.T) {
	require.Equal(t, "send_message", headerValue("send_message"))
	require.Equal(t, "file:///a b.txt", headerValue("file:///a b.txt"))
	require.Equal(t, "=?base64?0YTQsNC50Ls=?=", headerValue("файл"))
	require.Equal(t, "=?base64?IHBhZGRlZA==?=", headerValue(" padded"))
	require.Equal(t, "=?base64?PT9iYXNlNjQ/eD89?=", headerValue("=?base64?x?="))
	require.Equal(t, "", headerValue(""))
}

// faultyEndpoint serves every POST with fn.
func faultyEndpoint(t *testing.T, fn http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		fn(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestFailuresBecomeErrorResponses(t *testing.T) {
	sse := func(w http.ResponseWriter, events string) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, events)
	}
	cases := []struct {
		name    string
		handler http.HandlerFunc
		want    string
		// notes is how many notifications of the server reach the client
		// before the stream fails.
		notes int
	}{
		{"internal server error", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "boom: nil pointer", http.StatusInternalServerError)
		}, "HTTP 500 Internal Server Error: boom: nil pointer", 0},
		{"bad request in plain text", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "malformed payload", http.StatusBadRequest)
		}, "HTTP 400 Bad Request: malformed payload", 0},
		{"garbage with status 200", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "<html>not json</html>")
		}, "does not answer the request", 0},
		{"json that is not a response", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"hello":"world"}`)
		}, "does not answer the request", 0},
		{"response to another request", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":999,"result":{}}`)
		}, "does not answer the request", 0},
		{"unexpected content type", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html></html>")
		}, "without a JSON-RPC response", 0},
		{"accepted without a body", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusAccepted)
		}, "without a JSON-RPC response", 0},
		{"connection closed without a response", func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		}, "tgmcp bridge:", 0},
		{"event stream without the response", func(w http.ResponseWriter, _ *http.Request) {
			sse(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\",\"params\":{\"level\":\"info\",\"data\":\"x\"}}\n\n")
		}, "closed the response stream without answering", 1},
		{"event stream with garbage", func(w http.ResponseWriter, _ *http.Request) {
			sse(w, "event: message\ndata: not json at all\n\n")
		}, "closed the response stream without answering", 0},
		{"event stream cut in the middle", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Content-Length", "1000")
			_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",")
			w.(http.Flusher).Flush()
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		}, "broke before it answered", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, hits := faultyEndpoint(t, tc.handler)
			h := startBridge(t, Options{Endpoint: srv.URL}, nil)

			h.send(`{"jsonrpc":"2.0","id":41,"method":"tools/call","params":{"name":"echo","arguments":{}}}`)
			resp := h.response("41")
			require.NotNil(t, resp.Error, "expected an error response")
			require.Contains(t, resp.Error.Message, tc.want)
			require.Equal(t, codeBridgeError, resp.Error.Code)

			// String IDs come back as strings.
			h.send(`{"jsonrpc":"2.0","id":"abc","method":"tools/list"}`)
			require.NotNil(t, h.response(`"abc"`).Error)

			require.NoError(t, h.wait())
			for range 2 * tc.notes {
				h.next("a forwarded notification", func(m rpc) bool { return m.Method == "notifications/message" })
			}
			h.requireNoOutput()
			require.EqualValues(t, 2, hits.Load(), "a failed request must not be sent again")
		})
	}
}

func TestRejectionWithJSONRPCBody(t *testing.T) {
	t.Run("matching id is forwarded", func(t *testing.T) {
		srv, _ := faultyEndpoint(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":5,"error":{"code":-32602,"message":"unknown tool \"x\""}}`)
		})
		h := startBridge(t, Options{Endpoint: srv.URL}, nil)
		h.send(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"x"}}`)
		resp := h.response("5")
		require.Equal(t, -32602, resp.Error.Code)
		require.Equal(t, `unknown tool "x"`, resp.Error.Message)
	})

	// The server can fail before it knows the ID of the request.
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":null,"error":{"code":-32001,"message":"header mismatch"}}`,
		`{"jsonrpc":"2.0","error":{"code":-32001,"message":"header mismatch"}}`,
		`{"jsonrpc":"2.0","id":0,"error":{"code":-32001,"message":"header mismatch"}}`,
	} {
		t.Run("id is corrected", func(t *testing.T) {
			srv, _ := faultyEndpoint(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, body)
			})
			h := startBridge(t, Options{Endpoint: srv.URL}, nil)
			h.send(`{"jsonrpc":"2.0","id":"req-9","method":"tools/list"}`)
			resp := h.response(`"req-9"`)
			require.Equal(t, -32001, resp.Error.Code)
			require.Equal(t, "header mismatch", resp.Error.Message)
			require.NoError(t, h.wait())
			h.requireNoOutput()
		})
	}
}

func TestNotificationsGetNoResponse(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		d := newDaemon(t)
		h := startBridge(t, Options{Endpoint: d.URL}, nil)
		h.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		h.send(`{"jsonrpc":"2.0","method":"notifications/roots/list_changed"}`)
		// A response of the client to a request of the server has no answer
		// either.
		h.send(`{"jsonrpc":"2.0","id":99,"result":{}}`)
		h.send(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)
		require.Nil(t, h.response("1").Error)
		require.NoError(t, h.wait())
		h.requireNoOutput()
	})

	t.Run("failing", func(t *testing.T) {
		srv, hits := faultyEndpoint(t, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		})
		h := startBridge(t, Options{Endpoint: srv.URL}, nil)
		h.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		h.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":12}}`)
		require.NoError(t, h.wait())
		h.requireNoOutput()
		require.EqualValues(t, 2, hits.Load())
	})

	t.Run("unreachable", func(t *testing.T) {
		srv, _ := faultyEndpoint(t, func(http.ResponseWriter, *http.Request) {})
		srv.Close()
		h := startBridge(t, Options{Endpoint: srv.URL}, nil)
		h.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		require.NoError(t, h.wait())
		h.requireNoOutput()
	})
}

func TestUnreachableDaemon(t *testing.T) {
	srv, _ := faultyEndpoint(t, func(http.ResponseWriter, *http.Request) {})
	srv.Close()
	h := startBridge(t, Options{Endpoint: srv.URL}, nil)
	h.send(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	resp := h.response("1")
	require.NotNil(t, resp.Error)
	require.Equal(t, codeBridgeError, resp.Error.Code)
	require.NotContains(t, resp.Error.Message, testToken)
}

func TestInvalidInput(t *testing.T) {
	d := newDaemon(t)
	h := startBridge(t, Options{Endpoint: d.URL}, nil)

	isNullID := func(m rpc) bool { return m.Method == "" && string(m.ID) == "null" }

	h.send(`this is not json`)
	require.Equal(t, codeParseError, h.next("a parse error", isNullID).Error.Code)
	h.send(`{"jsonrpc":"2.0","id":1,"method":`)
	require.Equal(t, codeParseError, h.next("a parse error", isNullID).Error.Code)
	h.send(`"just a string"`)
	require.Equal(t, codeParseError, h.next("a parse error", isNullID).Error.Code)
	h.send(`{"jsonrpc":"2.0"}`)
	require.Equal(t, codeInvalidRequest, h.next("an invalid request error", isNullID).Error.Code)
	h.send(`[]`)
	require.Equal(t, codeInvalidRequest, h.next("an invalid request error", isNullID).Error.Code)
	// Blank lines are not messages.
	h.send("")
	h.send("   ")

	h.send(`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	require.Nil(t, h.response("2").Error)
	require.NoError(t, h.wait())
	h.requireNoOutput()
	require.Equal(t, 1, d.requestCount(), "invalid input must not reach the daemon")
}

func TestConcurrentRequests(t *testing.T) {
	d := newDaemon(t)
	h := startBridge(t, Options{Endpoint: d.URL}, nil)

	// A slow call does not hold back the calls that follow it.
	h.send(`{"jsonrpc":"2.0","id":"slow","method":"tools/call","params":{"name":"wait","arguments":{"millis":1500}}}`)
	started := time.Now()
	const n = 25
	for i := range n {
		h.send(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"echo","arguments":{"text":"msg-%d"}}}`, i, i)
	}
	for i := range n {
		require.Equal(t, fmt.Sprintf("msg-%d", i), resultText(t, h.response(fmt.Sprint(i))))
	}
	require.Less(t, time.Since(started), 1500*time.Millisecond, "fast calls waited for the slow one")
	require.Equal(t, "waited", resultText(t, h.response(`"slow"`)))

	require.NoError(t, h.wait())
	h.requireNoOutput()
}

func TestLargeMessages(t *testing.T) {
	d := newDaemon(t)
	h := startBridge(t, Options{Endpoint: d.URL}, nil)
	// Far above the default token size of bufio.Scanner, in both directions.
	text := strings.Repeat("x", 512<<10)
	h.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"text":"%s"}}}`, text)
	require.Equal(t, text, resultText(t, h.response("1")))
}

func TestServerNotificationsAreForwarded(t *testing.T) {
	d := newDaemon(t)
	h := startBridge(t, Options{Endpoint: d.URL}, nil)
	h.send(initializeRequest)
	h.response("1")
	h.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"progress","arguments":{},"_meta":{"progressToken":"tok-1"}}}`)

	note := h.next("the progress notification", func(m rpc) bool { return m.Method == "notifications/progress" })
	require.Empty(t, note.ID)
	var params struct {
		ProgressToken string `json:"progressToken"`
		Message       string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(note.Params, &params))
	require.Equal(t, "tok-1", params.ProgressToken)
	require.Equal(t, "half way", params.Message)
	require.Equal(t, "done", resultText(t, h.response("2")))
}

func TestBatch(t *testing.T) {
	d := newDaemon(t)
	h := startBridge(t, Options{Endpoint: d.URL}, nil)
	h.send(`[` +
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"text":"one"}}},` +
		`{"jsonrpc":"2.0","method":"notifications/initialized"},` +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"nope","arguments":{}}},` +
		`42` +
		`]`)
	require.NoError(t, h.wait())

	h.mu.Lock()
	defer h.mu.Unlock()
	require.Len(t, h.raw, 1, "a batch is answered with one line")
	var batch []rpc
	require.NoError(t, json.Unmarshal([]byte(h.raw[0]), &batch))
	require.Len(t, batch, 3)
	byID := map[string]rpc{}
	for _, m := range batch {
		byID[string(m.ID)] = m
	}
	require.Equal(t, "one", resultText(t, byID["1"]))
	require.NotNil(t, byID["2"].Error)
	require.Equal(t, codeInvalidRequest, byID["null"].Error.Code)
}

func TestInFlightRequestsFinishAfterEOF(t *testing.T) {
	d := newDaemon(t)
	h := startBridge(t, Options{Endpoint: d.URL}, nil)
	h.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wait","arguments":{"millis":400}}}`)
	// The client closes its input right after the request, as a script
	// piping one message does.
	require.NoError(t, h.wait())
	require.Equal(t, "waited", resultText(t, h.response("1")))
	h.requireNoOutput()
}

func TestEOFGracePeriod(t *testing.T) {
	d := newDaemon(t)
	h := startBridge(t, Options{Endpoint: d.URL}, func(r *relay) { r.eofGrace = 100 * time.Millisecond })
	h.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wait","arguments":{"millis":60000}}}`)
	started := time.Now()
	require.NoError(t, h.wait())
	require.Less(t, time.Since(started), 5*time.Second)
	// Even a request that is given up on is answered.
	resp := h.response("1")
	require.NotNil(t, resp.Error)
	require.Contains(t, resp.Error.Message, "stopped before")
}

func TestContextCancellation(t *testing.T) {
	d := newDaemon(t)
	h := startBridge(t, Options{Endpoint: d.URL}, func(r *relay) { r.cancelGrace = 100 * time.Millisecond })
	h.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wait","arguments":{"millis":60000},` + newProtocolMeta + `}}`)
	h.send(`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	h.response("2")

	// The input stays open: Run must not wait for it.
	h.cancel()
	select {
	case err := <-h.done:
		require.NoError(t, err)
	case <-time.After(recvTimeout):
		t.Fatal("the bridge did not stop when its context was canceled")
	}
	resp := h.response("1")
	require.NotNil(t, resp.Error)
	select {
	case <-d.canceled:
	case <-time.After(recvTimeout):
		t.Fatal("the daemon kept working on the abandoned request")
	}
}

func TestRequestTimeout(t *testing.T) {
	release := make(chan struct{})
	srv, _ := faultyEndpoint(t, func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	defer close(release)
	h := startBridge(t, Options{Endpoint: srv.URL, RequestTimeout: 150 * time.Millisecond}, nil)

	h.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{}}}`)
	resp := h.response("1")
	require.NotNil(t, resp.Error)
	require.Equal(t, codeRequestTimeout, resp.Error.Code)
	require.Contains(t, resp.Error.Message, "did not answer within 150ms")
}

func TestCancellationNotificationAbortsTheCall(t *testing.T) {
	d := newDaemon(t)
	h := startBridge(t, Options{Endpoint: d.URL}, nil)
	h.send(`{"jsonrpc":"2.0","id":"long","method":"tools/call","params":{"name":"wait","arguments":{"millis":60000},` + newProtocolMeta + `}}`)
	// Let the call reach the tool before it is canceled.
	require.Eventually(t, func() bool { return d.requestCount() == 1 }, recvTimeout, 5*time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	h.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"long","reason":"user"}}`)

	resp := h.response(`"long"`)
	require.NotNil(t, resp.Error)
	require.Equal(t, codeRequestCancelled, resp.Error.Code)
	select {
	case <-d.canceled:
	case <-time.After(recvTimeout):
		t.Fatal("the daemon kept working on the canceled call")
	}

	// A cancellation of an unknown request changes nothing.
	h.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"other"}}`)
	h.send(`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	require.Nil(t, h.response("2").Error)
	require.NoError(t, h.wait())
	h.requireNoOutput()
}

func TestRefresh(t *testing.T) {
	t.Run("restarted daemon rejects the old token", func(t *testing.T) {
		d := newDaemon(t)
		d.token.Store("new-token")
		var refreshes atomic.Int32
		h := startBridge(t, Options{
			Endpoint: d.URL,
			Refresh: func(context.Context) (string, string, error) {
				refreshes.Add(1)
				return d.URL, "new-token", nil
			},
		}, nil)

		const n = 10
		for i := range n {
			h.send(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"echo","arguments":{"text":"m%d"}}}`, i, i)
		}
		for i := range n {
			require.Equal(t, fmt.Sprintf("m%d", i), resultText(t, h.response(fmt.Sprint(i))))
		}
		require.EqualValues(t, 1, refreshes.Load(), "concurrent failures share one refresh")
	})

	t.Run("daemon moved to another port", func(t *testing.T) {
		d := newDaemon(t)
		gone, _ := faultyEndpoint(t, func(http.ResponseWriter, *http.Request) {})
		gone.Close()
		var refreshes atomic.Int32
		h := startBridge(t, Options{
			Endpoint: gone.URL,
			Refresh: func(context.Context) (string, string, error) {
				refreshes.Add(1)
				return d.URL, testToken, nil
			},
		}, nil)

		h.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		h.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"text":"moved"}}}`)
		require.Equal(t, "moved", resultText(t, h.response("1")))
		require.NoError(t, h.wait())
		require.EqualValues(t, 1, refreshes.Load())
		require.Equal(t, 2, d.requestCount(), "the notification is delivered too")
	})

	t.Run("refresh fails", func(t *testing.T) {
		gone, _ := faultyEndpoint(t, func(http.ResponseWriter, *http.Request) {})
		gone.Close()
		h := startBridge(t, Options{
			Endpoint: gone.URL,
			Refresh: func(context.Context) (string, string, error) {
				return "", "", errors.New("daemon failed to start")
			},
		}, nil)
		h.send(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		require.NotNil(t, h.response("1").Error)
	})

	t.Run("still unauthorized after the refresh", func(t *testing.T) {
		d := newDaemon(t)
		d.token.Store("unknown to everyone")
		var refreshes atomic.Int32
		h := startBridge(t, Options{
			Endpoint: d.URL,
			Refresh: func(context.Context) (string, string, error) {
				refreshes.Add(1)
				return d.URL, testToken, nil
			},
		}, nil)
		h.send(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		resp := h.response("1")
		require.NotNil(t, resp.Error)
		require.Contains(t, resp.Error.Message, "HTTP 401")
		require.EqualValues(t, 1, refreshes.Load())
		require.Equal(t, 2, d.requestCount(), "the message is sent once more, not in a loop")
	})

	// A call that may have reached the daemon is never sent twice: it could
	// be a Telegram message.
	t.Run("no retry after the request was delivered", func(t *testing.T) {
		srv, hits := faultyEndpoint(t, func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		})
		var refreshes atomic.Int32
		h := startBridge(t, Options{
			Endpoint: srv.URL,
			Refresh: func(context.Context) (string, string, error) {
				refreshes.Add(1)
				return srv.URL, testToken, nil
			},
		}, nil)
		h.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"send","arguments":{}}}`)
		require.NotNil(t, h.response("1").Error)
		require.EqualValues(t, 1, hits.Load())
		require.Zero(t, refreshes.Load())
	})
}

func TestSessionIDIsRelayed(t *testing.T) {
	var seen []string
	var mu sync.Mutex
	srv, _ := faultyEndpoint(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get(headerSessionID))
		mu.Unlock()
		w.Header().Set(headerSessionID, "session-1")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	})
	h := startBridge(t, Options{Endpoint: srv.URL}, nil)
	h.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	h.response("1")
	h.send(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	h.response("1")

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{"", "session-1"}, seen)
}

func TestOutputFailureStopsTheBridge(t *testing.T) {
	d := newDaemon(t)
	inR, inW := io.Pipe()
	defer inW.Close()
	outR, outW := io.Pipe()
	outR.Close() // the client is gone: every write fails

	done := make(chan error, 1)
	go func() {
		done <- Run(context.Background(), Options{Endpoint: d.URL, Token: testToken, In: inR, Out: outW})
	}()
	_, err := io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
	require.NoError(t, err)
	select {
	case err := <-done:
		require.ErrorContains(t, err, "write to the MCP client")
	case <-time.After(recvTimeout):
		t.Fatal("the bridge did not stop when its output failed")
	}
}

func TestRunValidatesOptions(t *testing.T) {
	require.Error(t, Run(context.Background(), Options{In: strings.NewReader(""), Out: io.Discard}))
	require.Error(t, Run(context.Background(), Options{Endpoint: "http://127.0.0.1:1/mcp"}))
}

func TestReadEvents(t *testing.T) {
	stream := ": keep-alive\r\n" +
		"event: prime\nid: 1\ndata:\n\n" +
		"id: 2\ndata: {\"a\":\n" + "data: 1}\n\n" +
		"event: message\r\ndata:{\"b\":2}\r\n\r\n" +
		"event: other\ndata: ignored\n\n" +
		"data: {\"cut\":" // no blank line: discarded
	var got []string
	err := readEvents(strings.NewReader(stream), func(data []byte) bool {
		got = append(got, string(data))
		return false
	})
	require.NoError(t, err)
	require.Equal(t, []string{"{\"a\":\n1}", `{"b":2}`}, got)

	// Reading stops when the callback is satisfied.
	got = nil
	err = readEvents(strings.NewReader("data: 1\n\ndata: 2\n\n"), func(data []byte) bool {
		got = append(got, string(data))
		return true
	})
	require.NoError(t, err)
	require.Equal(t, []string{"1"}, got)
}

func TestSameID(t *testing.T) {
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	require.True(t, sameID(raw(`1`), raw(`1`)))
	require.True(t, sameID(raw(`1`), raw(`1.0`)))
	require.True(t, sameID(raw(`"a"`), raw(` "a"`)))
	require.False(t, sameID(raw(`1`), raw(`"1"`)))
	require.False(t, sameID(raw(`1`), raw(`2`)))
	require.False(t, sameID(raw(`1`), raw(`null`)))
	require.False(t, sameID(raw(`null`), raw(`0`)))
	// Not valid IDs, and not comparable values in Go: must not panic.
	require.False(t, sameID(raw(`{"a":1}`), raw(`{"a": 1}`)))
	require.False(t, sameID(raw(`[1]`), raw(`[1.0]`)))
}
