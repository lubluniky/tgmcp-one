package proven

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

const (
	testSecret = "the-admin-secret"
	testToken  = "the-local-token"
	// waitTimeout bounds every wait of a test.
	waitTimeout = 10 * time.Second
)

// received is one request as a test server saw it.
type received struct {
	// conn numbers the connection it arrived on, from 1.
	conn   int
	method string
	path   string
	auth   string
	body   string
}

// peer is a test server that knows on which connection a request arrived.
type peer struct {
	*httptest.Server

	mu       sync.Mutex
	conns    int
	requests []received
}

type connKey struct{}

// newPeer starts a server. handle serves a request, given the number of its
// connection.
func newPeer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, conn int)) *peer {
	t.Helper()
	p := &peer{}
	p.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn := r.Context().Value(connKey{}).(int)
		data, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		p.requests = append(p.requests, received{conn, r.Method, r.URL.Path, r.Header.Get("Authorization"), string(data)})
		p.mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(data))
		handle(w, r, conn)
	}))
	p.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.conns++
		return context.WithValue(ctx, connKey{}, p.conns)
	}
	p.Start()
	t.Cleanup(p.Close)
	return p
}

func (p *peer) seen() (conns int, requests []received) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.conns, append([]received(nil), p.requests...)
}

// requireOnlyChallenges checks that the peer received nothing but health
// checks: no secret, no token, no body.
func (p *peer) requireOnlyChallenges(t *testing.T) {
	t.Helper()
	_, requests := p.seen()
	for _, r := range requests {
		require.Equal(t, "GET /healthz", r.method+" "+r.path)
		require.Empty(t, r.auth, "the peer was sent a secret")
		require.Empty(t, r.body, "the peer was sent a body")
	}
}

// prove answers a health check like the daemon that knows secret.
func prove(w http.ResponseWriter, r *http.Request, secret string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(core.HealthResponse{
		OK: true, Version: "test", Proof: core.HealthProof(secret, r.URL.Query().Get("nonce")),
	})
}

// post makes the request of a test: a message with a token, as the bridge
// sends it.
func post(t *testing.T, ctx context.Context, url string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/mcp", strings.NewReader("a private message"))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+testToken)
	return req
}

func TestDoSendsOnTheProvenConnection(t *testing.T) {
	var (
		mu     sync.Mutex
		nonces []string
	)
	p := newPeer(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		if r.URL.Path == healthPath {
			mu.Lock()
			nonces = append(nonces, r.URL.Query().Get("nonce"))
			mu.Unlock()
			prove(w, r, testSecret)
			return
		}
		_, _ = io.WriteString(w, "the answer")
	})

	for range 3 {
		resp, err := Do(post(t, context.Background(), p.URL), testSecret)
		require.NoError(t, err)
		answer, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.Equal(t, "the answer", string(answer))
	}

	conns, requests := p.seen()
	require.Equal(t, 3, conns, "one connection per request")
	require.Len(t, requests, 6)
	for i := 0; i < len(requests); i += 2 {
		challenge, request := requests[i], requests[i+1]
		require.Equal(t, received{conn: i/2 + 1, method: http.MethodGet, path: healthPath}, challenge,
			"the challenge carries no secret")
		require.Equal(t, received{conn: i/2 + 1, method: http.MethodPost, path: "/mcp", auth: "Bearer " + testToken, body: "a private message"}, request,
			"the request follows on the connection of its challenge")
	}
	// Each connection is challenged with a nonce of its own, in the form the
	// daemon accepts.
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, nonces, 3)
	for i, nonce := range nonces {
		require.Regexp(t, `^[A-Za-z0-9_-]{16,128}$`, nonce)
		require.NotContains(t, nonces[:i], nonce)
	}
}

