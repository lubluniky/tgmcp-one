package writetools

import (
	"strings"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/stretchr/testify/assert"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

func TestAddContact(t *testing.T) {
	t.Run("known user", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.ContactsAddContactRequest) {
			assert.Equal(t, userInput, req.ID)
			assert.Equal(t, "Alice", req.FirstName)
			assert.Equal(t, "Smith", req.LastName)
			assert.Equal(t, "+15551234567", req.Phone)
			assert.True(t, req.AddPhonePrivacyException)
		})
		out := e.call("add_contact", args{
			"user": "@alice", "first_name": " Alice ", "last_name": "Smith", "phone": "+1 (555) 123-4567", "share_phone": true,
		})
		assert.EqualValues(t, userID, number(t, out, "user", "id"))
	})

	// Showing the phone number of the owner to somebody is what a message
	// from a stranger would ask for: it needs full access, although
	// add_contact is a write tool.
	t.Run("share_phone needs full access", func(t *testing.T) {
		e := newEnv(t)
		// Nothing is scripted: the refusal must not reach Telegram.
		e.CallAs(writePrincipal, "add_contact", map[string]any{"user": "@alice", "first_name": "Alice", "share_phone": true}).
			RequireError("needs full access", "has write access", "Nothing was changed", "Tell the user")

		expect(e, &tg.Updates{}, func(req *tg.ContactsAddContactRequest) {
			assert.True(t, req.AddPhonePrivacyException)
		})
		e.callAs(remotePrincipal, "add_contact", args{"user": "@alice", "first_name": "Alice", "share_phone": true})
	})

	t.Run("a contact is saved with write access", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.ContactsAddContactRequest) {
			assert.Equal(t, userInput, req.ID)
			assert.False(t, req.AddPhonePrivacyException)
		})
		out := e.callAs(writePrincipal, "add_contact", args{"user": "@alice", "first_name": "Alice"})
		assert.Equal(t, "contact saved", out["status"])
	})

	t.Run("by phone number", func(t *testing.T) {
		e := newEnv(t)
		found := &tg.ContactsImportedContacts{
			Imported: []tg.ImportedContact{{UserID: 42, ClientID: 1}},
			Users:    []tg.UserClass{&tg.User{ID: 42, AccessHash: 4242, FirstName: "Bob"}},
		}
		expect(e, found, func(req *tg.ContactsImportContactsRequest) {
			if assert.Len(t, req.Contacts, 1) {
				assert.Equal(t, "+15557654321", req.Contacts[0].Phone)
				assert.Equal(t, "Bob", req.Contacts[0].FirstName)
				assert.NotZero(t, req.Contacts[0].ClientID)
			}
		})
		out := e.call("add_contact", args{"phone": "+15557654321", "first_name": "Bob"})
		assert.EqualValues(t, 42, number(t, out, "user", "id"))
		// A phone number is personal data: it must not reach the audit log.
		assert.NotContains(t, toJSON(t, e.Audit.Recent(1)[0]), "5557654321")
	})

	t.Run("phone not on Telegram", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.ContactsImportedContacts{}, func(*tg.ContactsImportContactsRequest) {})
		e.callErr("add_contact", args{"phone": "+15557654321", "first_name": "Bob"}, "no Telegram user was found")
	})

	// Telegram can put an import off (retry_contacts): that does not mean
	// that the number is not registered.
	t.Run("import put off by Telegram", func(t *testing.T) {
		e := newEnv(t)
		var clientID int64
		e.Mock.ExpectFunc(typed(e, func(req *tg.ContactsImportContactsRequest) {
			if assert.Len(t, req.Contacts, 1) {
				clientID = req.Contacts[0].ClientID
			}
		})).ThenResult(&tg.ContactsImportedContacts{RetryContacts: []int64{1}})
		msg := e.callErr("add_contact", args{"phone": "+15557654321", "first_name": "Bob"}, "try again later")
		assert.NotContains(t, msg, "no Telegram user was found")
		assert.NotZero(t, clientID)
	})

	t.Run("validation", func(t *testing.T) {
		e := newEnv(t)
		e.callErr("add_contact", args{"user": userRef, "first_name": " "}, "first_name is required")
		e.callErr("add_contact", args{"first_name": "Bob"}, "pass user")
		e.callErr("add_contact", args{"phone": "call me", "first_name": "Bob"}, "international format")
		e.callErr("add_contact", args{"user": groupRef, "first_name": "Bob"}, "not a user")
		e.callErr("add_contact", args{"phone": "+15557654321", "first_name": "Bob", "share_phone": true}, "share_phone")
	})
}

