// Package bridge implements `tgmcp stdio`: an MCP stdio transport that
// forwards every JSON-RPC message to the daemon's Streamable HTTP endpoint.
//
// MCP clients spawn one stdio server per session, but a Telegram session must
// be owned by a single process, so the stdio process is only a thin proxy and
// the daemon does the work.
//
// The bridge is a hand-written relay rather than a pair of SDK transports,
// because it has one property to guarantee that a generic transport does not:
// every request read from the client gets exactly one response, whatever
// happens between the bridge and the daemon. Each message is sent as its own
// HTTP POST; a transport failure, a non-2xx status, a timeout or an invalid
// body becomes a JSON-RPC error response carrying the ID of the request.
package bridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"
)

// DefaultRequestTimeout is how long the bridge waits for the daemon to answer
// one request before it answers the client with an error itself.
const DefaultRequestTimeout = 30 * time.Minute

const (
	// dialTimeout bounds connecting to the daemon, which is local.
	dialTimeout = 5 * time.Second
	// eofGrace is how long in-flight requests may finish after the client
	// closed its input.
	eofGrace = 10 * time.Second
	// cancelGrace is the same after the bridge was told to stop.
	cancelGrace = 2 * time.Second
	// writeGrace is how long canceled requests get to write their error
	// responses before Run returns anyway.
	writeGrace = time.Second
)

// Options configure the bridge.
type Options struct {
	// Endpoint is the MCP endpoint of the daemon, e.g.
	// "http://127.0.0.1:8484/mcp".
	Endpoint string
	// Token is the bearer token presented to the endpoint.
	Token string
	// In and Out are the stdio streams of the MCP client: newline-delimited
	// JSON-RPC. Nothing else may be written to Out.
	In  io.Reader
	Out io.Writer
	// Logger logs to stderr or a file, never to Out.
	Logger *slog.Logger

	// Refresh, if set, returns the current endpoint and token of the daemon,
	// starting it if needed. The bridge calls it when the daemon cannot be
	// reached or rejects the token, which is what a restarted daemon looks
	// like (new port, new per-process token), and then sends the message once
	// more.
	Refresh func(ctx context.Context) (endpoint, token string, err error)
	// RequestTimeout bounds the wait for the answer to one request. Zero
	// means DefaultRequestTimeout, a negative value disables the limit.
	RequestTimeout time.Duration
}

// Run proxies messages between the stdio client and the daemon until the
// client closes its input or ctx is done. Requests that are still in flight
// then get a short grace period to finish.
//
// If ctx ends while In is blocked in Read, Run returns without waiting for
// that Read: the caller is expected to exit the process.
func Run(ctx context.Context, opts Options) error {
	if opts.Endpoint == "" {
		return errors.New("bridge: no endpoint")
	}
	if opts.In == nil || opts.Out == nil {
		return errors.New("bridge: no input or output stream")
	}
	return newRelay(opts).run(ctx, opts.In)
}

// Reasons a request ends without an answer from the daemon. They are the
// cancellation causes of the request context.
var (
	errCanceledByClient = errors.New("canceled by the client")
	errTimedOut         = errors.New("timed out")
	errStopping         = errors.New("bridge is stopping")
)

// target is where messages are sent. gen changes on every refresh, so that
// concurrent requests that fail against the same stale target trigger one
// refresh only.
type target struct {
	endpoint string
	token    string
	gen      int
}

// relay is the state of one bridge.
type relay struct {
	log            *slog.Logger
	client         *http.Client
	out            *lineWriter
	refresh        func(ctx context.Context) (endpoint, token string, err error)
	requestTimeout time.Duration
	eofGrace       time.Duration
	cancelGrace    time.Duration

	// wg counts the goroutines that forward messages.
	wg sync.WaitGroup
	// refreshMu serializes calls of refresh.
	refreshMu sync.Mutex

	mu  sync.Mutex
	tgt target
	// sessionID is the Mcp-Session-Id set by the server, if it ever sets one.
	sessionID string
	// protocolVersion is the version negotiated by "initialize".
	protocolVersion string
	// inflight holds the cancel function of every request without a response
	// yet, by request ID.
	inflight map[string]*inflightRequest
}

type inflightRequest struct {
	cancel context.CancelCauseFunc
}

