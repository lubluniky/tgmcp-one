// Package proven sends HTTP requests to the tgmcp daemon over connections
// whose peer has proven to be the daemon.
//
// The CLI and the stdio bridge find the daemon through the runtime file of
// the data directory: an address and the secrets of the process. That file
// can turn stale at any moment: the daemon dies and another local program
// listens on its port. Checking the address first and sending afterwards does
// not help, because the check and the request would use two connections and
// the port can change hands in between.
//
// So every request gets a connection of its own, and on that connection the
// peer first answers a fresh challenge: GET /healthz?nonce=… must return
// core.HealthProof(admin secret, nonce). Only then is the request written, to
// that connection, and the response read from it. A peer that does not know
// the admin secret receives the challenge and nothing else: no admin secret,
// no token, no request body.
package proven

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

// proofTimeout bounds connecting to the daemon, which is local, and its
// answer to the challenge. A variable for the tests.
var proofTimeout = 5 * time.Second

const (
	// healthPath is the endpoint that answers the challenge.
	healthPath = "/healthz"
	// maxHealthResponse bounds the answer to the challenge, headers and body:
	// a few hundred bytes when it comes from the daemon.
	maxHealthResponse = 64 << 10
)

// ErrNotTheDaemon is the failure of a challenge that was answered, but not
// with the proof: the peer is some other program, or the daemon of another
// runtime file.
var ErrNotTheDaemon = errors.New("the program that answers is not the tgmcp daemon of this data directory")

// errSecondConnection is what the transport of a request gets when it asks
// for another connection than the proven one.
var errSecondConnection = errors.New("the connection to the tgmcp daemon is gone, and the request is not sent over another one")

// unsentError is a failure from before the request was written.
type unsentError struct{ err error }

func (e *unsentError) Error() string { return e.err.Error() }
func (e *unsentError) Unwrap() error { return e.err }

// NotSent reports whether err, returned by Do, means that the request was
// certainly not sent: no connection could be made, or its peer did not prove
// to be the daemon. After any other error the daemon may have received the
// request and acted on it.
func NotSent(err error) bool {
	var unsent *unsentError
	return errors.As(err, &unsent)
}

// Do sends req to the tgmcp daemon and returns the response. adminSecret is
// the secret of the runtime file that names the address: the peer has to
// prove that it knows it, on the connection of the request, before anything
// of req is written. Otherwise the error satisfies NotSent, and wraps
// ErrNotTheDaemon if the peer answered the challenge.
//
// The request never goes through a proxy and redirects are not followed: a
// response is the answer of the proven peer or there is none. The context of
// req bounds the whole exchange, including reading the body; the proof has a
// short limit of its own. The caller closes the body of the response.
func Do(req *http.Request, adminSecret string) (*http.Response, error) {
	conn, _, err := connect(req.Context(), req.URL, adminSecret, true)
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, &unsentError{err}
	}
	resp, err := confinedTo(conn).RoundTrip(req)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return resp, nil
}

// Health challenges the daemon at baseURL on a connection that is then
// closed, and returns its answer. It sends nothing but the challenge, which
// is random and reveals nothing: use it to learn whether the daemon runs, not
// to decide what a later connection may be sent.
func Health(ctx context.Context, baseURL, adminSecret string) (*core.HealthResponse, error) {
	target, err := url.Parse(baseURL)
	if err != nil {
		return nil, err
	}
	conn, health, err := connect(ctx, target, adminSecret, false)
	if err != nil {
		return nil, err
	}
	_ = conn.Close()
	return health, nil
}

// confinedTo returns an HTTP transport for one request that can use conn and
// no other connection. net/http opens a new connection whenever it has none
// to use, and in some cases sends a request again by itself: a transport that
// is free to dial would then write the request to a connection whose peer was
// never challenged. Here a second dial fails, and the request with it.
func confinedTo(conn net.Conn) *http.Transport {
	var taken atomic.Bool
	return &http.Transport{
		// The daemon is local: never go through a proxy from the environment,
		// which would also receive the secrets.
		Proxy: nil,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			if taken.Swap(true) {
				return nil, errSecondConnection
			}
			return conn, nil
		},
		// One request per connection: it is closed once the response has
		// been read.
		DisableKeepAlives: true,
	}
}

