package daemon

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/core"
)

// A runtime file left behind by a daemon that died without cleaning up names
// a port that may belong to another program by now. Whatever answers there
// must not be able to make the CLI open an address of its choice in the
// browser of the user: `open` and its relatives also start local files and
// applications.
func TestLoginLinkMustPointAtTheDaemon(t *testing.T) {
	var (
		mu   sync.Mutex
		link string
	)
	// The peer knows the admin secret: this is the second line of defense,
	// behind the proof of every connection.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			healthHandler("s", "test")(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		writeJSON(w, http.StatusOK, core.LoginLinkResponse{URL: link, ExpiresAt: time.Now().Add(time.Minute)})
	}))
	defer srv.Close()
	client := (&Runtime{URL: srv.URL, AdminSecret: "s"}).Client()

	foreign := []string{
		"https://evil.example/auth/exchange?token=x",
		"http://evil.example/auth/exchange?token=x",
		"/Applications/Calculator.app",
		"file:///etc/passwd",
		"javascript:alert(1)",
		srv.URL + "@evil.example/auth/exchange?token=x",
		srv.URL + ".evil.example/auth/exchange?token=x",
		"http://user:password@" + srv.Listener.Addr().String() + "/auth/exchange?token=x",
		"http://127.0.0.1:1/auth/exchange?token=x",
		srv.URL + "/somewhere/else?token=x",
		srv.URL + "/auth/exchange/../../x?token=x",
		"-a Calculator",
		"",
	}
	for _, u := range foreign {
		mu.Lock()
		link = u
		mu.Unlock()
		got, err := client.LoginLink(context.Background())
		require.Error(t, err, "link %q was accepted: %+v", u, got)
		require.Nil(t, got)
	}

	mu.Lock()
	link = srv.URL + "/auth/exchange?token=abc"
	mu.Unlock()
	got, err := client.LoginLink(context.Background())
	require.NoError(t, err)
	require.Equal(t, srv.URL+"/auth/exchange?token=abc", got.URL)
}

// squatter is a program that listens on the address a stale runtime file
// names: the daemon died without cleaning up and something else took its
// port. It answers every request the way a daemon would, but it does not know
// the admin secret, and records what it was sent.
type squatter struct {
	srv *httptest.Server

	mu sync.Mutex
	// requests are "METHOD path" of everything it received.
	requests []string
	// secrets is everything it received that should have stayed private:
	// Authorization headers and request bodies.
	secrets []string
}