func newRelay(opts Options) *relay {
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	timeout := opts.RequestTimeout
	if timeout == 0 {
		timeout = DefaultRequestTimeout
	}
	return &relay{
		log: logger,
		client: &http.Client{
			// No overall timeout and no response header timeout: the daemon
			// sends nothing, not even headers, until a tool call finishes.
			Transport: &http.Transport{
				// The daemon is local: never go through a proxy from the
				// environment.
				Proxy:       nil,
				DialContext: (&net.Dialer{Timeout: dialTimeout}).DialContext,
				// One connection per message. A failed dial then means,
				// without ambiguity, that the message was not delivered and
				// may be sent again; with pooled connections a daemon restart
				// surfaces as a reset on a reused connection, where that is
				// unknown.
				DisableKeepAlives: true,
			},
			// The endpoint never redirects; following one would send the
			// token elsewhere.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		out:            &lineWriter{w: opts.Out, broken: make(chan struct{})},
		refresh:        opts.Refresh,
		requestTimeout: timeout,
		eofGrace:       eofGrace,
		cancelGrace:    cancelGrace,
		tgt:            target{endpoint: opts.Endpoint, token: opts.Token},
		inflight:       map[string]*inflightRequest{},
	}
}

func (r *relay) run(ctx context.Context, in io.Reader) error {
	lines := make(chan []byte)
	readErr := make(chan error, 1)
	stopReading := make(chan struct{})
	defer close(stopReading)
	go func() {
		defer close(lines)
		// Lines have no size limit of their own: bufio.Scanner would fail on
		// a message above its token size.
		br := bufio.NewReaderSize(in, 64<<10)
		for {
			line, err := br.ReadBytes('\n')
			if len(bytes.TrimSpace(line)) > 0 {
				select {
				case lines <- line:
				case <-stopReading:
					return
				}
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					readErr <- err
				}
				return
			}
		}
	}()

	// Requests outlive ctx by a grace period, so they get their own context.
	reqCtx, cancelRequests := context.WithCancelCause(context.WithoutCancel(ctx))
	defer cancelRequests(errStopping)

	grace := r.eofGrace
loop:
	for {
		select {
		case <-ctx.Done():
			grace = r.cancelGrace
			break loop
		case <-r.out.broken:
			grace = 0
			break loop
		case line, ok := <-lines:
			if !ok {
				break loop
			}
			r.dispatch(reqCtx, line)
		}
	}

	finished := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(finished)
	}()
	graceTimer := time.NewTimer(grace)
	defer graceTimer.Stop()
	select {
	case <-finished:
	case <-graceTimer.C:
		cancelRequests(errStopping)
		// Canceled requests answer with an error at once; do not wait longer
		// for an output stream that nobody reads.
		writeTimer := time.NewTimer(writeGrace)
		defer writeTimer.Stop()
		select {
		case <-finished:
		case <-writeTimer.C:
		}
	}

	if err := r.out.failure(); err != nil {
		return fmt.Errorf("write to the MCP client: %w", err)
	}
	select {
	case err := <-readErr:
		return fmt.Errorf("read from the MCP client: %w", err)
	default:
		return nil
	}
}

// dispatch handles one line of input: a JSON-RPC message or, for clients of
// the 2025-03-26 protocol, a batch of them.
func (r *relay) dispatch(ctx context.Context, line []byte) {
	line = bytes.TrimSpace(line)
	if line[0] == '[' {
		r.dispatchBatch(ctx, line)
		return
	}
	msg, err := parseMessage(line)
	if err != nil {
		r.log.Warn("invalid message from the MCP client", "error", err)
		r.write(errorResponse(nil, codeParseError, "Parse error: "+err.Error()))
		return
	}
	r.dispatchMessage(ctx, msg, line, r.write)
}

// dispatchBatch forwards the messages of a batch one by one, as the daemon
// does not accept batches, and answers with one array as JSON-RPC requires.
func (r *relay) dispatchBatch(ctx context.Context, line []byte) {
	var items []json.RawMessage
	if err := json.Unmarshal(line, &items); err != nil {
		r.log.Warn("invalid batch from the MCP client", "error", err)
		r.write(errorResponse(nil, codeParseError, "Parse error: "+err.Error()))
		return
	}
	if len(items) == 0 {
		r.write(errorResponse(nil, codeInvalidRequest, "Invalid Request: empty batch"))
		return
	}

	// Every item that is not a notification or a response answers once.
	responses := make(chan []byte, len(items))
	expected := 0
	for _, item := range items {
		msg, err := parseMessage(item)
		if err != nil {
			expected++
			responses <- errorResponse(nil, codeInvalidRequest, "Invalid Request: "+err.Error())
			continue
		}
		if msg.answers() {
			expected++
		}
		r.dispatchMessage(ctx, msg, item, func(resp []byte) { responses <- resp })
	}
	if expected == 0 {
		return
	}
	r.wg.Go(func() {
		batch := make([]json.RawMessage, 0, expected)
		for range expected {
			batch = append(batch, <-responses)
		}
		data, err := json.Marshal(batch)
		if err != nil {
			r.log.Error("encode batch response", "error", err)
			return
		}
		r.write(data)
	})
}

