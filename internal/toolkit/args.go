package toolkit

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// AccountArg is embedded in the input struct of every tool that acts on a
// Telegram account. It adds the optional "account" argument; pass its value
// to Call.Account.
type AccountArg struct {
	Account string `json:"account,omitempty" jsonschema:"Telegram account to act as: its ID, label, @username or phone number, as shown by list_accounts. Omit to use the default account."`
}

// Limit resolves the "limit" argument of a list tool: def when the caller
// passed nothing (or a non-positive number), at most max.
func Limit(requested, def, max int) int {
	switch {
	case requested <= 0:
		return def
	case requested > max:
		return max
	}
	return requested
}

// EncodeCursor packs the paging state of a list tool into an opaque string
// for the "next_cursor" field of its result. state must be JSON-encodable; a
// small struct of offsets is expected.
func EncodeCursor(state any) string {
	data, err := json.Marshal(state)
	if err != nil {
		// Cursor states are plain structs of numbers and strings: failing to
		// encode one is a programming error.
		panic("toolkit: cursor state is not JSON-encodable: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(data)
}

// DecodeCursor unpacks a cursor produced by EncodeCursor into state. A cursor
// that was not produced by the same tool yields a UserError.
func DecodeCursor(cursor string, state any) error {
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(cursor))
	if err == nil {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err = dec.Decode(state); err == nil && dec.More() {
			err = errors.New("trailing data")
		}
	}
	if err != nil {
		return UserError("cursor is invalid: pass the \"next_cursor\" value returned by the previous call of this tool unchanged, or omit it to start from the beginning")
	}
	return nil
}

// Truncate cuts s to at most max characters (runes), on a character
// boundary, and reports whether it was cut. A cut string ends with "…".
func Truncate(s string, max int) (string, bool) {
	if max <= 0 || len(s) <= max || utf8.RuneCountInString(s) <= max {
		return s, false
	}
	n := 0
	for i := range s {
		if n == max {
			return s[:i] + "…", true
		}
		n++
	}
	return s, false
}

// timeLayouts are the formats ParseTime accepts, most specific first.
var timeLayouts = []string{
	time.RFC3339,
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05",
	"2006-01-02T15:04",
	"2006-01-02 15:04",
	"2006-01-02",
}

// ParseTime parses a time argument: RFC 3339 ("2025-03-01T12:00:00Z",
// "2025-03-01T15:00:00+03:00"), or a date with an optional time without a
// zone ("2025-03-01", "2025-03-01 12:00"), which is taken as UTC. name is the
// argument name, for the error message. An empty value yields the zero time.
func ParseTime(name, value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, nil
	}
	for _, layout := range timeLayouts {
		if t, err := time.Parse(layout, value); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, UserError("%s %q is not a valid time: use RFC 3339, e.g. \"2025-03-01T12:00:00Z\", or a date like \"2025-03-01\" (UTC)", name, value)
}
