package tgcore

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

func TestNormalizePhone(t *testing.T) {
	for in, want := range map[string]string{
		"+1 (555) 123-45-67": "15551234567",
		"15551234567":        "15551234567",
		" +7 999 000 00 00 ": "79990000000",
		"":                   "",
		"abc":                "",
		"+٣٤":                "", // only ASCII digits count
	} {
		require.Equal(t, want, normalizePhone(in), in)
	}
}

func TestMapSentCode(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	sent := func(typ tg.AuthSentCodeTypeClass) *tg.AuthSentCode {
		return &tg.AuthSentCode{Type: typ, PhoneCodeHash: "hash"}
	}

	cases := []struct {
		name   string
		typ    tg.AuthSentCodeTypeClass
		want   string
		length int
		email  bool
	}{
		{"app", &tg.AuthSentCodeTypeApp{Length: 5}, "app", 5, false},
		{"sms", &tg.AuthSentCodeTypeSMS{Length: 6}, "sms", 6, false},
		{"call", &tg.AuthSentCodeTypeCall{Length: 5}, "call", 5, false},
		{"flash call", &tg.AuthSentCodeTypeFlashCall{Pattern: "+7999*"}, "flash_call", 0, false},
		{"missed call", &tg.AuthSentCodeTypeMissedCall{Prefix: "+7999", Length: 4}, "missed_call", 4, false},
		{"email", &tg.AuthSentCodeTypeEmailCode{EmailPattern: "a***@b.c", Length: 6}, "email", 6, true},
		{"fragment", &tg.AuthSentCodeTypeFragmentSMS{URL: "https://fragment.com", Length: 5}, "fragment", 5, false},
		{"firebase", &tg.AuthSentCodeTypeFirebaseSMS{Length: 6}, "sms", 6, false},
		{"sms word", &tg.AuthSentCodeTypeSMSWord{}, "sms", 0, false},
		{"sms phrase", &tg.AuthSentCodeTypeSMSPhrase{}, "sms", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, authorization, failure := mapSentCode(sent(tc.typ), now)
			require.Nil(t, authorization)
			require.Nil(t, failure)
			require.Equal(t, tc.want, code.codeType)
			require.Equal(t, tc.length, code.codeLength)
			require.Equal(t, tc.email, code.email)
			require.Equal(t, "hash", code.hash)
			require.Empty(t, code.nextType, "no resend offered")
			require.True(t, code.resendAt.IsZero())
		})
	}

	t.Run("next type and timeout", func(t *testing.T) {
		for next, want := range map[tg.AuthCodeTypeClass]string{
			&tg.AuthCodeTypeSMS{}:         "sms",
			&tg.AuthCodeTypeCall{}:        "call",
			&tg.AuthCodeTypeFlashCall{}:   "flash_call",
			&tg.AuthCodeTypeMissedCall{}:  "missed_call",
			&tg.AuthCodeTypeFragmentSMS{}: "fragment",
		} {
			s := sent(&tg.AuthSentCodeTypeApp{Length: 5})
			s.SetNextType(next)
			s.SetTimeout(120)
			code, _, failure := mapSentCode(s, now)
			require.Nil(t, failure)
			require.Equal(t, want, code.nextType)
			require.Equal(t, now.Add(2*time.Minute), code.resendAt)

			var st core.LoginStatus
			code.apply(&st)
			require.Equal(t, core.LoginStatus{CodeType: "app", CodeLength: 5, NextCodeType: want, ResendAt: now.Add(2 * time.Minute)}, st)
		}
		// A timeout without a next type says nothing about resending.
		s := sent(&tg.AuthSentCodeTypeSMS{Length: 5})
		s.SetTimeout(60)
		code, _, _ := mapSentCode(s, now)
		require.True(t, code.resendAt.IsZero())
	})

	t.Run("already authorized", func(t *testing.T) {
		code, authorization, failure := mapSentCode(&tg.AuthSentCodeSuccess{
			Authorization: &tg.AuthAuthorization{User: &tg.User{ID: 7}},
		}, now)
		require.Nil(t, code)
		require.Nil(t, failure)
		require.Equal(t, int64(7), authorization.User.GetID())
	})

	unsupported := map[string]struct {
		sent tg.AuthSentCodeClass
		code string
	}{
		"email setup":      {sent(&tg.AuthSentCodeTypeSetUpEmailRequired{}), codeEmailSetup},
		"payment required": {&tg.AuthSentCodePaymentRequired{PhoneCodeHash: "h"}, codePaymentRequired},
		"sign up": {&tg.AuthSentCodeSuccess{
			Authorization: &tg.AuthAuthorizationSignUpRequired{},
		}, codeSignUpRequired},
		"nil": {nil, codeInternal},
	}
	for name, tc := range unsupported {
		t.Run(name, func(t *testing.T) {
			code, authorization, failure := mapSentCode(tc.sent, now)
			require.Nil(t, code)
			require.Nil(t, authorization)
			require.Equal(t, tc.code, failure.code)
			require.True(t, failure.restart, "the login goes back to the first step")
			require.NotEmpty(t, failure.message)
			if tc.code != codeSignUpRequired {
				require.Contains(t, failure.message, "QR login", "the message says what to do instead")
			} else {
				require.Contains(t, failure.message, "official Telegram app")
			}
		})
	}
}