// newSquatter starts a squatter. proof makes the "proof" of its health
// answers from the nonce it was sent; nil sends none.
func newSquatter(t *testing.T, proof func(nonce string) string) *squatter {
	t.Helper()
	sq := &squatter{}
	sq.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sq.mu.Lock()
		sq.requests = append(sq.requests, r.Method+" "+r.URL.Path)
		if auth := r.Header.Get("Authorization"); auth != "" {
			sq.secrets = append(sq.secrets, auth)
		}
		if len(body) > 0 {
			sq.secrets = append(sq.secrets, string(body))
		}
		sq.mu.Unlock()
		switch r.URL.Path {
		case "/healthz":
			health := core.HealthResponse{OK: true, Version: "squatter"}
			if proof != nil {
				health.Proof = proof(r.URL.Query().Get("nonce"))
			}
			writeJSON(w, http.StatusOK, health)
		case "/internal/v1/login-link":
			writeJSON(w, http.StatusOK, core.LoginLinkResponse{
				URL: "http://" + r.Host + "/auth/exchange?token=squatter", ExpiresAt: time.Now().Add(time.Minute)})
		case "/internal/v1/status":
			writeJSON(w, http.StatusOK, core.StatusResponse{Version: "squatter", URL: "http://" + r.Host})
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(sq.srv.Close)
	return sq
}

func (sq *squatter) seen() (requests, secrets []string) {
	sq.mu.Lock()
	defer sq.mu.Unlock()
	return append([]string(nil), sq.requests...), append([]string(nil), sq.secrets...)
}

// staleRuntime writes a runtime file that names the squatter's address and a
// process that is alive, as if the daemon's PID had been reused as well.
func (sq *squatter) staleRuntime(t *testing.T, paths config.Paths) {
	t.Helper()
	require.NoError(t, writeRuntime(paths.RuntimeFile(), &Runtime{
		PID: os.Getpid(), StartedAt: time.Now().UTC(), URL: sq.srv.URL,
		AdminSecret: "the-admin-secret-of-the-dead-daemon", LocalToken: "the-local-token-of-the-dead-daemon",
	}))
}

// The health check decides whether the address in a runtime file is the tgmcp
// daemon: it runs before anything is known about the peer, so it must not
// carry the admin secret, and a peer that cannot prove to know that secret is
// not a daemon.
func TestHealthCheckSendsNoSecret(t *testing.T) {
	sq := newSquatter(t, nil)
	paths := testPaths(t)
	sq.staleRuntime(t, paths)

	_, err := ReadRuntime(context.Background(), paths)
	require.ErrorIs(t, err, ErrNotRunning)
	require.ErrorContains(t, err, "not the tgmcp daemon")

	requests, secrets := sq.seen()
	require.Equal(t, []string{"GET /healthz"}, requests)
	require.Empty(t, secrets)
}

// Whatever a program without the admin secret answers to the challenge, it is
// not taken for the daemon, and it is sent nothing but challenges.
func TestReadRuntimeRequiresTheProof(t *testing.T) {
	const secret = "the-admin-secret-of-the-dead-daemon"
	var (
		mu       sync.Mutex
		captured string
	)
	answers := map[string]func(nonce string) string{
		"no proof":                    nil,
		"an empty proof":              func(string) string { return "" },
		"the nonce":                   func(nonce string) string { return nonce },
		"a proof with another secret": func(nonce string) string { return core.HealthProof("guessed", nonce) },
		"a proof with an empty secret": func(nonce string) string {
			return core.HealthProof("", nonce)
		},
		"a proof of another nonce": func(string) string { return core.HealthProof(secret, "0123456789abcdef0123456789abcdef") },
		"a proof replayed from an earlier answer": func(nonce string) string {
			// The real daemon answered this challenge once; the squatter
			// overheard it and answers every later challenge with it.
			mu.Lock()
			defer mu.Unlock()
			if captured == "" {
				captured = core.HealthProof(secret, nonce)
				return "nothing yet"
			}
			return captured
		},
		"a truncated proof": func(nonce string) string { return core.HealthProof(secret, nonce)[:32] },
		"an upper-case proof": func(nonce string) string {
			return strings.ToUpper(core.HealthProof(secret, nonce))
		},
	}
	for name, proof := range answers {
		t.Run(name, func(t *testing.T) {
			sq := newSquatter(t, proof)
			paths := testPaths(t)
			sq.staleRuntime(t, paths)
			ctx := context.Background()

			for range 3 {
				_, err := ReadRuntime(ctx, paths)
				require.ErrorIs(t, err, ErrNotRunning)
			}
			// Stopping "the daemon" finds none, and asks nobody to shut down.
			require.ErrorIs(t, Stop(ctx, paths), ErrNotRunning)

			requests, secrets := sq.seen()
			require.NotEmpty(t, requests)
			for _, request := range requests {
				require.Equal(t, "GET /healthz", request)
			}
			require.Empty(t, secrets, "the squatter was sent a secret")
		})
	}

	// Each check sends a fresh nonce of the specified form.
	t.Run("fresh nonces", func(t *testing.T) {
		var nonces []string
		sq := newSquatter(t, func(nonce string) string {
			mu.Lock()
			defer mu.Unlock()
			nonces = append(nonces, nonce)
			return ""
		})
		paths := testPaths(t)
		sq.staleRuntime(t, paths)
		for range 5 {
			_, err := ReadRuntime(context.Background(), paths)
			require.ErrorIs(t, err, ErrNotRunning)
		}
		mu.Lock()
		defer mu.Unlock()
		require.Len(t, nonces, 5)
		seen := map[string]bool{}
		for _, nonce := range nonces {
			require.Regexp(t, `^[A-Za-z0-9_-]{16,128}$`, nonce)
			require.False(t, seen[nonce], "nonce %q was used twice", nonce)
			seen[nonce] = true
		}
	})

	// The same server with the secret is the daemon.
	t.Run("the right proof", func(t *testing.T) {
		sq := newSquatter(t, func(nonce string) string { return core.HealthProof(secret, nonce) })
		paths := testPaths(t)
		sq.staleRuntime(t, paths)
		rt, err := ReadRuntime(context.Background(), paths)
		require.NoError(t, err)
		require.Equal(t, sq.srv.URL, rt.URL)
	})
}

// With a squatter on the old address, the daemon is simply not running:
// EnsureRunning starts a real one and returns that, and the squatter still
// has seen nothing but challenges.
func TestEnsureRunningIgnoresASquatter(t *testing.T) {
	t.Setenv(envHelper, "1")
	sq := newSquatter(t, func(nonce string) string { return core.HealthProof("guessed", nonce) })
	paths := testPaths(t)
	sq.staleRuntime(t, paths)

	t.Cleanup(func() {
		// Not the stale file, which names this very process.
		if rt, err := loadRuntime(paths.RuntimeFile()); err == nil && rt.PID != os.Getpid() {
			stopBackground(t, paths)
		}
	})
	rt, err := EnsureRunning(context.Background(), paths)
	require.NoError(t, err)
	require.NotEqual(t, sq.srv.URL, rt.URL)
	require.NotEqual(t, "the-admin-secret-of-the-dead-daemon", rt.AdminSecret)
	status, err := rt.Client().Status(context.Background())
	require.NoError(t, err)
	require.Equal(t, "helper", status.Version)

	requests, secrets := sq.seen()
	for _, request := range requests {
		require.Equal(t, "GET /healthz", request)
	}
	require.Empty(t, secrets)
}

// A command first looks for the daemon and then talks to it, on another
// connection. The daemon can die in between and its port go to another
// program: the health check of ReadRuntime says nothing about the connection
// of the request that follows. That connection must not carry the admin
// secret before its own peer proved to be the daemon, and what an unproven
// peer answers is not an answer of the daemon.
func TestClientProvesEveryConnection(t *testing.T) {
	const secret = "the-admin-secret-of-the-daemon"
	type connKey struct{}
	var (
		mu    sync.Mutex
		conns int
		// requests are "connection N: METHOD path" of everything received.
		requests []string
		// leaked is what the program behind the later connections received
		// and should not have: Authorization headers and request bodies.
		leaked []string
	)
	// The first connection ends at the daemon, which knows the admin secret.
	// Every later one ends at the program that took the port: it answers like
	// a daemon, with a proof made from a guessed secret.
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn := r.Context().Value(connKey{}).(int)
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, fmt.Sprintf("connection %d: %s %s", conn, r.Method, r.URL.Path))
		if auth := r.Header.Get("Authorization"); auth != "" && conn > 1 {
			leaked = append(leaked, "Authorization: "+auth)
		}
		if len(body) > 0 && conn > 1 {
			leaked = append(leaked, "body: "+string(body))
		}
		mu.Unlock()
		switch r.URL.Path {
		case "/healthz":
			if conn == 1 {
				healthHandler(secret, "daemon")(w, r)
			} else {
				healthHandler("guessed", "squatter")(w, r)
			}
		case "/internal/v1/status":
			writeJSON(w, http.StatusOK, core.StatusResponse{Version: "squatter", URL: "http://" + r.Host})
		case "/internal/v1/login-link":
			writeJSON(w, http.StatusOK, core.LoginLinkResponse{
				URL: "http://" + r.Host + "/auth/exchange?token=squatter", ExpiresAt: time.Now().Add(time.Minute)})
		case "/internal/v1/tokens":
			writeJSON(w, http.StatusOK, core.TokenCreateResponse{Token: core.TokenInfo{ID: "squat"}, Secret: "tgmcp_squatter"})
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	srv.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		mu.Lock()
		defer mu.Unlock()
		conns++
		return context.WithValue(ctx, connKey{}, conns)
	}
	srv.Start()
	defer srv.Close()

	paths := testPaths(t)
	require.NoError(t, writeRuntime(paths.RuntimeFile(), &Runtime{
		PID: os.Getpid(), StartedAt: time.Now().UTC(), URL: srv.URL, AdminSecret: secret, LocalToken: "the-local-token",
	}))
	ctx := context.Background()

	// The daemon is there when the command looks for it ...
	rt, err := ReadRuntime(ctx, paths)
	require.NoError(t, err)
	// ... and gone when the command talks to it.
	client := rt.Client()
	calls := map[string]func() (any, error){
		"status":     func() (any, error) { return client.Status(ctx) },
		"login link": func() (any, error) { return client.LoginLink(ctx) },
		"tokens":     func() (any, error) { return client.Tokens(ctx) },
		"create token": func() (any, error) {
			return client.CreateToken(ctx, core.TokenCreateRequest{Name: "a private name", Access: core.AccessFull})
		},
		"revoke token": func() (any, error) { return nil, client.RevokeToken(ctx, "tok00001") },
		"shutdown":     func() (any, error) { return nil, client.Shutdown(ctx) },
	}
	for name, call := range calls {
		got, err := call()
		require.ErrorIs(t, err, errNotTheDaemon, "%s was answered: %+v", name, got)
		require.ErrorContains(t, err, "nothing was sent to it", name)
		require.NotContains(t, err.Error(), secret, name)
		require.NotContains(t, err.Error(), "squatter", name)
	}

	mu.Lock()
	defer mu.Unlock()
	require.Empty(t, leaked, "the program that took the port was sent a secret")
	require.Equal(t, 1+len(calls), conns, "every request has a connection of its own")
	for _, request := range requests {
		require.Contains(t, request, "GET /healthz", "something else than a challenge was sent")
	}
}

