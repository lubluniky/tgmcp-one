package chathooks

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

const (
	// callTimeout bounds one request.
	callTimeout = 10 * time.Second
	// lastRetryDelay is the pause once retryDelays are used up.
	lastRetryDelay = 5 * time.Minute
)

// retryDelays are the pauses after the first failed calls of a hook.
var retryDelays = []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute}

// retryDelay returns the pause after the n-th failed call (n ≥ 1).
func retryDelay(n int) time.Duration {
	if n <= len(retryDelays) {
		return retryDelays[n-1]
	}
	return lastRetryDelay
}

// newClient returns the HTTP client of the calls. It follows no redirect: a
// redirect would hand the call to an address nobody checked.
func newClient() *http.Client {
	return &http.Client{
		Timeout: callTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// post calls a webhook. failure is empty when it answered with a 2xx status;
// otherwise it says in a few words what went wrong, never with the URL.
// status is 0 when there was no answer.
func (s *Service) post(ctx context.Context, webhookURL, body string) (status int, failure string) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, strings.NewReader(body))
	if err != nil {
		return 0, "the webhook URL is not valid"
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "tgmcp")
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, httpFailure(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp.StatusCode, fmt.Sprintf("the webhook answered with status %d", resp.StatusCode)
	}
	return resp.StatusCode, ""
}

// httpFailure says in a few words why an HTTP request failed.
//
// The errors of net/http name the URL of the request (*url.Error), and a
// webhook URL is a bearer secret. So an error of the HTTP client is never logged, wrapped or returned as it is: everything goes
// through this function, which looks at what kind of error it is and never
// at its text.
func httpFailure(err error) string {
	var (
		netErr  net.Error
		dnsErr  *net.DNSError
		certErr *tls.CertificateVerificationError
	)
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "no answer in time"
	case errors.As(err, &dnsErr):
		return "the host name was not found"
	case errors.As(err, &certErr):
		return "the TLS certificate of the server is not trusted"
	}
	return "the connection failed"
}
