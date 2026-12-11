package tgcore

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"
)

// The error of a failed tool call is stored in the audit log. An invite link
// is a credential for the chat and a phone number is personal data: neither
// may be repeated in the error of a chat reference that could not be used,
// in whatever form the reference carried it.
func TestPeerRefErrorsDoNotRepeatInviteLinksAndPhones(t *testing.T) {
	const hash = "AbCdEf0123456789"
	cases := []struct {
		ref string
		// secrets are the parts of ref that must not show up in the error.
		secrets []string
		// want is a part of the error, to be sure which check refused ref.
		want string
	}{
		// Invite links.
		{"https://t.me/+" + hash, []string{hash}, "invite link"},
		{"t.me/+" + hash, []string{hash}, "invite link"},
		{"https://t.me/joinchat/" + hash, []string{hash}, "invite link"},
		{"https://telegram.me/JoinChat/" + hash + "?x=1", []string{hash}, "invite link"},
		{"tg://join?invite=" + hash, []string{hash}, "does not point to a chat"},
		{"https://t.me/addlist/" + hash, []string{hash}, "does not point to a chat"},
		// An invite hash that fails another check first.
		{"+" + hash, []string{hash}, "not a valid phone number"},
		{"joinchat/" + hash, []string{hash}, "not a valid chat reference"},
		{"https://example.com/+" + hash, []string{hash}, "does not point to a chat"},
		{"ftp://t.me/+" + hash, []string{hash}, "does not point to a chat"},
		{"https://t.me/c/9999999999999999/5?invite=" + hash, []string{hash, "9999999999999999"}, "not a valid chat ID"},
		// A token of a bot behind a name that is not a username.
		{"https://t.me/some-bot?start=" + hash, []string{hash, "some-bot"}, "not a valid chat reference"},
		{"tg://resolve?domain=some-bot&start=" + hash, []string{hash, "some-bot"}, "not a valid chat reference"},
		// Phone numbers.
		{"+1 555 123 4567 ext 89", []string{"555", "4567"}, "not a valid phone number"},
		{"+1555123456789012345", []string{"1555123456789012345"}, "not a valid phone number"},
		{"+1555abc", []string{"1555"}, "not a valid phone number"},
		{"1 (555) 123-45-67", []string{"555", "123-45"}, "not a valid chat reference"},
		{"8-800-555-35-35", []string{"800", "555"}, "not a valid chat reference"},
		{"https://t.me/+1555123456789012345", []string{"1555123456789012345"}, "invite link"},
		{"tg://resolve?phone=1555123456789012345", []string{"1555123456789012345"}, "does not point to a chat"},
		{"tg://resolve?phone=15551234567&domain=some-bot", []string{"15551234567", "some-bot"}, "not a valid chat reference"},
		{"tg://call?phone=15551234567", []string{"15551234567"}, "does not point to a chat"},
		{"https://t.me/contact/15551234567", []string{"15551234567"}, "does not point to a chat"},
	}
	for _, c := range cases {
		_, err := parsePeerRef(c.ref)
		require.Error(t, err, c.ref)
		text := err.Error()
		require.Contains(t, text, c.want, c.ref)
		require.NotContains(t, text, c.ref, "the reference is repeated")
		for _, secret := range c.secrets {
			require.NotContains(t, text, secret, c.ref)
			require.NotContains(t, strings.ToLower(text), strings.ToLower(secret), c.ref)
		}
		// The error still says what to pass instead.
		require.True(t, strings.Contains(text, "list_chats") || strings.Contains(text, "@username"), text)
	}

	// A plain number is a chat ID and is named, so that the model sees which
	// of the IDs it passed was refused.
	_, err := parsePeerRef("0")
	require.ErrorContains(t, err, `"0" is not a valid chat ID`)
	_, err = parsePeerRef("-99999999999999999")
	require.ErrorContains(t, err, `"-99999999999999999" is not a valid chat ID`)
}

// A phone number that belongs to no contact is not repeated either.
func TestUnknownPhoneIsNotRepeated(t *testing.T) {
	// An account without contacts.
	api := tg.NewClient(invokerFunc(func(_ context.Context, input bin.Encoder, output bin.Decoder) error {
		box, ok := output.(*tg.ContactsContactsBox)
		if _, isContacts := input.(*tg.ContactsGetContactsRequest); !isContacts || !ok {
			t.Errorf("unexpected request %T", input)
			return context.Canceled
		}
		box.Contacts = &tg.ContactsContacts{}
		return nil
	}))
	rt := &runtime{peers: peers.Options{}.Build(api)}

	const phone = "15559998877"
	ref, err := parsePeerRef("+1 (555) 999-88-77")
	require.NoError(t, err)
	require.Equal(t, peerRef{kind: refPhone, phone: phone}, ref)

	_, err = rt.resolve(context.Background(), ref)
	require.ErrorContains(t, err, "No contact has this phone number")
	require.ErrorContains(t, err, "@username", "the error says what to use instead")
	for _, part := range []string{phone, "5559998877", "999", "8877"} {
		require.NotContains(t, err.Error(), part)
	}
}