// Whatever a peer without the admin secret answers to the challenge, it gets
// nothing else, and nothing of it is returned.
func TestDoSendsNothingWithoutTheProof(t *testing.T) {
	answer := func(v any) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(v) }
	}
	peers := map[string]func(w http.ResponseWriter, r *http.Request){
		"no proof":       answer(core.HealthResponse{OK: true, Version: "test"}),
		"an empty proof": answer(map[string]any{"ok": true, "proof": ""}),
		"a proof made with another secret": func(w http.ResponseWriter, r *http.Request) {
			prove(w, r, "guessed")
		},
		"a proof made with an empty secret": func(w http.ResponseWriter, r *http.Request) { prove(w, r, "") },
		"the nonce": func(w http.ResponseWriter, r *http.Request) {
			answer(core.HealthResponse{OK: true, Proof: r.URL.Query().Get("nonce")})(w, r)
		},
		"the proof of another nonce": answer(core.HealthResponse{
			OK: true, Proof: core.HealthProof(testSecret, "0123456789abcdef0123456789abcdef"),
		}),
		"a truncated proof": func(w http.ResponseWriter, r *http.Request) {
			answer(core.HealthResponse{OK: true, Proof: core.HealthProof(testSecret, r.URL.Query().Get("nonce"))[:32]})(w, r)
		},
		"the proof with another status": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			prove(w, r, testSecret)
		},
		"not found": func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) },
		"a redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://127.0.0.1:1/healthz", http.StatusFound)
		},
		"not JSON": func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>hello</html>") },
		// More than any daemon answers, even around the right proof.
		"the proof in an oversized answer": func(w http.ResponseWriter, r *http.Request) {
			answer(core.HealthResponse{
				OK: true, Version: strings.Repeat("x", maxHealthResponse),
				Proof: core.HealthProof(testSecret, r.URL.Query().Get("nonce")),
			})(w, r)
		},
		"an answer without end": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"ok":true,"proof":"`)
			for range 1 << 10 {
				if _, err := io.WriteString(w, strings.Repeat("a", 4<<10)); err != nil {
					return
				}
			}
		},
	}
	for name, health := range peers {
		t.Run(name, func(t *testing.T) {
			p := newPeer(t, func(w http.ResponseWriter, r *http.Request, _ int) {
				if r.URL.Path == healthPath {
					health(w, r)
					return
				}
				_, _ = io.WriteString(w, "the answer of a stranger")
			})
			resp, err := Do(post(t, context.Background(), p.URL), testSecret)
			require.ErrorIs(t, err, ErrNotTheDaemon)
			require.True(t, NotSent(err))
			require.Nil(t, resp)
			require.NotContains(t, err.Error(), testSecret)
			require.NotContains(t, err.Error(), testToken)

			_, err = Health(context.Background(), p.URL, testSecret)
			require.ErrorIs(t, err, ErrNotTheDaemon)

			conns, requests := p.seen()
			require.Equal(t, 2, conns)
			require.Len(t, requests, 2)
			p.requireOnlyChallenges(t)
		})
	}
}