// dispatchMessage forwards one message in its own goroutine, so that a slow
// request does not block the following ones. respond is called exactly once
// if msg.answers(), with the response to write to the client, and never
// otherwise.
func (r *relay) dispatchMessage(ctx context.Context, msg *message, raw []byte, respond func([]byte)) {
	switch {
	case msg.isRequest():
		// The request is registered here, on the reading goroutine, so that a
		// cancellation notification that follows it always finds it.
		reqCtx, cancel := context.WithCancelCause(ctx)
		entry := &inflightRequest{cancel: cancel}
		key := msg.idKey()
		r.mu.Lock()
		r.inflight[key] = entry
		r.mu.Unlock()
		r.wg.Go(func() {
			defer cancel(nil)
			response := r.call(reqCtx, msg, raw)
			r.mu.Lock()
			if r.inflight[key] == entry {
				delete(r.inflight, key)
			}
			r.mu.Unlock()
			respond(response)
		})

	case msg.Method != "":
		if msg.Method == methodCancelled {
			r.cancelInflight(msg)
		}
		r.wg.Go(func() { r.deliver(ctx, msg, raw) })

	case msg.hasID():
		// A response of the client to a request of the server.
		r.wg.Go(func() { r.deliver(ctx, msg, raw) })

	default:
		respond(errorResponse(nil, codeInvalidRequest, "Invalid Request: the message has neither a method nor an id"))
	}
}

// cancelInflight aborts the HTTP request of the call that the client cancels.
// The daemon is stateless, so the forwarded notification alone reaches a
// session that does not know the call: dropping the connection is the only
// signal that can stop the work there. Whether it does is up to the server;
// the MCP SDK cancels the tool only for calls of protocol 2026-07-28 or later.
// The canceled call is still answered, with an error, which the client is
// free to ignore.
func (r *relay) cancelInflight(msg *message) {
	var params struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if err := json.Unmarshal(msg.Params, &params); err != nil || len(params.RequestID) == 0 {
		return
	}
	r.mu.Lock()
	entry := r.inflight[idKey(params.RequestID)]
	r.mu.Unlock()
	if entry != nil {
		entry.cancel(errCanceledByClient)
	}
}

// call forwards a request and returns its response: the one of the daemon, or
// an error response made here. It never returns nil.
func (r *relay) call(ctx context.Context, msg *message, raw []byte) []byte {
	// subscriptions/listen is a stream that stays open until it is canceled.
	if r.requestTimeout > 0 && msg.Method != methodListen {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, r.requestTimeout, errTimedOut)
		defer cancel()
	}
	r.log.Debug("forwarding request", "method", msg.Method, "id", msg.idKey())

	resp, err := r.post(ctx, msg, raw)
	if err != nil {
		return r.failed(ctx, msg, err)
	}
	defer resp.Body.Close()
	answer, err := r.readAnswer(msg, resp)
	if err != nil {
		return r.failed(ctx, msg, err)
	}
	if msg.Method == methodInitialize {
		r.noteInitialized(answer)
	}
	return answer
}

// failed makes the error response for a request the daemon did not answer.
func (r *relay) failed(ctx context.Context, msg *message, err error) []byte {
	code, text := codeBridgeError, "tgmcp bridge: "+err.Error()
	if ctx.Err() != nil {
		switch cause := context.Cause(ctx); {
		case errors.Is(cause, errCanceledByClient):
			code, text = codeRequestCancelled, "Request cancelled"
		case errors.Is(cause, errTimedOut):
			code, text = codeRequestTimeout, fmt.Sprintf("tgmcp bridge: the tgmcp daemon did not answer within %s", r.requestTimeout)
		case errors.Is(cause, errStopping):
			text = "tgmcp bridge: stopped before the tgmcp daemon answered"
		}
	}
	r.log.Warn("request failed", "method", msg.Method, "id", msg.idKey(), "error", text)
	return errorResponse(msg.ID, code, text)
}

// deliver forwards a message that has no response: a notification, or a
// response of the client.
func (r *relay) deliver(ctx context.Context, msg *message, raw []byte) {
	if r.requestTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, r.requestTimeout, errTimedOut)
		defer cancel()
	}
	what := msg.Method
	if what == "" {
		what = "response " + msg.idKey()
	}
	resp, err := r.post(ctx, msg, raw)
	if err != nil {
		r.log.Warn("message not delivered", "message", what, "error", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		r.log.Warn("message rejected by the daemon", "message", what, "status", resp.StatusCode, "body", snippet(resp.Body))
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBody))
}

// write sends one message to the client.
func (r *relay) write(data []byte) {
	if err := r.out.writeLine(data); err != nil {
		r.log.Error("cannot write to the MCP client", "error", err)
	}
}

// lineWriter writes newline-delimited JSON messages to the client: one Write
// per message, serialized, and nothing that is not valid JSON.
type lineWriter struct {
	mu  sync.Mutex
	w   io.Writer
	err error
	// broken is closed when a write failed: the client is gone.
	broken chan struct{}
}

func (lw *lineWriter) writeLine(data []byte) error {
	var buf bytes.Buffer
	buf.Grow(len(data) + 1)
	// Compact validates the JSON and removes any newline between tokens, so
	// that the message is exactly one line.
	if err := json.Compact(&buf, data); err != nil {
		return fmt.Errorf("refusing to write invalid JSON: %w", err)
	}
	buf.WriteByte('\n')

	lw.mu.Lock()
	defer lw.mu.Unlock()
	if lw.err != nil {
		return lw.err
	}
	if _, err := lw.w.Write(buf.Bytes()); err != nil {
		lw.err = err
		close(lw.broken)
		return err
	}
	return nil
}

func (lw *lineWriter) failure() error {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	return lw.err
}
