package bridge

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
)

// JSON-RPC error codes used in responses made by the bridge.
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	// codeBridgeError is in the range reserved for implementation-defined
	// server errors: the daemon could not be reached or gave no usable answer.
	codeBridgeError = -32000
	// codeRequestTimeout is the code the MCP SDKs use for a request timeout.
	codeRequestTimeout = -32001
	// codeRequestCancelled is the code of the LSP base protocol for a request
	// canceled by the client.
	codeRequestCancelled = -32800
)

// MCP methods and metadata the bridge has to know about.
const (
	methodInitialize = "initialize"
	methodCancelled  = "notifications/cancelled"
	methodListen     = "subscriptions/listen"
	// metaProtocolVersion is the key in params._meta that carries the protocol
	// version of a request since protocol version 2026-07-28, where there is
	// no initialize handshake.
	metaProtocolVersion = "io.modelcontextprotocol/protocolVersion"
)

// message is the part of a JSON-RPC message the bridge looks at. The message
// itself is forwarded as the bytes that were received.
type message struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

// parseMessage decodes a JSON-RPC message, which must be a JSON object.
func parseMessage(data []byte) (*message, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return nil, errors.New("a JSON-RPC message must be a JSON object")
	}
	var msg message
	if err := json.Unmarshal(data, &msg); err != nil {
		return nil, err
	}
	return &msg, nil
}

// hasID reports whether the message has a usable ID. A null ID does not
// identify anything.
func (m *message) hasID() bool {
	return len(m.ID) > 0 && !bytes.Equal(m.ID, []byte("null"))
}

// isRequest reports whether the message is a request, which must be answered,
// as opposed to a notification.
func (m *message) isRequest() bool { return m.Method != "" && m.hasID() }

// isResponse reports whether the message is a response.
func (m *message) isResponse() bool {
	return m.Method == "" && (len(m.Result) > 0 || len(m.Error) > 0)
}

// answers reports whether the bridge writes a response for the message when
// it comes from the client: for a request, and for a message that is invalid.
func (m *message) answers() bool {
	return m.isRequest() || (m.Method == "" && !m.hasID())
}

// idKey returns the ID in a form that can be compared and logged.
func (m *message) idKey() string { return idKey(m.ID) }

func idKey(id json.RawMessage) string { return string(bytes.TrimSpace(id)) }

// sameID reports whether two IDs are equal: the same string, or the same
// number even if it is written differently (1 and 1.0). JSON-RPC IDs are
// strings or numbers; anything else is equal only to itself, as written.
func sameID(a, b json.RawMessage) bool {
	if idKey(a) == idKey(b) {
		return true
	}
	x, xok := idNumber(a)
	y, yok := idNumber(b)
	return xok && yok && x == y
}

// idNumber returns the value of an ID that is a JSON number.
func idNumber(id json.RawMessage) (float64, bool) {
	id = bytes.TrimSpace(id)
	if len(id) == 0 || (id[0] != '-' && (id[0] < '0' || id[0] > '9')) {
		return 0, false
	}
	var n float64
	if json.Unmarshal(id, &n) != nil {
		return 0, false
	}
	return n, true
}

// answersTo reports whether the message is the response to the request with
// the given ID.
func (m *message) answersTo(id json.RawMessage) bool {
	return m.isResponse() && m.hasID() && sameID(m.ID, id)
}

// protocolVersion returns the protocol version the message itself declares in
// params._meta, or "".
func (m *message) protocolVersion() string {
	var params struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if len(m.Params) == 0 || json.Unmarshal(m.Params, &params) != nil {
		return ""
	}
	var version string
	if json.Unmarshal(params.Meta[metaProtocolVersion], &version) != nil {
		return ""
	}
	return version
}

// targetName returns the value of the Mcp-Name header for the message: the
// name of the tool or prompt, or the URI of the resource, it addresses.
func (m *message) targetName() (string, bool) {
	var params struct {
		Name string `json:"name"`
		URI  string `json:"uri"`
	}
	switch m.Method {
	case "tools/call", "prompts/get":
		if json.Unmarshal(m.Params, &params) == nil {
			return params.Name, true
		}
	case "resources/read":
		if json.Unmarshal(m.Params, &params) == nil {
			return params.URI, true
		}
	}
	return "", false
}

// errorResponse builds a JSON-RPC error response. A nil id gives the null ID
// used when the request could not be identified.
func errorResponse(id json.RawMessage, code int, text string) []byte {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	type rpcError struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	data, err := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   rpcError        `json:"error"`
	}{"2.0", id, rpcError{code, text}})
	if err != nil {
		// Only an ID that is not valid JSON can fail, and IDs come out of a
		// successful json.Unmarshal.
		panic("bridge: encode error response: " + err.Error())
	}
	return data
}

// withID returns the JSON-RPC message with its ID replaced.
func withID(data []byte, id json.RawMessage) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	fields["id"] = id
	return json.Marshal(fields)
}

// headerValue encodes a string as an MCP header value: as it is when it is
// plain printable ASCII, otherwise in the "=?base64?...?=" form.
func headerValue(s string) string {
	const prefix, suffix = "=?base64?", "?="
	plain := !(strings.HasPrefix(s, prefix) && strings.HasSuffix(s, suffix))
	if s != "" && (s[0] == ' ' || s[0] == '\t' || s[len(s)-1] == ' ' || s[len(s)-1] == '\t') {
		plain = false
	}
	for _, c := range s {
		if c < 0x20 || c > 0x7e {
			plain = false
		}
	}
	if plain {
		return s
	}
	return prefix + base64.StdEncoding.EncodeToString([]byte(s)) + suffix
}