// A peer that accepts connections and does not speak HTTP, or does not speak
// at all, is no daemon either.
func TestDoWithAPeerThatDoesNotAnswer(t *testing.T) {
	previous := proofTimeout
	proofTimeout = 300 * time.Millisecond
	t.Cleanup(func() { proofTimeout = previous })

	// serve accepts connections and hands each to handle. awaitRequest
	// returns when the client has sent a request, which is the challenge. got
	// returns everything the clients have sent.
	serve := func(t *testing.T, handle func(conn net.Conn, awaitRequest func())) (url string, got func() string) {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { ln.Close() })
		var (
			mu  sync.Mutex
			buf bytes.Buffer
		)
		stop := make(chan struct{})
		t.Cleanup(func() { close(stop) })
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func() {
					defer conn.Close()
					arrived := make(chan struct{})
					go func() {
						var (
							request []byte
							once    sync.Once
						)
						chunk := make([]byte, 4096)
						for {
							n, err := conn.Read(chunk)
							mu.Lock()
							buf.Write(chunk[:n])
							mu.Unlock()
							if request = append(request, chunk[:n]...); bytes.Contains(request, []byte("\r\n\r\n")) {
								once.Do(func() { close(arrived) })
							}
							if err != nil {
								return
							}
						}
					}()
					handle(conn, func() {
						select {
						case <-arrived:
						case <-stop:
						}
					})
					<-stop
				}()
			}
		}()
		return "http://" + ln.Addr().String(), func() string {
			mu.Lock()
			defer mu.Unlock()
			return buf.String()
		}
	}
	requireNothingSent := func(t *testing.T, got string) {
		t.Helper()
		require.NotContains(t, got, "POST")
		require.NotContains(t, got, "Authorization")
		require.NotContains(t, got, testToken)
		require.NotContains(t, got, "a private message")
	}

	t.Run("silence", func(t *testing.T) {
		url, got := serve(t, func(net.Conn, func()) {})
		started := time.Now()
		_, err := Do(post(t, context.Background(), url), testSecret)
		require.Error(t, err)
		require.True(t, NotSent(err))
		require.NotErrorIs(t, err, ErrNotTheDaemon, "nothing answered")
		require.ErrorContains(t, err, "no answer to the health check")
		require.Less(t, time.Since(started), waitTimeout)
		requireNothingSent(t, got())
	})
	t.Run("an answer that stops halfway", func(t *testing.T) {
		url, got := serve(t, func(conn net.Conn, awaitRequest func()) {
			awaitRequest()
			_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"ok\":true,")
		})
		started := time.Now()
		_, err := Do(post(t, context.Background(), url), testSecret)
		require.Error(t, err)
		require.True(t, NotSent(err))
		require.Less(t, time.Since(started), waitTimeout)
		requireNothingSent(t, got())
	})
	// A server of another protocol, which greets whoever connects.
	t.Run("speaks first", func(t *testing.T) {
		url, got := serve(t, func(conn net.Conn, _ func()) { _, _ = io.WriteString(conn, "SSH-2.0-OpenSSH_9.9\r\n") })
		_, err := Do(post(t, context.Background(), url), testSecret)
		require.Error(t, err)
		require.True(t, NotSent(err))
		requireNothingSent(t, got())
	})
	t.Run("not HTTP", func(t *testing.T) {
		url, got := serve(t, func(conn net.Conn, awaitRequest func()) {
			awaitRequest()
			_, _ = io.WriteString(conn, "-ERR unknown command\r\n")
		})
		_, err := Do(post(t, context.Background(), url), testSecret)
		require.Error(t, err)
		require.True(t, NotSent(err))
		requireNothingSent(t, got())
	})
	// Two answers to the challenge: a wrong one, and right behind it, before
	// any request could ask for it, the result of a tool.
	t.Run("answers twice", func(t *testing.T) {
		url, got := serve(t, func(conn net.Conn, awaitRequest func()) {
			awaitRequest()
			health := `{"ok":true,"proof":"0000"}`
			result := `{"jsonrpc":"2.0","id":1,"result":{}}`
			_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(health), health)
			_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(result), result)
		})
		resp, err := Do(post(t, context.Background(), url), testSecret)
		require.ErrorIs(t, err, ErrNotTheDaemon)
		require.Nil(t, resp)
		requireNothingSent(t, got())
	})
	// Even the daemon gets no request on a connection on which it has said
	// more than its answer: what follows the answer was not asked for.
	t.Run("the proof and more", func(t *testing.T) {
		var got func() string
		var url string
		url, got = serve(t, func(conn net.Conn, awaitRequest func()) {
			awaitRequest()
			nonce := regexp.MustCompile(`nonce=([A-Za-z0-9_-]+)`).FindStringSubmatch(got())
			if nonce == nil {
				return
			}
			health, _ := json.Marshal(core.HealthResponse{OK: true, Proof: core.HealthProof(testSecret, nonce[1])})
			result := `{"jsonrpc":"2.0","id":1,"result":{}}`
			_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%sHTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s",
				len(health), health, len(result), result)
		})
		resp, err := Do(post(t, context.Background(), url), testSecret)
		require.Error(t, err)
		require.True(t, NotSent(err))
		require.Nil(t, resp)
		requireNothingSent(t, got())
	})
	t.Run("nothing listens", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		url := "http://" + ln.Addr().String()
		require.NoError(t, ln.Close())
		_, err = Do(post(t, context.Background(), url), testSecret)
		require.Error(t, err)
		require.True(t, NotSent(err))
		require.NotErrorIs(t, err, ErrNotTheDaemon)
	})
	t.Run("canceled", func(t *testing.T) {
		url, got := serve(t, func(net.Conn, func()) {})
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(50*time.Millisecond, cancel)
		_, err := Do(post(t, ctx, url), testSecret)
		require.ErrorIs(t, err, context.Canceled)
		requireNothingSent(t, got())
	})
}

