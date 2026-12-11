package bridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/lubluniky/tgmcp-one/internal/proven"
)

// HTTP headers of the Streamable HTTP transport.
const (
	headerProtocolVersion = "Mcp-Protocol-Version"
	headerSessionID       = "Mcp-Session-Id"
	headerMethod          = "Mcp-Method"
	headerName            = "Mcp-Name"
	// standardHeadersSince is the first protocol version in which requests
	// must repeat their method and target in headers.
	standardHeadersSince = "2026-07-28"
)

// maxErrorBody bounds how much of a response that is not an answer is read.
const maxErrorBody = 1 << 20

// post sends a message to the daemon. If the daemon cannot be reached, if
// what answers at its address does not prove to be the daemon, or if the
// daemon does not know the token, the target is refreshed and the message
// sent once more. Those are the only cases in which the daemon certainly did
// not process the message; after any other failure a second attempt could
// repeat a non-idempotent call, such as sending a Telegram message.
func (r *relay) post(ctx context.Context, msg *message, body []byte) (*http.Response, error) {
	tgt := r.target()
	resp, err := r.send(ctx, tgt, msg, body)
	if !r.isStale(ctx, resp, err) {
		return resp, err
	}
	fresh, refreshErr := r.renew(ctx, tgt)
	if refreshErr != nil {
		r.log.Warn("cannot reconnect to the tgmcp daemon", "error", refreshErr)
		return resp, err
	}
	if resp != nil {
		resp.Body.Close()
	}
	return r.send(ctx, fresh, msg, body)
}

// isStale reports whether the outcome of send says that the target is not the
// running daemon anymore.
func (r *relay) isStale(ctx context.Context, resp *http.Response, err error) bool {
	if r.refresh == nil || ctx.Err() != nil {
		return false
	}
	if err != nil {
		return proven.NotSent(err)
	}
	return resp.StatusCode == http.StatusUnauthorized
}

func (r *relay) target() target {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tgt
}

// renew replaces the stale target and returns the new one. Requests that
// failed against the same target share one refresh.
func (r *relay) renew(ctx context.Context, stale target) (target, error) {
	r.refreshMu.Lock()
	defer r.refreshMu.Unlock()
	if current := r.target(); current.gen != stale.gen {
		return current, nil
	}
	endpoint, token, secret, err := r.refresh(ctx)
	if err != nil {
		return target{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tgt = target{endpoint: endpoint, token: token, secret: secret, gen: stale.gen + 1}
	// A session belongs to the daemon process that created it.
	r.sessionID = ""
	r.log.Info("reconnected to the tgmcp daemon", "endpoint", endpoint)
	return r.tgt, nil
}

// send posts a message on a connection of its own, after the peer of that
// connection proved to be the daemon: the address of the target may belong to
// another program by now, which must get neither the message nor the token,
// and whose answer must not reach the client as the result of a tool.
//
// One connection per message also keeps the outcome of a failure clear. An
// error for which proven.NotSent holds means, without ambiguity, that the
// message was not delivered and may be sent again; after any other error that
// is unknown.
//
// There is no timeout but the one of ctx: the daemon sends nothing, not even
// headers, until a tool call finishes.
func (r *relay) send(ctx context.Context, tgt target, msg *message, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tgt.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if tgt.token != "" {
		req.Header.Set("Authorization", "Bearer "+tgt.token)
	}
	r.setProtocolHeaders(req.Header, msg)

	resp, err := proven.Do(req, tgt.secret)
	switch {
	case proven.NotSent(err):
		// Worded for the MCP client: unlike after any other failure, nothing
		// has happened and the call can be made again.
		return nil, fmt.Errorf("the tgmcp daemon cannot be reached, so the request was not sent to it: %w. "+
			"Check the daemon with `tgmcp status`; repeating the request is safe once it runs", err)
	case err != nil:
		return nil, fmt.Errorf("the connection to the tgmcp daemon broke before it answered: %w", err)
	}
	if id := resp.Header.Get(headerSessionID); id != "" {
		r.mu.Lock()
		r.sessionID = id
		r.mu.Unlock()
	}
	return resp, nil
}

// setProtocolHeaders sets the MCP headers of a message: the session, if the
// server created one, and the protocol version. The version is the one the
// message declares for itself (protocol 2026-07-28 and later), else the one
// negotiated by initialize; an initialize request has none yet.
func (r *relay) setProtocolHeaders(h http.Header, msg *message) {
	r.mu.Lock()
	sessionID, negotiated := r.sessionID, r.protocolVersion
	r.mu.Unlock()

	if sessionID != "" {
		h.Set(headerSessionID, sessionID)
	}
	version := msg.protocolVersion()
	if version == "" && msg.Method != methodInitialize {
		version = negotiated
	}
	if version == "" {
		return
	}
	h.Set(headerProtocolVersion, version)
	if version >= standardHeadersSince && msg.Method != "" {
		h.Set(headerMethod, msg.Method)
		if name, ok := msg.targetName(); ok {
			h.Set(headerName, headerValue(name))
		}
	}
}

// noteInitialized remembers the protocol version from the response to
// initialize, to send it with the following messages.
func (r *relay) noteInitialized(answer []byte) {
	var response struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
	}
	if json.Unmarshal(answer, &response) != nil || response.Result.ProtocolVersion == "" {
		return
	}
	r.mu.Lock()
	r.protocolVersion = response.Result.ProtocolVersion
	r.mu.Unlock()
}

// readAnswer reads the HTTP response to a request and returns the JSON-RPC
// response it carries. Other messages that come with it, such as progress
// notifications, are written to the client as they arrive.
func (r *relay) readAnswer(req *message, resp *http.Response) ([]byte, error) {
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return readRejection(req, resp)
	}
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch mediaType {
	case "text/event-stream":
		var answer []byte
		err := readEvents(resp.Body, func(data []byte) bool {
			answer = r.route(req, data)
			return answer != nil
		})
		switch {
		case answer != nil:
			return answer, nil
		case err != nil:
			return nil, fmt.Errorf("the connection to the tgmcp daemon broke before it answered: %w", err)
		default:
			return nil, errors.New("the tgmcp daemon closed the response stream without answering")
		}

	case "application/json":
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("the connection to the tgmcp daemon broke before it answered: %w", err)
		}
		items := []json.RawMessage{body}
		if trimmed := bytes.TrimSpace(body); len(trimmed) > 0 && trimmed[0] == '[' {
			if err := json.Unmarshal(trimmed, &items); err != nil {
				return nil, fmt.Errorf("the tgmcp daemon sent an invalid response: %w", err)
			}
		}
		var answer []byte
		for _, item := range items {
			if answer == nil {
				answer = r.route(req, item)
			} else {
				r.route(nil, item)
			}
		}
		if answer == nil {
			return nil, errors.New("the tgmcp daemon sent a response that does not answer the request")
		}
		return answer, nil

	default:
		return nil, fmt.Errorf("the tgmcp daemon answered HTTP %d without a JSON-RPC response (content type %q)",
			resp.StatusCode, resp.Header.Get("Content-Type"))
	}
}

