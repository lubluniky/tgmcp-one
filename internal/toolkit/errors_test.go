package toolkit_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

func TestTranslateError(t *testing.T) {
	rpc := func(code int, msg string) error {
		// Tools return RPC errors wrapped, as gotd does.
		return fmt.Errorf("rpc error: %w", tgerr.New(code, msg))
	}
	tests := []struct {
		name string
		err  error
		want []string // substrings of the message
	}{
		{"flood wait", rpc(420, "FLOOD_WAIT_17"), []string{"rate limit", "17 seconds", "FLOOD_WAIT_17"}},
		{"long flood wait", rpc(420, "FLOOD_WAIT_7200"), []string{"7200 seconds", "about 2 hours"}},
		{"premium flood wait", rpc(420, "FLOOD_PREMIUM_WAIT_5"), []string{"Premium", "5 seconds", "FLOOD_PREMIUM_WAIT_5"}},
		{"slow mode", rpc(420, "SLOWMODE_WAIT_30"), []string{"slow mode", "30 seconds", "SLOWMODE_WAIT_30"}},
		{"peer id", rpc(400, "PEER_ID_INVALID"), []string{"search_chats", "PEER_ID_INVALID"}},
		{"channel private", rpc(400, "CHANNEL_PRIVATE"), []string{"no access", "CHANNEL_PRIVATE"}},
		{"channel invalid", rpc(400, "CHANNEL_INVALID"), []string{"list_chats", "CHANNEL_INVALID"}},
		{"write forbidden", rpc(403, "CHAT_WRITE_FORBIDDEN"), []string{"may not send", "CHAT_WRITE_FORBIDDEN"}},
		{"admin required", rpc(400, "CHAT_ADMIN_REQUIRED"), []string{"administrator rights", "CHAT_ADMIN_REQUIRED"}},
		{"banned in channel", rpc(400, "USER_BANNED_IN_CHANNEL"), []string{"restricted", "USER_BANNED_IN_CHANNEL"}},
		{"username not occupied", rpc(400, "USERNAME_NOT_OCCUPIED"), []string{"Nobody uses", "USERNAME_NOT_OCCUPIED"}},
		{"username invalid", rpc(400, "USERNAME_INVALID"), []string{"not a valid @username", "USERNAME_INVALID"}},
		{"message id", rpc(400, "MESSAGE_ID_INVALID"), []string{"no such message", "MESSAGE_ID_INVALID"}},
		{"msg id", rpc(400, "MSG_ID_INVALID"), []string{"no such message", "MSG_ID_INVALID"}},
		{"not modified", rpc(400, "MESSAGE_NOT_MODIFIED"), []string{"not a failure", "MESSAGE_NOT_MODIFIED"}},
		{"auth key", rpc(401, "AUTH_KEY_UNREGISTERED"), []string{"sign in again", "AUTH_KEY_UNREGISTERED"}},
		{"session revoked", rpc(401, "SESSION_REVOKED"), []string{"sign in again", "SESSION_REVOKED"}},
		{"frozen", rpc(420, "FROZEN_METHOD_INVALID"), []string{"frozen", "FROZEN_METHOD_INVALID"}},
		{"premium required", rpc(403, "PREMIUM_ACCOUNT_REQUIRED"), []string{"Telegram Premium", "PREMIUM_ACCOUNT_REQUIRED"}},
		{"send family", rpc(403, "CHAT_SEND_GIFS_FORBIDDEN"), []string{"this kind of content", "CHAT_SEND_GIFS_FORBIDDEN"}},
		{"unknown rpc", rpc(400, "SOMETHING_NEW_42"), []string{"SOMETHING_NEW_42", "code 400"}},
		{"unknown 401", rpc(401, "AUTH_SOMETHING"), []string{"sign in again", "AUTH_SOMETHING", "code 401"}},
		{"server error", rpc(500, "RPC_CALL_FAIL"), []string{"temporary", "RPC_CALL_FAIL", "code 500"}},

		{"peer not found", &peers.PeerNotFoundError{Peer: &tg.PeerUser{UserID: 5}}, []string{"search_chats", "PEER_NOT_FOUND"}},
		{"no accounts", core.ErrNoAccounts, []string{"sign in", "NO_ACCOUNTS"}},
		{"account not found", fmt.Errorf("%w: %q", core.ErrAccountNotFound, "work"), []string{`"work"`, "list_accounts", "ACCOUNT_NOT_FOUND"}},
		{"ambiguous account", core.ErrAmbiguousAccount, []string{"several accounts", "ACCOUNT_AMBIGUOUS"}},
		{"not ready", fmt.Errorf("%w: account \"work\" is auth_required", core.ErrNotReady), []string{"auth_required", "sign in again", "ACCOUNT_NOT_READY"}},
		{"no credentials", core.ErrNoCredentials, []string{"api_id", "NO_CREDENTIALS"}},
		{"timeout", fmt.Errorf("get history: %w", context.DeadlineExceeded), []string{"did not finish in time", "TIMEOUT"}},
		{"canceled", context.Canceled, []string{"CANCELED"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := toolkit.TranslateError(tt.err)
			for _, want := range tt.want {
				if !strings.Contains(got.Error(), want) {
					t.Errorf("message %q does not contain %q", got, want)
				}
			}
			if !errors.Is(got, errors.Unwrap(got)) || errors.Unwrap(got) == nil {
				t.Errorf("translated error does not unwrap to its cause")
			}
			// Translating twice changes nothing.
			if again := toolkit.TranslateError(got); again.Error() != got.Error() {
				t.Errorf("second translation changed the message:\n%s\n%s", got, again)
			}
		})
	}
}