func TestClassifyLoginError(t *testing.T) {
	rpc := func(code int, msg string) error {
		// Wrapped, as the gotd auth client returns them.
		return fmt.Errorf("send code: %w", tgerr.New(code, msg))
	}

	cases := []struct {
		name       string
		err        error
		code       string
		retryAfter int
		restart    bool
		contains   string
	}{
		{"invalid phone", rpc(400, "PHONE_NUMBER_INVALID"), "PHONE_NUMBER_INVALID", 0, false, "international format"},
		{"invalid code", rpc(400, "PHONE_CODE_INVALID"), "PHONE_CODE_INVALID", 0, false, "incorrect"},
		{"expired code", rpc(400, "PHONE_CODE_EXPIRED"), "PHONE_CODE_EXPIRED", 0, false, "Request a new code"},
		{"wrong password", rpc(400, "PASSWORD_HASH_INVALID"), "PASSWORD_HASH_INVALID", 0, false, "password is incorrect"},
		{"wrong password (gotd)", fmt.Errorf("check password: %w", auth.ErrPasswordInvalid), "PASSWORD_HASH_INVALID", 0, false, "password is incorrect"},
		{"flood", rpc(420, "FLOOD_WAIT_3600"), codeFloodWait, 3600, false, "1 hour"},
		{"flood seconds", rpc(420, "FLOOD_WAIT_17"), codeFloodWait, 17, false, "17 seconds"},
		{"premium flood", rpc(420, "FLOOD_PREMIUM_WAIT_90"), codeFloodWait, 90, false, "2 minutes"},
		{"banned", rpc(400, "PHONE_NUMBER_BANNED"), "PHONE_NUMBER_BANNED", 0, false, "banned"},
		{"unoccupied", rpc(400, "PHONE_NUMBER_UNOCCUPIED"), codeSignUpRequired, 0, true, "official Telegram app"},
		{"sign up required", &auth.SignUpRequired{}, codeSignUpRequired, 0, true, "official Telegram app"},
		{"restart", rpc(500, "AUTH_RESTART"), "AUTH_RESTART", 0, true, "start the login again"},
		{"bad api id", rpc(400, "API_ID_INVALID"), "API_ID_INVALID", 0, false, "api_id"},
		{"unknown rpc", rpc(400, "SOMETHING_NEW"), "SOMETHING_NEW", 0, false, "SOMETHING_NEW"},
		{"deadline", fmt.Errorf("rpc: %w", context.DeadlineExceeded), codeTimeout, 0, false, "in time"},
		{"canceled", context.Canceled, codeCanceled, 0, false, "canceled"},
		{"network", errors.New("dial tcp: connection refused"), codeConnection, 0, false, "Could not reach Telegram"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := classifyLoginError(tc.err)
			require.Equal(t, tc.code, f.code)
			require.Equal(t, tc.retryAfter, f.retryAfter)
			require.Equal(t, tc.restart, f.restart)
			require.Contains(t, f.message, tc.contains)

			st := core.LoginStatus{Step: core.LoginStepCode}
			f.apply(&st)
			require.Equal(t, f.message, st.Error)
			require.Equal(t, tc.code, st.ErrorCode)
			require.Equal(t, tc.retryAfter, st.RetryAfter)
			require.Equal(t, core.LoginStepCode, st.Step, "apply alone keeps the step")
		})
	}

	require.True(t, isPasswordNeeded(rpc(401, "SESSION_PASSWORD_NEEDED")))
	require.True(t, isPasswordNeeded(fmt.Errorf("sign in: %w", auth.ErrPasswordAuthNeeded)))
	require.False(t, isPasswordNeeded(rpc(400, "PHONE_CODE_INVALID")))
	require.False(t, isPasswordNeeded(nil))
}

func TestHumanDuration(t *testing.T) {
	for seconds, want := range map[int]string{
		1: "1 second", 59: "59 seconds", 60: "1 minute", 61: "2 minutes",
		3600: "1 hour", 3601: "2 hours", 86400: "24 hours",
	} {
		require.Equal(t, want, humanDuration(seconds), seconds)
	}
}
