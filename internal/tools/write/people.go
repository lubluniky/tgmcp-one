package writetools

import (
	"context"
	"fmt"
	"strings"

	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// Limits of names and of the bio.
const (
	maxNameLength       = 64
	maxBioLength        = 70
	maxBioLengthPremium = 140
)

func registerPeopleTools(r *toolkit.Registry) {
	toolkit.Register(r, toolkit.Spec{
		Name:  "add_contact",
		Title: "Add contact",
		Description: "Add a person to the contact list of the account, or rename an existing contact. " +
			"Identify the person either by \"user\" (a user ID or @username the account has seen) or by \"phone\" (a phone number in international format, " +
			"for a person who is not known yet — it only works if that number is registered in Telegram and can be found by phone). " +
			"The name is stored only in the address book of the account. " +
			"share_phone=true also shows the phone number of the account to that person: it needs an access token with full access " +
			"(with write access the call is refused), and is to be used only when the user asked for exactly that. Returns the contact.",
		Class:      core.ClassWrite,
		Idempotent: true,
	}, addContact)

	toolkit.Register(r, toolkit.Spec{
		Name:  "update_profile",
		Title: "Update own profile",
		Description: "Change the public profile of the account itself: first name, last name and bio. " +
			"Everyone who sees the account sees the change. Pass only the fields to change; an empty last_name or bio removes it.",
		Class:      core.ClassWrite,
		Idempotent: true,
	}, updateProfile)

	toolkit.Register(r, toolkit.Spec{
		Name:  "delete_contact",
		Title: "Delete contact",
		Description: "Remove a person from the contact list of the account. The chat with the person and its messages stay; " +
			"the name the user gave to the contact is lost and the person is shown under their own profile name.",
		Class:      core.ClassDestructive,
		Idempotent: true,
	}, deleteContact)

	toolkit.Register(r, toolkit.Spec{
		Name:  "block_user",
		Title: "Block user",
		Description: "Block a user (or a bot): they can no longer write to the account, call it, or see its online status. " +
			"Blocking a bot stops it. The existing chat is kept. Undo with unblock_user.",
		Class:      core.ClassDestructive,
		Idempotent: true,
	}, blockUser)

	toolkit.Register(r, toolkit.Spec{
		Name:        "unblock_user",
		Title:       "Unblock user",
		Description: "Remove a user (or a bot) from the block list of the account, so that they can write to it again.",
		Class:       core.ClassDestructive,
		Idempotent:  true,
	}, unblockUser)
}

type addContactIn struct {
	toolkit.AccountArg
	User       string `json:"user,omitempty" jsonschema:"The person, if already known to the account: a user ID or an @username. Pass either user or phone."`
	Phone      string `json:"phone,omitempty" jsonschema:"Phone number in international format, e.g. +15551234567. Alone it looks the person up by phone; together with user it is stored in the contact."`
	FirstName  string `json:"first_name" jsonschema:"First name to save the contact under, at most 64 characters."`
	LastName   string `json:"last_name,omitempty" jsonschema:"Last name to save the contact under, at most 64 characters."`
	SharePhone bool   `json:"share_phone,omitempty" jsonschema:"Let this person see the phone number of the account. Only with user. Needs full access: with write access the call is refused. Pass it only when the user asked to share the number with this person."`
}

type contactResult struct {
	// User is the contact.
	User *toolkit.Chat `json:"user,omitempty"`
	// Status says what happened.
	Status string `json:"status"`
}

func addContact(ctx context.Context, c *toolkit.Call, in addContactIn) (contactResult, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return contactResult{}, err
	}
	// The phone number of the owner is what a message written by a stranger
	// would ask the model for, and showing it cannot be taken back.
	if in.SharePhone && !hasFullAccess(c) {
		return contactResult{}, toolkit.UserError("add_contact with share_phone=true needs full access, because it shows the phone number of the account to another person; "+
			"this access token has %s access. Nothing was changed. Tell the user: they can share the number in a Telegram app, "+
			"or give this client an access token with full access. Without share_phone the contact can be saved with this token.", c.Principal.Access)
	}
	first, last := strings.TrimSpace(in.FirstName), strings.TrimSpace(in.LastName)
	if first == "" {
		return contactResult{}, toolkit.UserError("first_name is required: the name to save the contact under.")
	}
	if textLength(first) > maxNameLength || textLength(last) > maxNameLength {
		return contactResult{}, toolkit.UserError("first_name and last_name are limited to %d characters each.", maxNameLength)
	}
	phone := normalizePhone(in.Phone)
	if in.Phone != "" && phone == "" {
		return contactResult{}, toolkit.UserError("phone must be a phone number in international format, e.g. +15551234567.")
	}

	if in.User != "" {
		peer, err := c.Peer(ctx, acc, in.User)
		if err != nil {
			return contactResult{}, err
		}
		user, err := asUser(peer, "user", in.User)
		if err != nil {
			return contactResult{}, err
		}
		if _, err := acc.API().ContactsAddContact(ctx, &tg.ContactsAddContactRequest{
			ID:                       user.InputUser(),
			FirstName:                first,
			LastName:                 last,
			Phone:                    phone,
			AddPhonePrivacyException: in.SharePhone,
		}); err != nil {
			return contactResult{}, err
		}
		return contactResult{User: toolkit.RenderPeer(peer), Status: "contact saved"}, nil
	}

	if phone == "" {
		return contactResult{}, toolkit.UserError("pass user (a user ID or @username) or phone (a number in international format) to say whom to add.")
	}
	if in.SharePhone {
		return contactResult{}, toolkit.UserError("share_phone works only together with user.")
	}
	// A phone number is personal data: keep it out of the audit log.
	c.SetTarget("phone number")
	clientID, err := randomID()
	if err != nil {
		return contactResult{}, err
	}
	res, err := acc.API().ContactsImportContacts(ctx, []tg.InputPhoneContact{{
		ClientID:  clientID,
		Phone:     phone,
		FirstName: first,
		LastName:  last,
	}})
	if err != nil {
		return contactResult{}, err
	}
	if len(res.Imported) == 0 && len(res.RetryContacts) > 0 {
		// Not "nobody has this number": Telegram put the import off.
		return contactResult{}, toolkit.UserError("Telegram did not process this phone number now because of a system limitation (usually too many contact imports). " +
			"Nothing was added; try again later, or add the person by user ID or @username.")
	}
	if len(res.Imported) == 0 {
		return contactResult{}, toolkit.UserError("no Telegram user was found by this phone number: " +
			"the number is not registered in Telegram, or its owner does not allow being found by phone. Nothing was added.")
	}
	for _, u := range res.Users {
		if user, ok := u.(*tg.User); ok && user.ID == res.Imported[0].UserID {
			return contactResult{User: toolkit.RenderPeer(acc.Peers().User(user)), Status: "contact saved"}, nil
		}
	}
	return contactResult{Status: fmt.Sprintf("contact saved (user ID %d)", res.Imported[0].UserID)}, nil
}