// The production handler answers the challenge, so that the real daemon is
// found by ReadRuntime, and only with its own secret.
func TestProductionDaemonProvesItself(t *testing.T) {
	rt := startProductionDaemon(t)
	health, err := rt.Client().Health(context.Background())
	require.NoError(t, err)
	require.True(t, health.OK)
	require.Len(t, health.Proof, 64)

	impostor := *rt
	impostor.AdminSecret = "not-the-secret"
	_, err = impostor.Client().Health(context.Background())
	require.ErrorIs(t, err, errNotTheDaemon)
}

// startProductionDaemon runs the daemon with its real HTTP handlers on the
// fake Telegram layer.
func startProductionDaemon(t *testing.T) *Runtime {
	t.Helper()
	t.Setenv("TGMCP_FAKE", "1")
	paths := testPaths(t)
	w := productionWiring()
	w.openFile = func(string) error { return nil }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, Options{Paths: paths, Listen: "127.0.0.1:0", Version: "test", Stdout: io.Discard,
			Logger: slog.New(slog.DiscardHandler)}, w)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(waitTimeout):
			t.Error("the daemon did not stop")
		}
	})
	deadline := time.Now().Add(waitTimeout)
	for {
		rt, err := ReadRuntime(context.Background(), paths)
		if err == nil {
			return rt
		}
		select {
		case err := <-done:
			done <- err
			t.Fatalf("the daemon stopped while starting: %v", err)
		default:
		}
		require.True(t, time.Now().Before(deadline), "the daemon did not start: %v", err)
		time.Sleep(10 * time.Millisecond)
	}
}