// route handles one message received from the daemon. It returns the message
// if it is the response to req. A request or a notification of the server is
// written to the client. Anything else is dropped: it is not a JSON-RPC
// message, or it is a response nobody asked for, which could reach the client
// as a second answer to another request.
func (r *relay) route(req *message, data []byte) []byte {
	msg, err := parseMessage(data)
	switch {
	case err != nil:
		r.log.Warn("dropping an invalid message from the tgmcp daemon", "error", err)
	case req != nil && msg.answersTo(req.ID):
		return bytes.Clone(data)
	case msg.Method != "":
		r.write(data)
	default:
		r.log.Warn("dropping an unexpected message from the tgmcp daemon", "id", msg.idKey())
	}
	return nil
}

// readRejection handles a non-2xx response to a request. The daemon reports
// some protocol errors that way, with a JSON-RPC error response as the body,
// which is then the answer; its ID is corrected if the daemon failed before it
// knew the request. Any other body becomes an error.
func readRejection(req *message, resp *http.Response) ([]byte, error) {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if msg, err := parseMessage(body); err == nil && msg.isResponse() {
		if msg.answersTo(req.ID) {
			return body, nil
		}
		if fixed, err := withID(body, req.ID); err == nil {
			return fixed, nil
		}
	}
	text := fmt.Sprintf("the tgmcp daemon answered HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	if detail := clip(string(body)); detail != "" {
		text += ": " + detail
	}
	if resp.StatusCode == http.StatusUnauthorized {
		text += " (the daemon was probably restarted; restart the MCP server in your client)"
	}
	return nil, errors.New(text)
}

// snippet returns the beginning of a response body for a log line.
func snippet(body io.Reader) string {
	data, _ := io.ReadAll(io.LimitReader(body, maxErrorBody))
	return clip(string(data))
}

// clip shortens a text to one short line.
func clip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	const limit = 300
	if len(s) > limit {
		s = strings.ToValidUTF8(s[:limit], "") + "…"
	}
	return s
}

// readEvents reads a server-sent event stream and calls fn with the data of
// every "message" event until fn returns true or the stream ends. An event
// cut off by the end of the stream is discarded, as the SSE format requires.
func readEvents(body io.Reader, fn func(data []byte) (stop bool)) error {
	br := bufio.NewReaderSize(body, 64<<10)
	var (
		name    string
		data    []byte
		hasData bool
	)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		line = bytes.TrimRight(line, "\r\n")
		if len(line) == 0 {
			// A blank line ends the event.
			if hasData && (name == "" || name == "message") && fn(data) {
				return nil
			}
			name, data, hasData = "", nil, false
			continue
		}
		if line[0] == ':' {
			continue // comment, used as keep-alive
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "event":
			name = string(value)
		case "data":
			if hasData {
				data = append(data, '\n')
			}
			data = append(data, value...)
			hasData = true
		}
	}
}