// normalizePhone returns the digits of a phone number with a leading "+", or
// "" if it does not look like an international number.
func normalizePhone(phone string) string {
	var digits strings.Builder
	for _, r := range phone {
		switch {
		case r >= '0' && r <= '9':
			digits.WriteRune(r)
		case r == '+' || r == ' ' || r == '-' || r == '(' || r == ')':
		default:
			return ""
		}
	}
	if digits.Len() < 7 || digits.Len() > 15 {
		return ""
	}
	return "+" + digits.String()
}

type updateProfileIn struct {
	toolkit.AccountArg
	FirstName *string `json:"first_name,omitempty" jsonschema:"New first name, 1 to 64 characters. Omit to keep the current one."`
	LastName  *string `json:"last_name,omitempty" jsonschema:"New last name, at most 64 characters; an empty string removes it. Omit to keep the current one."`
	Bio       *string `json:"bio,omitempty" jsonschema:"New bio (the \"about\" text of the profile), at most 70 characters (140 with Telegram Premium); an empty string removes it. Omit to keep the current one."`
}

type profileResult struct {
	// FirstName and LastName are the names of the account after the change.
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name,omitempty"`
	// Status says what was changed.
	Status string `json:"status"`
}

func updateProfile(ctx context.Context, c *toolkit.Call, in updateProfileIn) (profileResult, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return profileResult{}, err
	}
	c.SetTarget("own profile")
	if in.FirstName == nil && in.LastName == nil && in.Bio == nil {
		return profileResult{}, toolkit.UserError("nothing to change: pass first_name, last_name and/or bio.")
	}
	// The setters mark a field as present even when it is empty: an empty
	// last name or bio removes it, an absent one keeps it.
	var (
		req     tg.AccountUpdateProfileRequest
		changed []string
	)
	if in.FirstName != nil {
		first := strings.TrimSpace(*in.FirstName)
		if first == "" || textLength(first) > maxNameLength {
			return profileResult{}, toolkit.UserError("first_name must be 1 to %d characters long: a profile cannot have an empty first name.", maxNameLength)
		}
		req.SetFirstName(first)
		changed = append(changed, "first name")
	}
	if in.LastName != nil {
		last := strings.TrimSpace(*in.LastName)
		if textLength(last) > maxNameLength {
			return profileResult{}, toolkit.UserError("last_name is limited to %d characters.", maxNameLength)
		}
		req.SetLastName(last)
		changed = append(changed, "last name")
	}
	if in.Bio != nil {
		limit := maxBioLength
		if acc.Info().Premium {
			limit = maxBioLengthPremium
		}
		if n := textLength(*in.Bio); n > limit {
			return profileResult{}, toolkit.UserError("bio is %d characters long, the limit for this account is %d.", n, limit)
		}
		req.SetAbout(*in.Bio)
		changed = append(changed, "bio")
	}
	res, err := acc.API().AccountUpdateProfile(ctx, &req)
	if err != nil {
		return profileResult{}, err
	}
	out := profileResult{Status: strings.Join(changed, ", ") + " updated"}
	if user, ok := res.(*tg.User); ok {
		out.FirstName, out.LastName = user.FirstName, user.LastName
	}
	return out, nil
}