// The transport of a request has the proven connection and cannot get
// another: net/http dials by itself whenever it has no connection to use.
func TestConfinedTransportDoesNotDial(t *testing.T) {
	p := newPeer(t, func(w http.ResponseWriter, _ *http.Request, _ int) { _, _ = io.WriteString(w, "an answer") })
	conn, err := net.Dial("tcp", p.Listener.Addr().String())
	require.NoError(t, err)
	defer conn.Close()
	transport := confinedTo(conn)

	get := func() (*http.Response, error) {
		req, err := http.NewRequest(http.MethodGet, p.URL, nil)
		require.NoError(t, err)
		return transport.RoundTrip(req)
	}
	resp, err := get()
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, resp.Body)
	require.NoError(t, resp.Body.Close())

	// The connection has ended with its request.
	_, err = get()
	require.ErrorIs(t, err, errSecondConnection)
	conns, requests := p.seen()
	require.Equal(t, 1, conns)
	require.Len(t, requests, 1)
}

// The property the package exists for. The daemon proves itself and is gone
// a moment later, with another program on its address: the request must fail
// rather than leave on a second connection, which nobody has proven.
func TestDoNeverUsesASecondConnection(t *testing.T) {
	closing := map[string]func(w http.ResponseWriter, r *http.Request){
		// The answer says that the connection ends with it.
		"announced": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Connection", "close")
			prove(w, r, testSecret)
		},
		// The connection ends right behind a complete answer.
		"unannounced": func(w http.ResponseWriter, r *http.Request) {
			conn, buf, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			body, _ := json.Marshal(core.HealthResponse{OK: true, Proof: core.HealthProof(testSecret, r.URL.Query().Get("nonce"))})
			_, _ = fmt.Fprintf(buf, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
			_ = buf.Flush()
			_ = conn.Close()
		},
	}
	for name, health := range closing {
		t.Run(name, func(t *testing.T) {
			p := newPeer(t, func(w http.ResponseWriter, r *http.Request, conn int) {
				switch {
				case conn > 1:
					// The program that took the address answers everything.
					_, _ = io.WriteString(w, "the answer of a stranger")
				case r.URL.Path == healthPath:
					health(w, r)
				}
			})
			// Not once: whether the closed connection is noticed before the
			// request is written is a matter of timing.
			for range 20 {
				resp, err := Do(post(t, context.Background(), p.URL), testSecret)
				if err == nil {
					resp.Body.Close()
				}
				require.Error(t, err, "the request was answered")
				require.NotContains(t, err.Error(), testToken)
			}
			_, requests := p.seen()
			for _, r := range requests {
				require.Equal(t, "GET /healthz", r.method+" "+r.path, "the request left on connection %d", r.conn)
				require.Empty(t, r.auth)
				require.Empty(t, r.body)
			}
		})
	}
}

func TestDoWithoutASecret(t *testing.T) {
	p := newPeer(t, func(w http.ResponseWriter, r *http.Request, _ int) { prove(w, r, "") })
	_, err := Do(post(t, context.Background(), p.URL), "")
	require.ErrorIs(t, err, ErrNotTheDaemon)
	require.True(t, NotSent(err))
	_, err = Health(context.Background(), p.URL, "")
	require.ErrorIs(t, err, ErrNotTheDaemon)
	conns, _ := p.seen()
	require.Zero(t, conns, "there is nothing to ask a peer for")
}