// connect opens a connection to the host of target and challenges the peer.
// It returns the connection once the peer has proven to know the admin
// secret, with its answer. With open set, the connection must also be fit to
// carry a request next. Until then nothing but the challenge is written.
func connect(ctx context.Context, target *url.URL, adminSecret string, open bool) (net.Conn, *core.HealthResponse, error) {
	if adminSecret == "" {
		return nil, nil, fmt.Errorf("%w: there is no admin secret to verify it with", ErrNotTheDaemon)
	}
	// The daemon serves plain HTTP on the address of its runtime file.
	if target.Scheme != "http" || target.Host == "" {
		return nil, nil, fmt.Errorf("the address of the tgmcp daemon is not an http URL (scheme %q)", target.Scheme)
	}
	port := target.Port()
	if port == "" {
		port = "80"
	}

	proofCtx, cancel := context.WithTimeout(ctx, proofTimeout)
	defer cancel()
	// unanswered describes a challenge that ended without an answer.
	unanswered := func(err error) error {
		switch {
		case ctx.Err() != nil:
			return fmt.Errorf("connect to %s: %w", target.Host, ctx.Err())
		case proofCtx.Err() != nil:
			return fmt.Errorf("no answer to the health check from %s within %s", target.Host, proofTimeout)
		}
		return fmt.Errorf("connect to %s: %w", target.Host, err)
	}

	var dialer net.Dialer
	conn, err := dialer.DialContext(proofCtx, "tcp", net.JoinHostPort(target.Hostname(), port))
	if err != nil {
		return nil, nil, unanswered(err)
	}
	// The exchange ends when its context does: a deadline in the past fails
	// the read or write in progress.
	stop := context.AfterFunc(proofCtx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	health, keptOpen, err := challenge(conn, target.Host, adminSecret)
	if !stop() {
		// The deadline is set, or about to be: the connection is of no use.
		err = unanswered(proofCtx.Err())
	}
	if err == nil && open && !keptOpen {
		err = fmt.Errorf("the tgmcp daemon at %s closes the connection after the health check", target.Host)
	}
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return conn, health, nil
}

// challenge asks the peer of conn to prove that it knows the admin secret,
// and returns its answer if it does. keptOpen reports whether the connection
// can carry a request next: the peer keeps it open and has sent nothing
// beyond its answer.
//
// The exchange is written out here rather than left to an http.Transport,
// which would pool the connection between the challenge and the request:
// whether the request then leaves on this connection would depend on how the
// pool behaves, and what a peer sends while the connection waits there is
// logged by net/http, in the words of the peer.
func challenge(conn net.Conn, host, adminSecret string) (health *core.HealthResponse, keptOpen bool, err error) {
	// 26 characters of the alphabet that core.HealthResponse asks for.
	nonce := rand.Text()
	req, err := http.NewRequest(http.MethodGet, "http://"+host+healthPath+"?nonce="+nonce, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Accept", "application/json")
	if err := req.Write(conn); err != nil {
		return nil, false, fmt.Errorf("connect to %s: %w", host, err)
	}

	// Nothing of a failed answer is quoted in an error: it is the text of a
	// stranger, and the error may reach a model.
	notTheDaemon := fmt.Errorf("%w (%s)", ErrNotTheDaemon, host)
	// The limit is on the whole answer: an endless header is no answer.
	br := bufio.NewReader(io.LimitReader(conn, maxHealthResponse))
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return nil, false, notTheDaemon
	}
	// The body is read to its end: the request follows it on the connection.
	data, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK {
		return nil, false, notTheDaemon
	}
	health = new(core.HealthResponse)
	if json.Unmarshal(data, health) != nil ||
		!hmac.Equal([]byte(health.Proof), []byte(core.HealthProof(adminSecret, nonce))) {
		return nil, false, notTheDaemon
	}
	return health, !resp.Close && br.Buffered() == 0, nil
}