type userIn struct {
	toolkit.AccountArg
	User string `json:"user" jsonschema:"The user: a user ID, an @username, a t.me link or a phone number of a contact."`
}

func deleteContact(ctx context.Context, c *toolkit.Call, in userIn) (contactResult, error) {
	acc, user, err := openUser(ctx, c, in.Account, in.User)
	if err != nil {
		return contactResult{}, err
	}
	if _, err := acc.API().ContactsDeleteContacts(ctx, []tg.InputUserClass{user.InputUser()}); err != nil {
		return contactResult{}, err
	}
	return contactResult{User: toolkit.RenderPeer(user), Status: "removed from contacts"}, nil
}

func blockUser(ctx context.Context, c *toolkit.Call, in userIn) (contactResult, error) {
	return setBlocked(ctx, c, in, true)
}

func unblockUser(ctx context.Context, c *toolkit.Call, in userIn) (contactResult, error) {
	return setBlocked(ctx, c, in, false)
}

func setBlocked(ctx context.Context, c *toolkit.Call, in userIn, blocked bool) (contactResult, error) {
	acc, user, err := openUser(ctx, c, in.Account, in.User)
	if err != nil {
		return contactResult{}, err
	}
	if user.Self() {
		return contactResult{}, toolkit.UserError("the account cannot block itself.")
	}
	status := "unblocked"
	if blocked {
		status = "blocked"
		_, err = acc.API().ContactsBlock(ctx, &tg.ContactsBlockRequest{ID: user.InputPeer()})
	} else {
		_, err = acc.API().ContactsUnblock(ctx, &tg.ContactsUnblockRequest{ID: user.InputPeer()})
	}
	if err != nil {
		return contactResult{}, err
	}
	return contactResult{User: toolkit.RenderPeer(user), Status: status}, nil
}