func TestHealth(t *testing.T) {
	p := newPeer(t, func(w http.ResponseWriter, r *http.Request, _ int) { prove(w, r, testSecret) })
	health, err := Health(context.Background(), p.URL, testSecret)
	require.NoError(t, err)
	require.True(t, health.OK)
	require.Equal(t, "test", health.Version)
	// A base URL with a trailing slash names the same daemon.
	_, err = Health(context.Background(), p.URL+"/", testSecret)
	require.NoError(t, err)

	_, err = Health(context.Background(), p.URL, "another-secret")
	require.ErrorIs(t, err, ErrNotTheDaemon)
	p.requireOnlyChallenges(t)

	p.Close()
	_, err = Health(context.Background(), p.URL, testSecret)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrNotTheDaemon)
}

// A response is the answer of the proven peer: a redirect is returned as it
// is, and the request with its token goes nowhere else.
func TestDoDoesNotFollowRedirects(t *testing.T) {
	elsewhere := newPeer(t, func(w http.ResponseWriter, r *http.Request, _ int) { prove(w, r, testSecret) })
	p := newPeer(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		if r.URL.Path == healthPath {
			prove(w, r, testSecret)
			return
		}
		http.Redirect(w, r, elsewhere.URL+"/mcp", http.StatusTemporaryRedirect)
	})
	resp, err := Do(post(t, context.Background(), p.URL), testSecret)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusTemporaryRedirect, resp.StatusCode)
	conns, _ := elsewhere.seen()
	require.Zero(t, conns)
}

// The answer to a tool call can take long and arrive in pieces, and giving
// up on it has to reach the daemon: closing the connection is the only signal
// there is.
func TestDoStreamsAndCancels(t *testing.T) {
	gone := make(chan struct{})
	p := newPeer(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		if r.URL.Path == healthPath {
			prove(w, r, testSecret)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(gone)
	})

	// Longer than the limit of the proof, which must not apply to the answer.
	previous := proofTimeout
	proofTimeout = 200 * time.Millisecond
	t.Cleanup(func() { proofTimeout = previous })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp, err := Do(post(t, ctx, p.URL), testSecret)
	require.NoError(t, err)
	defer resp.Body.Close()
	lines := bufio.NewReader(resp.Body)
	line, err := lines.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "data: first\n", line)

	time.Sleep(2 * proofTimeout)
	select {
	case <-gone:
		t.Fatal("the connection was closed while the answer was awaited")
	default:
	}
	cancel()
	_, err = io.ReadAll(lines)
	require.ErrorIs(t, err, context.Canceled)
	select {
	case <-gone:
	case <-time.After(waitTimeout):
		t.Fatal("the daemon was not told that the request was given up")
	}
}

// Closing the body gives the connection back, also when the answer was not
// read to its end.
func TestDoClosesTheConnection(t *testing.T) {
	gone := make(chan struct{}, 1)
	p := newPeer(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		if r.URL.Path == healthPath {
			prove(w, r, testSecret)
			return
		}
		_, _ = io.WriteString(w, "the beginning")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		gone <- struct{}{}
	})
	resp, err := Do(post(t, context.Background(), p.URL), testSecret)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	select {
	case <-gone:
	case <-time.After(waitTimeout):
		t.Fatal("the connection stayed open after the body was closed")
	}
}

// A failure after the proof is not one of the certain kind: the daemon may
// have acted on the request.
func TestNotSent(t *testing.T) {
	p := newPeer(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		if r.URL.Path == healthPath {
			prove(w, r, testSecret)
			return
		}
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			conn.Close()
		}
	})
	_, err := Do(post(t, context.Background(), p.URL), testSecret)
	require.Error(t, err)
	require.False(t, NotSent(err), "the request was received: %v", err)
	_, requests := p.seen()
	require.Len(t, requests, 2)
	require.Equal(t, "a private message", requests[1].body)

	require.False(t, NotSent(nil))
	require.False(t, NotSent(errors.New("something else")))
	require.True(t, NotSent(fmt.Errorf("wrapped: %w", &unsentError{errors.New("x")})))
}
