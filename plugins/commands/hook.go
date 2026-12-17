package commands

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const event = `{"event":"tgmcp_command"}`

func signedRequest(ctx context.Context, url, route, key string, at time.Time) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(event))
	if err != nil {
		return nil, err
	}
	stamp := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(stamp + "\n" + route + "\n" + event))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tgmcp-Time", stamp)
	req.Header.Set("X-Tgmcp-Signature", hex.EncodeToString(mac.Sum(nil)))
	return req, nil
}
