package readtools

import (
	"context"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

func registerAccountTools(r *toolkit.Registry) {
	toolkit.Register(r, readSpec("list_accounts", "List accounts",
		`List the Telegram accounts connected to tgmcp that this connection may use. Call it when the user refers to an account ("my work account"), to find the default account, or when another tool reports that an account is not ready. Returns for each account its ID (pass it as the "account" argument of other tools), label, name, @username, whether it is the default, its state ("ready" means usable; anything else means the user must sign in on the tgmcp settings page) and whether it is read-only.`),
		listAccounts)

	toolkit.Register(r, readSpec("get_me", "Get own profile",
		`Get the profile of the Telegram user an account is signed in as: user ID, name, @username, phone number and Premium status. Use it to learn who "I" am in conversations (messages with "out": true are sent by this user). For the list of accounts use list_accounts instead.`),
		getMe)
}

// Account describes a connected Telegram account.
type Account struct {
	// ID is the account ID to pass as the "account" argument.
	ID    string `json:"id"`
	Label string `json:"label,omitempty"`
	// Name is the display name of the Telegram user.
	Name     string `json:"name,omitempty"`
	Username string `json:"username,omitempty"`
	Phone    string `json:"phone,omitempty"`
	// UserID is the Telegram user ID of the account.
	UserID    int64 `json:"user_id,omitempty"`
	IsDefault bool  `json:"is_default,omitempty"`
	// State is "ready" when the account can be used; otherwise "stopped",
	// "connecting", "auth_required" or "error".
	State string `json:"state"`
	// Problem explains a state other than "ready".
	Problem string `json:"problem,omitempty"`
	// ReadOnly: only read tools work on this account.
	ReadOnly bool `json:"read_only,omitempty"`
	Premium  bool `json:"premium,omitempty"`
	// Frozen: Telegram froze the account; it can only read.
	Frozen bool `json:"frozen,omitempty"`
}

func renderAccount(info core.AccountInfo) Account {
	acc := Account{
		ID:        info.ID,
		Label:     info.Label,
		Username:  info.Username,
		Phone:     info.Phone,
		UserID:    info.UserID,
		IsDefault: info.IsDefault,
		State:     string(info.State),
		Problem:   info.Error,
		ReadOnly:  info.ReadOnly,
		Premium:   info.Premium,
		Frozen:    info.Frozen,
	}
	// DisplayName prefers the label; the name is the person.
	unlabeled := info
	unlabeled.Label = ""
	if name := unlabeled.DisplayName(); name != info.ID {
		acc.Name = name
	}
	return acc
}

type listAccountsIn struct{}

type listAccountsOut struct {
	Accounts []Account `json:"accounts"`
	// Note explains an empty list.
	Note string `json:"note,omitempty"`
}

func listAccounts(_ context.Context, c *toolkit.Call, _ listAccountsIn) (listAccountsOut, error) {
	out := listAccountsOut{Accounts: []Account{}}
	for _, info := range c.Manager().Accounts() {
		if c.AllowsAccount(info.ID) {
			out.Accounts = append(out.Accounts, renderAccount(info))
		}
	}
	if len(out.Accounts) == 0 {
		out.Note = "No Telegram account is available to this connection. The user has to sign in on the tgmcp settings page (run \"tgmcp open\")."
	}
	return out, nil
}

type getMeIn struct {
	toolkit.AccountArg
}

type getMeOut struct {
	Account Account       `json:"account"`
	User    *toolkit.User `json:"user"`
}

func getMe(_ context.Context, c *toolkit.Call, in getMeIn) (getMeOut, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return getMeOut{}, err
	}
	self := acc.Self()
	if self == nil {
		return getMeOut{}, core.ErrNotReady
	}
	info := acc.Info()
	// Whether an account is the default one is known to the manager only.
	for _, listed := range c.Manager().Accounts() {
		if listed.ID == info.ID {
			info.IsDefault = listed.IsDefault
		}
	}
	return getMeOut{Account: renderAccount(info), User: toolkit.RenderUser(self)}, nil
}