func TestTranslateErrorPassesOthersThrough(t *testing.T) {
	if toolkit.TranslateError(nil) != nil {
		t.Error("nil error was translated")
	}
	user := toolkit.UserError("limit must be positive, got %d", -1)
	if got := toolkit.TranslateError(user); got != user {
		t.Errorf("user error was changed: %v", got)
	}
	if !toolkit.IsUserError(fmt.Errorf("wrapped: %w", user)) || toolkit.IsUserError(errors.New("x")) {
		t.Error("IsUserError does not recognize user errors")
	}
	plain := errors.New("disk is full")
	if got := toolkit.TranslateError(plain); got != plain {
		t.Errorf("unknown error was changed: %v", got)
	}
}

func TestArgumentHelpers(t *testing.T) {
	for _, tt := range []struct{ requested, want int }{{0, 20}, {-5, 20}, {7, 7}, {100, 100}, {101, 100}} {
		if got := toolkit.Limit(tt.requested, 20, 100); got != tt.want {
			t.Errorf("Limit(%d) = %d, want %d", tt.requested, got, tt.want)
		}
	}

	type state struct {
		Offset int    `json:"o"`
		Peer   string `json:"p,omitempty"`
	}
	cursor := toolkit.EncodeCursor(state{Offset: 42, Peer: "x"})
	var got state
	if err := toolkit.DecodeCursor(cursor, &got); err != nil || got != (state{Offset: 42, Peer: "x"}) {
		t.Errorf("cursor round trip = %+v, %v", got, err)
	}
	for _, bad := range []string{"not base64!", "e30x", toolkit.EncodeCursor(map[string]int{"other": 1})} {
		if err := toolkit.DecodeCursor(bad, &state{}); !toolkit.IsUserError(err) {
			t.Errorf("DecodeCursor(%q) = %v, want a user error", bad, err)
		}
	}

	if s, cut := toolkit.Truncate("привет 👋 мир", 8); s != "привет 👋…" || !cut {
		t.Errorf("Truncate = %q, %v", s, cut)
	}
	if s, cut := toolkit.Truncate("short", 10); s != "short" || cut {
		t.Errorf("Truncate = %q, %v", s, cut)
	}

	for value, want := range map[string]string{
		"2025-03-01T12:00:00Z":      "2025-03-01T12:00:00Z",
		"2025-03-01T15:00:00+03:00": "2025-03-01T12:00:00Z",
		"2025-03-01 12:30":          "2025-03-01T12:30:00Z",
		"2025-03-01":                "2025-03-01T00:00:00Z",
	} {
		got, err := toolkit.ParseTime("since", value)
		if err != nil || got.Format("2006-01-02T15:04:05Z07:00") != want {
			t.Errorf("ParseTime(%q) = %v, %v; want %s", value, got, err, want)
		}
	}
	if got, err := toolkit.ParseTime("since", ""); err != nil || !got.IsZero() {
		t.Errorf("ParseTime of an empty value = %v, %v", got, err)
	}
	if _, err := toolkit.ParseTime("since", "yesterday"); !toolkit.IsUserError(err) || !strings.Contains(err.Error(), "since") {
		t.Errorf("ParseTime of garbage = %v, want a user error naming the argument", err)
	}
}