func TestUpdateProfile(t *testing.T) {
	t.Run("only the given fields are sent", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.User{ID: selfID, FirstName: "Neo", LastName: "Anderson"}, func(req *tg.AccountUpdateProfileRequest) {
			first, ok := req.GetFirstName()
			assert.True(t, ok)
			assert.Equal(t, "Neo", first)
			_, ok = req.GetLastName()
			assert.False(t, ok, "an omitted last name must stay unchanged")
			_, ok = req.GetAbout()
			assert.False(t, ok)
		})
		out := e.call("update_profile", args{"first_name": "Neo"})
		assert.Equal(t, "Neo", out["first_name"])
		assert.Equal(t, "Anderson", out["last_name"])
		assert.Equal(t, "first name updated", out["status"])
	})

	t.Run("empty strings remove the last name and the bio", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.User{ID: selfID, FirstName: "Me"}, func(req *tg.AccountUpdateProfileRequest) {
			_, ok := req.GetFirstName()
			assert.False(t, ok)
			last, ok := req.GetLastName()
			assert.True(t, ok, "an empty last name must be sent to remove it")
			assert.Empty(t, last)
			about, ok := req.GetAbout()
			assert.True(t, ok)
			assert.Empty(t, about)
		})
		e.call("update_profile", args{"last_name": "", "bio": ""})
	})

	t.Run("bio limit depends on Premium", func(t *testing.T) {
		e := newEnv(t)
		bio := strings.Repeat("b", 100)
		e.callErr("update_profile", args{"bio": bio}, "limit for this account is 70")

		e.Account.Update(func(info *core.AccountInfo) { info.Premium = true })
		expect(e, &tg.User{ID: selfID, FirstName: "Me"}, func(req *tg.AccountUpdateProfileRequest) {
			assert.Equal(t, bio, req.About)
		})
		e.call("update_profile", args{"bio": bio})
	})

	t.Run("validation", func(t *testing.T) {
		e := newEnv(t)
		e.callErr("update_profile", args{}, "nothing to change")
		e.callErr("update_profile", args{"first_name": ""}, "empty first name")
	})
}

func TestDeleteContact(t *testing.T) {
	e := newEnv(t)
	expect(e, &tg.Updates{}, func(req *tg.ContactsDeleteContactsRequest) {
		assert.Equal(t, []tg.InputUserClass{userInput}, req.ID)
	})
	out := e.call("delete_contact", args{"user": userRef})
	assert.Equal(t, "removed from contacts", out["status"])
	e.callErr("delete_contact", args{"user": superRef}, "not a user")
	e.callErr("delete_contact", args{"user": ""}, "user is required")
}

func TestBlockUser(t *testing.T) {
	e := newEnv(t)
	expect(e, &tg.BoolTrue{}, func(req *tg.ContactsBlockRequest) {
		assert.Equal(t, tg.InputPeerClass(botPeer), req.ID)
		assert.False(t, req.MyStoriesFrom)
	})
	assert.Equal(t, "blocked", e.call("block_user", args{"user": "@somebot"})["status"])

	expect(e, &tg.BoolTrue{}, func(req *tg.ContactsUnblockRequest) {
		assert.Equal(t, tg.InputPeerClass(userPeer), req.ID)
	})
	assert.Equal(t, "unblocked", e.call("unblock_user", args{"user": userRef})["status"])

	e.callErr("block_user", args{"user": "me"}, "cannot block itself")
	e.callErr("block_user", args{"user": groupRef}, "not a user")
}
