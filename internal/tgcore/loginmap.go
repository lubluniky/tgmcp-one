package tgcore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

// Local login error codes (LoginStatus.ErrorCode), next to Telegram's own.
const (
	codeFloodWait         = "FLOOD_WAIT"
	codeAccountExists     = "account_exists"
	codeAccountMismatch   = "account_mismatch"
	codeExpired           = "expired"
	codeCanceled          = "canceled"
	codeInternal          = "internal"
	codeTimeout           = "timeout"
	codeConnection        = "connection"
	codeSignUpRequired    = "signup_required"
	codeEmailSetup        = "email_setup_required"
	codePaymentRequired   = "payment_required"
	codeResendUnavailable = "resend_unavailable"
)

const useQRHint = "Use the QR login instead: scan the code with a device where this account is already signed in."

// normalizePhone reduces a phone number typed by a human to its digits, the
// international format without "+" that Telegram expects.
func normalizePhone(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// loginFailure describes a failed login call for LoginStatus.
type loginFailure struct {
	code       string
	message    string
	retryAfter int
	// restart moves the login back to LoginStepStart: the code or the QR
	// token in use is no longer valid.
	restart bool
}

func (f *loginFailure) apply(st *core.LoginStatus) {
	st.Error, st.ErrorCode, st.RetryAfter = f.message, f.code, f.retryAfter
}

// sentCode is the outcome of auth.sendCode or auth.resendCode.
type sentCode struct {
	codeType   string
	codeLength int
	nextType   string
	resendAt   time.Time
	hash       string
	// email is set when the code went to the login e-mail: it is then
	// submitted as an e-mail verification instead of a phone code.
	email bool
}

func (c sentCode) apply(st *core.LoginStatus) {
	st.CodeType, st.CodeLength = c.codeType, c.codeLength
	st.NextCodeType, st.ResendAt = c.nextType, c.resendAt
}

// mapSentCode translates the answer of auth.sendCode / auth.resendCode.
// Exactly one result is set: the code delivery details, a complete
// authorization (Telegram may sign in at once), or a failure for delivery
// methods tgmcp cannot handle.
func mapSentCode(sent tg.AuthSentCodeClass, now time.Time) (*sentCode, *tg.AuthAuthorization, *loginFailure) {
	switch s := sent.(type) {
	case *tg.AuthSentCode:
		out := &sentCode{hash: s.PhoneCodeHash}
		switch t := s.Type.(type) {
		case *tg.AuthSentCodeTypeApp:
			out.codeType, out.codeLength = "app", t.Length
		case *tg.AuthSentCodeTypeSMS:
			out.codeType, out.codeLength = "sms", t.Length
		case *tg.AuthSentCodeTypeCall:
			out.codeType, out.codeLength = "call", t.Length
		case *tg.AuthSentCodeTypeFlashCall:
			// The code is the end of the calling number; its length is unknown.
			out.codeType = "flash_call"
		case *tg.AuthSentCodeTypeMissedCall:
			out.codeType, out.codeLength = "missed_call", t.Length
		case *tg.AuthSentCodeTypeEmailCode:
			out.codeType, out.codeLength, out.email = "email", t.Length, true
		case *tg.AuthSentCodeTypeFragmentSMS:
			out.codeType, out.codeLength = "fragment", t.Length
		case *tg.AuthSentCodeTypeFirebaseSMS:
			// Only sent to apps that ask for it, which tgmcp does not; the
			// code would still arrive as an SMS.
			out.codeType, out.codeLength = "sms", t.Length
		case *tg.AuthSentCodeTypeSMSWord, *tg.AuthSentCodeTypeSMSPhrase:
			// The "code" is a word or a phrase from the SMS: no fixed length.
			out.codeType = "sms"
		case *tg.AuthSentCodeTypeSetUpEmailRequired:
			return nil, nil, &loginFailure{
				code:    codeEmailSetup,
				message: "Telegram requires a login e-mail to be set up for this account, which tgmcp cannot do. " + useQRHint,
				restart: true,
			}
		default:
			out.codeType = "unknown"
		}
		if next, ok := s.GetNextType(); ok {
			out.nextType = codeTypeName(next)
		}
		if timeout, ok := s.GetTimeout(); ok && timeout > 0 && out.nextType != "" {
			out.resendAt = now.Add(time.Duration(timeout) * time.Second)
		}
		return out, nil, nil
	case *tg.AuthSentCodeSuccess:
		a, ok := s.Authorization.(*tg.AuthAuthorization)
		if !ok {
			return nil, nil, signUpFailure()
		}
		return nil, a, nil
	case *tg.AuthSentCodePaymentRequired:
		return nil, nil, &loginFailure{
			code:    codePaymentRequired,
			message: "Telegram only sends a login SMS to this number for a fee, which tgmcp cannot pay. " + useQRHint,
			restart: true,
		}
	}
	return nil, nil, &loginFailure{
		code:    codeInternal,
		message: fmt.Sprintf("Telegram answered with an unexpected response (%T). %s", sent, useQRHint),
		restart: true,
	}
}

// codeTypeName names the delivery method of the next code.
func codeTypeName(t tg.AuthCodeTypeClass) string {
	switch t.(type) {
	case *tg.AuthCodeTypeSMS:
		return "sms"
	case *tg.AuthCodeTypeCall:
		return "call"
	case *tg.AuthCodeTypeFlashCall:
		return "flash_call"
	case *tg.AuthCodeTypeMissedCall:
		return "missed_call"
	case *tg.AuthCodeTypeFragmentSMS:
		return "fragment"
	}
	return "unknown"
}

func signUpFailure() *loginFailure {
	return &loginFailure{
		code:    codeSignUpRequired,
		message: "This phone number has no Telegram account. Register it in an official Telegram app first, then sign in here.",
		restart: true,
	}
}

// isPasswordNeeded reports whether err asks for the 2FA password.
func isPasswordNeeded(err error) bool {
	return errors.Is(err, auth.ErrPasswordAuthNeeded) || tgerr.Is(err, "SESSION_PASSWORD_NEEDED")
}

// classifyLoginError translates an error of a login request into what the
// user is shown. Wrong input keeps the login step, so the user can retry.
func classifyLoginError(err error) *loginFailure {
	if errors.Is(err, auth.ErrPasswordInvalid) {
		return &loginFailure{code: "PASSWORD_HASH_INVALID", message: "The password is incorrect."}
	}
	var signUp *auth.SignUpRequired
	if errors.As(err, &signUp) {
		return signUpFailure()
	}
	if rpcErr, ok := tgerr.As(err); ok {
		return classifyRPCError(rpcErr)
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return &loginFailure{code: codeTimeout, message: "Telegram did not answer in time. Try again."}
	case errors.Is(err, context.Canceled):
		return &loginFailure{code: codeCanceled, message: "The request was canceled. Try again."}
	}
	return &loginFailure{code: codeConnection, message: "Could not reach Telegram. Check the connection and try again."}
}

func classifyRPCError(e *tgerr.Error) *loginFailure {
	if e.Code == 420 && e.IsOneOf(tgerr.ErrFloodWait, tgerr.ErrPremiumFloodWait, "FLOOD_TEST_PHONE_WAIT") {
		seconds := max(e.Argument, 1)
		return &loginFailure{
			code:       codeFloodWait,
			message:    fmt.Sprintf("Too many attempts. Telegram asks to wait %s before trying again.", humanDuration(seconds)),
			retryAfter: seconds,
		}
	}
	f := &loginFailure{code: e.Type}
	switch e.Type {
	case "PHONE_NUMBER_INVALID":
		f.message = "The phone number is invalid. Enter it in the international format, for example +15551234567."
	case "PHONE_NUMBER_BANNED":
		f.message = "This phone number is banned by Telegram. Log in from an official Telegram app to see the details."
	case "PHONE_NUMBER_FLOOD":
		f.message = "Too many login attempts for this phone number. Try again later. " + useQRHint
	case "PHONE_NUMBER_UNOCCUPIED":
		return signUpFailure()
	case "PHONE_PASSWORD_FLOOD":
		f.message = "Too many failed login attempts. Try again in a few hours."
	case "PHONE_CODE_INVALID", "PHONE_CODE_EMPTY", "CODE_INVALID", "CODE_EMPTY", "EMAIL_VERIFY_EXPIRED":
		f.message = "The code is incorrect. Check it and try again."
	case "PHONE_CODE_EXPIRED":
		f.message = "The code has expired. Request a new code and enter it."
	case "PASSWORD_HASH_INVALID":
		f.message = "The password is incorrect."
	case "SRP_ID_INVALID", "SRP_PASSWORD_CHANGED":
		f.message = "The password check expired. Enter the password again."
	case "SEND_CODE_UNAVAILABLE":
		f.message = "Telegram has no other way to send the code. " + useQRHint
	case "API_ID_INVALID", "API_ID_PUBLISHED_FLOOD":
		f.message = "Telegram rejected the API credentials. Check api_id and api_hash in the tgmcp settings."
	case "AUTH_RESTART", "AUTH_TOKEN_EXPIRED", "AUTH_TOKEN_INVALID", "AUTH_TOKEN_ALREADY_ACCEPTED":
		f.message = "Telegram asked to start the login again."
		f.restart = true
	case "USER_DEACTIVATED", "USER_DEACTIVATED_BAN":
		f.message = "This Telegram account is deleted or banned."
		f.restart = true
	default:
		f.message = fmt.Sprintf("Telegram returned an error: %s.", e.Type)
	}
	return f
}

// humanDuration formats a wait in seconds for a person.
func humanDuration(seconds int) string {
	d := time.Duration(seconds) * time.Second
	switch {
	case d < time.Minute:
		return plural(seconds, "second")
	case d < time.Hour:
		return plural(int((d+time.Minute-1)/time.Minute), "minute")
	}
	return plural(int((d+time.Hour-1)/time.Hour), "hour")
}

func plural(n int, unit string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, unit)
	}
	return fmt.Sprintf("%d %ss", n, unit)
}
