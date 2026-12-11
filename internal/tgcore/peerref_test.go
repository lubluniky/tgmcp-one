package tgcore

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/constant"
)

func TestParsePeerRef(t *testing.T) {
	username := func(name string) peerRef { return peerRef{kind: refUsername, username: name} }
	id := func(v int64) peerRef { return peerRef{kind: refID, id: constant.TDLibPeerID(v)} }

	valid := map[string]peerRef{
		"me":     {kind: refSelf},
		" Self ": {kind: refSelf},

		"@durov":                       username("durov"),
		"durov":                        username("durov"),
		"@Telegram":                    username("telegram"),
		"some_bot":                     username("some_bot"),
		"t.me/durov":                   username("durov"),
		"https://t.me/durov":           username("durov"),
		"http://t.me/Durov/":           username("durov"),
		"https://t.me/durov/123":       username("durov"),
		"https://t.me/durov?start=abc": username("durov"),
		"https://t.me/s/durov":         username("durov"),
		"https://telegram.me/durov":    username("durov"),
		"www.t.me/durov":               username("durov"),
		"https://durov.t.me":           username("durov"),
		"tg://resolve?domain=durov":    username("durov"),
		"tg:resolve?domain=Durov&x=1":  username("durov"),

		"+15551234567":       {kind: refPhone, phone: "15551234567"},
		"+1 (555) 123-45-67": {kind: refPhone, phone: "15551234567"},

		"12345":                         id(12345),
		"-12345":                        id(-12345),
		"-1001234567890":                id(-1001234567890),
		" -1001234567890 ":              id(-1001234567890),
		"https://t.me/c/1234567890/42":  id(-1001234567890),
		"t.me/c/1234567890":             id(-1001234567890),
		"https://t.me/c/1234567890/1/2": id(-1001234567890),
	}
	for in, want := range valid {
		got, err := parsePeerRef(in)
		require.NoError(t, err, in)
		require.Equal(t, want, got, in)
	}

	require.True(t, id(12345).id.IsUser())
	require.True(t, id(-12345).id.IsChat())
	require.True(t, id(-1001234567890).id.IsChannel())
	require.Equal(t, int64(1234567890), id(-1001234567890).id.ToPlain())

	// Every error tells the model what to pass instead.
	invalid := map[string]string{
		"":                                "empty",
		"   ":                             "empty",
		"0":                               "not a valid chat ID",
		"99999999999999999999999":         "too large",
		"+12":                             "not a valid phone number",
		"+1555abc":                        "not a valid phone number",
		"hello world":                     "not a valid chat reference",
		"@":                               "not a valid chat reference",
		"_name":                           "not a valid chat reference",
		"name_":                           "not a valid chat reference",
		"na__me":                          "not a valid chat reference",
		"имя":                             "not a valid chat reference",
		"https://t.me/+AbCdEf":            "invite link",
		"https://t.me/joinchat/AbCdEf":    "invite link",
		"t.me/+AbCdEf":                    "invite link",
		"https://t.me/addstickers/Pack":   "does not point to a chat",
		"https://t.me/c/notanumber/1":     "does not point to a chat",
		"https://t.me/":                   "does not point to a chat",
		"https://example.com/durov":       "does not point to a chat",
		"ftp://t.me/durov":                "does not point to a chat",
		"tg://join?invite=abc":            "does not point to a chat",
		"tg://resolve?phone=1":            "does not point to a chat",
		"https://t.me/s":                  "does not point to a chat",
		"https://t.me/share/url?url=x":    "does not point to a chat",
		"https://t.me/$invoice":           "does not point to a chat",
		"-99999999999999999":              "not a valid chat ID",
		"https://t.me/c/9999999999999999": "not a valid chat ID",
	}
	for in, want := range invalid {
		_, err := parsePeerRef(in)
		require.Error(t, err, in)
		require.Contains(t, err.Error(), want, in)
	}

	_, err := parsePeerRef("0")
	require.Contains(t, err.Error(), "list_chats")
	_, err = parsePeerRef("hello world")
	require.Contains(t, err.Error(), "@username")
}

func TestValidUsername(t *testing.T) {
	for _, ok := range []string{"durov", "a1", "some_long_name_2", "abcdefghijklmnopqrstuvwxyz012345"} {
		require.True(t, validUsername(ok), ok)
	}
	for _, bad := range []string{"", "1abc", "_abc", "abc_", "a__b", "Abc", "a-b", "a.b", "abcdefghijklmnopqrstuvwxyz0123456"} {
		require.False(t, validUsername(bad), bad)
	}
}