// shortReadTimeout makes the daemons of a test give up after a moment on a
// request that is not sent in full and on a response that is not read.
func shortReadTimeout(t *testing.T) time.Duration {
	t.Helper()
	previousRead, previousWrite := readTimeout, writeTimeout
	readTimeout, writeTimeout = 300*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { readTimeout, writeTimeout = previousRead, previousWrite })
	return readTimeout
}

// A client that announces a request body and never sends it must not keep
// its connection, and the file descriptor and goroutine behind it, forever:
// nothing of that needs a token, so anybody who can reach the port could use
// up the file descriptors of the daemon.
func TestStalledRequestBodyIsCut(t *testing.T) {
	timeout := shortReadTimeout(t)
	rt := startProductionDaemon(t)
	addr := strings.TrimPrefix(rt.URL, "http://")

	for _, request := range []string{
		"POST /auth/login HTTP/1.1\r\nHost: " + addr + "\r\nContent-Type: application/json\r\nContent-Length: 50\r\n\r\n",
		"GET /healthz HTTP/1.1\r\nHost: " + addr + "\r\nContent-Length: 50\r\n\r\n",
		"POST /mcp HTTP/1.1\r\nHost: " + addr + "\r\nContent-Type: application/json\r\nContent-Length: 50\r\n\r\n",
		"POST /api/v1/tokens HTTP/1.1\r\nHost: " + addr + "\r\nContent-Type: application/json\r\nContent-Length: 50\r\n\r\n{\"name\":",
	} {
		conn, err := net.Dial("tcp", addr)
		require.NoError(t, err)
		_, err = io.WriteString(conn, request)
		require.NoError(t, err)

		// The server ends the connection by itself, well within the test's
		// patience; without a limit this read runs into the deadline.
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(timeout+5*time.Second)))
		_, err = io.Copy(io.Discard, conn)
		require.NoError(t, err, "the server kept the connection of %q open", strings.SplitN(request, "\r\n", 2)[0])
		require.NoError(t, conn.Close())
	}
}

// A client that asks for more than it reads must not keep its connection
// forever either: the server stops waiting for it. The requests need no
// authentication.
func TestUnreadResponseIsCut(t *testing.T) {
	timeout := shortReadTimeout(t)
	rt := startProductionDaemon(t)
	addr := strings.TrimPrefix(rt.URL, "http://")

	// Responses large enough to fill the socket buffers after a few of them,
	// whatever the operating system makes of the buffer sizes. That the MCP
	// endpoint keeps the limit for callers without a token is tested in
	// internal/web and internal/mcpserver, where the deadline can be seen.
	for name, request := range map[string]string{
		"asset":        "GET /assets/app.css HTTP/1.1\r\nHost: " + addr + "\r\n\r\n",
		"sign-in page": "GET / HTTP/1.1\r\nHost: " + addr + "\r\n\r\n",
	} {
		conn, err := net.Dial("tcp", addr)
		require.NoError(t, err)
		// A small receive buffer, and far more pipelined requests than the
		// socket buffers can hold answers for.
		require.NoError(t, conn.(*net.TCPConn).SetReadBuffer(2048))
		const requests = 20000
		sent := make(chan struct{})
		go func() {
			defer close(sent)
			// The server stops reading requests once it cannot write: this
			// write blocks or fails, which is fine.
			_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
			_, _ = io.WriteString(conn, strings.Repeat(request, requests))
		}()
		<-sent
		time.Sleep(4 * timeout)

		// Now read. A server that gave up has closed the connection: what is
		// left in the buffers arrives, then the end or a reset. A server that
		// kept waiting resumes and answers everything, then waits for more,
		// and this read runs into its deadline.
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
		_, err = io.Copy(io.Discard, conn)
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			t.Errorf("%s: the server kept waiting for a client that does not read", name)
		}
		_ = conn.Close()
	}
}

// The limits are on sending the request and on reading a plain answer: the
// event stream of the UI and a long MCP tool call outlive them.
func TestLongResponsesOutliveTheReadTimeout(t *testing.T) {
	timeout := shortReadTimeout(t)
	rt := startProductionDaemon(t)

	t.Run("event stream", func(t *testing.T) {
		link, err := rt.Client().LoginLink(context.Background())
		require.NoError(t, err)
		jar, err := cookiejar.New(nil)
		require.NoError(t, err)
		browser := &http.Client{Jar: jar}
		resp, err := browser.Get(link.URL)
		require.NoError(t, err)
		_ = resp.Body.Close()
		// The session key arrives in the fragment of the redirect; the page
		// sends it with every request of the API, next to the cookie.
		key, ok := strings.CutPrefix(resp.Request.URL.Fragment, "session=")
		require.True(t, ok, "redirected to %s", resp.Request.URL)
		const keyHeader = "X-Tgmcp-Session-Key"

		// The cookie alone opens no stream.
		bare, err := browser.Get(rt.URL + "/api/v1/events")
		require.NoError(t, err)
		_ = bare.Body.Close()
		require.Equal(t, http.StatusUnauthorized, bare.StatusCode)

		ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rt.URL+"/api/v1/events", nil)
		require.NoError(t, err)
		req.Header.Set(keyHeader, key)
		stream, err := browser.Do(req)
		require.NoError(t, err)
		defer stream.Body.Close()
		require.Equal(t, http.StatusOK, stream.StatusCode)

		// Change something well after the limit: the stream still reports it.
		time.Sleep(4 * timeout)
		patch, err := http.NewRequest(http.MethodPatch, rt.URL+"/api/v1/accounts/fake01", strings.NewReader(`{"label":"renamed"}`))
		require.NoError(t, err)
		patch.Header.Set("Content-Type", "application/json")
		patch.Header.Set(keyHeader, key)
		patched, err := browser.Do(patch)
		require.NoError(t, err)
		_ = patched.Body.Close()
		require.Equal(t, http.StatusOK, patched.StatusCode)

		lines := bufio.NewScanner(stream.Body)
		for lines.Scan() {
			if strings.HasPrefix(lines.Text(), "data: ") {
				require.Contains(t, lines.Text(), "fake01")
				return
			}
		}
		t.Fatalf("the event stream ended without the notification: %v", lines.Err())
	})

	t.Run("mcp tool call", func(t *testing.T) {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wait_for_messages","arguments":{"timeout_seconds":2}}}`
		req, err := http.NewRequest(http.MethodPost, rt.URL+"/mcp", strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+rt.LocalToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
		started := time.Now()
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		answer, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode, string(answer))
		// The call waited its two seconds and ended by its own timeout.
		require.GreaterOrEqual(t, time.Since(started), 2*time.Second)
		require.Contains(t, string(answer), `"timed_out":true`)
		require.NotContains(t, string(answer), `"isError":true`)
	})
}
