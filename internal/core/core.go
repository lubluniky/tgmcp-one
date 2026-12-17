// Package core holds the contract shared by every tgmcp package: account and
// login types, access levels, and the interfaces between the Telegram layer
// (internal/tgcore), the MCP layer (internal/mcpserver, internal/toolkit,
// internal/tools/...), the admin web UI (internal/web) and the daemon/CLI.
//
// Anything exported here is a FROZEN CONTRACT while packages are developed in
// parallel: add to it if you must, but do not rename or change signatures.
package core

import (
	"context"
	"errors"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"
)

// MaxAccounts is the hard limit of Telegram accounts per installation, like
// the official apps without Premium. It is enforced by the Manager, not only
// by the UI.
const MaxAccounts = 3

// Access is what a caller of the MCP endpoint may do.
type Access string

const (
	// AccessRead allows only tools that do not change anything.
	AccessRead Access = "read"
	// AccessWrite additionally allows changes that add or edit: sending,
	// editing messages the account may edit, marking as read, reacting, joining
	// chats, etc.
	AccessWrite Access = "write"
	// AccessFull additionally allows what cannot be undone or gives private
	// data away: deleting messages or chats, leaving chats, banning, blocking,
	// etc., and the options of write tools that ask for it (unpinning every
	// message of a chat, showing the phone number of the account).
	AccessFull Access = "full"
)

// Valid reports whether a is a known access level.
func (a Access) Valid() bool {
	switch a {
	case AccessRead, AccessWrite, AccessFull:
		return true
	}
	return false
}

// Allows reports whether access level a may call a tool of the given class.
func (a Access) Allows(c ToolClass) bool {
	switch c {
	case ClassRead:
		return a.Valid()
	case ClassWrite:
		return a == AccessWrite || a == AccessFull
	case ClassDestructive:
		return a == AccessFull
	}
	return false
}

// ToolClass classifies an MCP tool by its side effects.
type ToolClass string

const (
	ClassRead        ToolClass = "read"
	ClassWrite       ToolClass = "write"
	ClassDestructive ToolClass = "destructive"
)

// AccountState is the lifecycle state of an account.
type AccountState string

const (
	// StateStopped: the client is not running, e.g. API credentials are not
	// configured yet. See AccountInfo.Error for the reason.
	StateStopped AccountState = "stopped"
	// StateConnecting: the client is (re)connecting to Telegram.
	StateConnecting AccountState = "connecting"
	// StateAuthRequired: connected, but not signed in — a login is needed
	// (new account, or the session was terminated from another device).
	StateAuthRequired AccountState = "auth_required"
	// StateReady: signed in and usable by tools.
	StateReady AccountState = "ready"
	// StateError: the client stopped with a fatal error, see AccountInfo.Error.
	StateError AccountState = "error"
)

// AccountInfo is a snapshot of an account, safe to serialize to the UI, the
// CLI and MCP clients. It never contains secrets.
type AccountInfo struct {
	// ID is the stable local identifier of the account (short random string).
	ID string `json:"id"`
	// Label is a user-chosen name, e.g. "work". May be empty.
	Label     string       `json:"label,omitempty"`
	State     AccountState `json:"state"`
	Error     string       `json:"error,omitempty"`
	IsDefault bool         `json:"is_default"`
	// ReadOnly forbids every non-read tool on this account, for any token.
	ReadOnly bool `json:"read_only"`

	// Telegram identity, known after the first successful login.
	UserID    int64  `json:"user_id,omitempty"`
	FirstName string `json:"first_name,omitempty"`
	LastName  string `json:"last_name,omitempty"`
	Username  string `json:"username,omitempty"`
	Phone     string `json:"phone,omitempty"`
	Premium   bool   `json:"premium,omitempty"`

	// Frozen is set when Telegram froze the account (read-only until appeal).
	Frozen    bool      `json:"frozen,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// DisplayName returns the best human-readable name of the account.
func (a AccountInfo) DisplayName() string {
	switch {
	case a.Label != "":
		return a.Label
	case a.FirstName != "" || a.LastName != "":
		if a.LastName == "" {
			return a.FirstName
		}
		if a.FirstName == "" {
			return a.LastName
		}
		return a.FirstName + " " + a.LastName
	case a.Username != "":
		return "@" + a.Username
	case a.Phone != "":
		return "+" + a.Phone
	}
	return a.ID
}

// AccountPatch changes user-editable account properties. Nil fields are kept.
type AccountPatch struct {
	Label    *string `json:"label,omitempty"`
	ReadOnly *bool   `json:"read_only,omitempty"`
}

// LoginStep is the current step of an interactive login.
type LoginStep string

const (
	// LoginStepStart: the login session exists and the client is connected;
	// waiting for the user to choose a phone number or QR login.
	LoginStepStart LoginStep = "start"
	// LoginStepCode: a login code was sent; waiting for LoginSubmitCode.
	LoginStepCode LoginStep = "code"
	// LoginStepPassword: the account has two-step verification; waiting for
	// LoginSubmitPassword.
	LoginStepPassword LoginStep = "password"
	// LoginStepQR: a QR code is displayed; waiting for it to be scanned.
	LoginStepQR LoginStep = "qr"
	// LoginStepDone: signed in. LoginStatus.Account is set.
	LoginStepDone LoginStep = "done"
	// LoginStepFailed: the login session is dead (fatal error, cancel or
	// timeout). A recoverable mistake, e.g. a wrong code, does NOT move to this
	// step: the step stays the same and LoginStatus.Error is set.
	LoginStepFailed LoginStep = "failed"
)

// LoginStatus is the state of an interactive login, as shown by the web UI.
// It never contains the login code or the 2FA password.
type LoginStatus struct {
	AccountID string    `json:"account_id"`
	Step      LoginStep `json:"step"`
	// Phone is the number the code was sent to (digits, international format).
	Phone string `json:"phone,omitempty"`

	// Code delivery details, for LoginStepCode.
	//
	// CodeType is one of: "app" (sent to other Telegram apps), "sms", "call",
	// "flash_call", "missed_call", "email", "fragment", "unknown".
	CodeType   string `json:"code_type,omitempty"`
	CodeLength int    `json:"code_length,omitempty"`
	// NextCodeType is how the code is sent on resend ("" if resend is
	// unavailable), same values as CodeType.
	NextCodeType string `json:"next_code_type,omitempty"`
	// ResendAt is when LoginResendCode becomes available (zero if unknown).
	ResendAt time.Time `json:"resend_at,omitzero"`

	// PasswordHint is the 2FA hint, for LoginStepPassword.
	PasswordHint string `json:"password_hint,omitempty"`

	// QR login details, for LoginStepQR. QRURL is the tg://login?token=... link
	// to render as a QR code; it is replaced when the token expires.
	QRURL     string    `json:"qr_url,omitempty"`
	QRExpires time.Time `json:"qr_expires,omitzero"`

	// Error is a human-readable description of the last failure, ErrorCode its
	// machine-readable code: a Telegram RPC error type such as
	// "PHONE_CODE_INVALID", "PHONE_CODE_EXPIRED", "PHONE_NUMBER_INVALID",
	// "PASSWORD_HASH_INVALID", "FLOOD_WAIT", or a local code:
	//
	//   - "account_exists": this Telegram user is already connected;
	//   - "account_mismatch": a re-login signed in a different Telegram user;
	//   - "signup_required", "email_setup_required", "payment_required": the
	//     code cannot be delivered to this number by tgmcp; the step returns to
	//     LoginStepStart so that the QR login can be used instead;
	//   - "resend_unavailable": Telegram offers no other delivery method;
	//   - "connection": Telegram is unreachable;
	//   - "timeout", "expired", "canceled", "internal".
	Error     string `json:"error,omitempty"`
	ErrorCode string `json:"error_code,omitempty"`
	// RetryAfter is how many seconds to wait before retrying (FLOOD_WAIT).
	RetryAfter int `json:"retry_after,omitempty"`

	// Account is set once Step is LoginStepDone.
	Account *AccountInfo `json:"account,omitempty"`
}

// NotificationKind tells what changed.
type NotificationKind string

const (
	// NotifyAccount: an account was added, removed or changed state/properties.
	NotifyAccount NotificationKind = "account"
	// NotifyLogin: the LoginStatus of an account changed.
	NotifyLogin NotificationKind = "login"
)

// Notification is a change event for live UIs. It only says what changed; the
// receiver re-reads the state via Manager.
type Notification struct {
	Kind      NotificationKind `json:"kind"`
	AccountID string           `json:"account_id"`
}

// Sentinel errors. Implementations wrap them, callers match with errors.Is.
var (
	// ErrAccountLimit: MaxAccounts accounts already exist (counting logins in
	// progress).
	ErrAccountLimit = errors.New("account limit reached: at most 3 accounts are supported")
	// ErrAccountNotFound: no account matches the reference.
	ErrAccountNotFound = errors.New("account not found")
	// ErrNoAccounts: no account is configured at all.
	ErrNoAccounts = errors.New("no Telegram account is connected: open the tgmcp settings page and sign in")
	// ErrNotReady: the account exists but is not signed in / not connected.
	ErrNotReady = errors.New("account is not ready")
	// ErrNoCredentials: Telegram API credentials (api_id/api_hash) are not set.
	ErrNoCredentials = errors.New("Telegram API credentials are not configured: set api_id and api_hash in the tgmcp settings")
	// ErrNoLogin: there is no login in progress for the account.
	ErrNoLogin = errors.New("no login in progress")
	// ErrLoginState: the call does not fit the current login step.
	ErrLoginState = errors.New("unexpected login step")
	// ErrAccountExists: this Telegram user is already connected as another account.
	ErrAccountExists = errors.New("this Telegram account is already connected")
	// ErrAmbiguousAccount: several accounts match and no default applies.
	ErrAmbiguousAccount = errors.New("account reference is ambiguous")
)

// Manager owns all Telegram accounts of the installation: their clients,
// sessions and interactive logins. It is safe for concurrent use.
//
// Implemented by internal/tgcore.
type Manager interface {
	// Start starts the clients of all stored accounts in the background and
	// returns without waiting for them to connect.
	Start(ctx context.Context) error
	// Close stops all clients and releases resources.
	Close() error
	// Reload restarts all clients with the current settings. Call it after the
	// API credentials or the proxy changed.
	Reload(ctx context.Context) error

	// Accounts lists the stored accounts ordered by creation time. Logins of
	// new accounts that are still in progress are not included.
	Accounts() []AccountInfo
	// Account resolves an account reference.
	//
	// An empty ref means the default account (the only one, or the one marked
	// default). Otherwise ref is matched, case-insensitively, against the ID,
	// label, @username, phone number (with or without "+") and Telegram user
	// ID. Errors: ErrNoAccounts, ErrAccountNotFound, ErrAmbiguousAccount.
	//
	// The returned Account may be not ready: check Account.Ready.
	Account(ref string) (Account, error)
	// SetDefault marks the account as default.
	SetDefault(id string) error
	// UpdateAccount changes the label or the read-only flag.
	UpdateAccount(id string, patch AccountPatch) (AccountInfo, error)
	// RemoveAccount stops the client, terminates the Telegram session
	// (auth.logOut, best effort) and deletes all local data of the account.
	RemoveAccount(ctx context.Context, id string) error

	// LoginBegin starts an interactive login and returns its status with
	// LoginStepStart (or LoginStepFailed with the reason).
	//
	// With an empty accountID a new account is created; ErrAccountLimit is
	// returned if MaxAccounts accounts already exist or are being added. With
	// the ID of an existing account in StateAuthRequired, that account is
	// signed in again; in any other state the call fails with ErrLoginState
	// (ErrNoCredentials if the API credentials are missing), because a login
	// starts from a clean session and would orphan a session that is alive
	// but temporarily unreachable. A login that already runs for the account
	// is restarted.
	//
	// A login in progress that sees no activity for 10 minutes is canceled.
	LoginBegin(ctx context.Context, accountID string) (LoginStatus, error)
	// LoginSendCode requests a login code for the phone number.
	LoginSendCode(ctx context.Context, accountID, phone string) (LoginStatus, error)
	// LoginResendCode asks Telegram to send the code again via the next
	// delivery method.
	LoginResendCode(ctx context.Context, accountID string) (LoginStatus, error)
	// LoginSubmitCode signs in with the received code.
	LoginSubmitCode(ctx context.Context, accountID, code string) (LoginStatus, error)
	// LoginSubmitPassword completes the login with the 2FA password.
	LoginSubmitPassword(ctx context.Context, accountID, password string) (LoginStatus, error)
	// LoginStartQR switches the login to QR mode: the status gets a QRURL that
	// is refreshed in the background until it is scanned.
	LoginStartQR(ctx context.Context, accountID string) (LoginStatus, error)
	// LoginStatus returns the current status, or ErrNoLogin.
	LoginStatus(accountID string) (LoginStatus, error)
	// LoginCancel aborts the login. Data of a new account is deleted; an
	// existing account stays, not ready. A login that is storing its account
	// at that moment completes instead.
	LoginCancel(ctx context.Context, accountID string) error

	// Subscribe returns a channel of change notifications and a function that
	// cancels the subscription and closes the channel. Slow subscribers lose
	// notifications instead of blocking the manager, so treat a notification as
	// a hint to re-read the state.
	Subscribe() (events <-chan Notification, cancel func())
}

// Account is one signed-in (or not yet signed-in) Telegram account.
//
// Implemented by internal/tgcore. Methods are safe for concurrent use.
type Account interface {
	// ID returns the local account identifier.
	ID() string
	// Info returns a snapshot of the account.
	Info() AccountInfo
	// Ready returns nil if the account is signed in and connected enough to
	// make requests. Otherwise it returns an error wrapping ErrNotReady (or
	// ErrNoCredentials) that explains to an end user what to do.
	Ready() error

	// API returns the raw Telegram API. Requests go through the flood-wait and
	// rate-limit middleware, and users/chats found in responses and updates
	// are stored in the peer cache.
	//
	// Only valid while Ready returns nil.
	API() *tg.Client
	// Client returns the underlying gotd client, e.g. for file transfers.
	// Do not call Run, Start, Close or the Auth methods on it. It is nil until
	// the account was started for the first time, and may be a stopped client
	// after a restart: prefer API, which never returns nil and fails with
	// ErrNotReady instead.
	Client() *telegram.Client
	// Peers returns the peer manager: a persistent cache of users, chats and
	// channels with their access hashes, and resolution helpers.
	Peers() *peers.Manager
	// Sender returns a message sender bound to this account, with the
	// uploader and the cached resolver configured.
	Sender() *message.Sender
	// Self returns the cached current user, or nil if not signed in.
	Self() *tg.User

	// ResolvePeer resolves a chat reference given by a human or an LLM:
	//
	//   - "me" or "self": Saved Messages;
	//   - "@username", "username", "t.me/username", "https://t.me/username";
	//   - "+15551234567": a phone number of a contact;
	//   - a numeric chat ID in the Bot API / TDLib format used by all tgmcp
	//     tools: positive for users, negative for basic groups, -100… for
	//     channels and supergroups.
	//
	// It returns an error that explains to the LLM how to fix the reference
	// (e.g. to list or search chats first) when the peer is unknown.
	ResolvePeer(ctx context.Context, ref string) (peers.Peer, error)

	// Events returns the feed of recent updates of this account.
	Events() EventFeed
	// DownloadDir returns the directory where media of this account is saved.
	DownloadDir() string
}

// EventKind is the kind of an Event.
type EventKind string

const (
	EventNewMessage     EventKind = "new_message"
	EventEditedMessage  EventKind = "edited_message"
	EventDeletedMessage EventKind = "deleted_messages"
	// EventGap marks a hole in the feed: Telegram did not deliver what
	// happened before this event and it could not be fetched afterwards, so
	// new messages, edits and deletions are missing. Only the history of the
	// chats tells what they were.
	EventGap EventKind = "missed_updates"
)

// Event is an update received from Telegram while the daemon was running.
type Event struct {
	// Local marks messages that may have originated from this daemon.
	Local bool
	// Seq is a per-account sequence number, strictly increasing, starting at 1.
	// It is not persisted: it restarts when the daemon restarts.
	Seq uint64
	// Time is when the event happened, as far as Telegram tells: the date of
	// a new message, the edit date of an edited one. It is the time the
	// daemon learned of the event where Telegram gives none: for deletions
	// and gaps. Events are ordered by Seq, not by Time: what Telegram
	// delivers late, after a reconnect, has an earlier Time than the events
	// before it.
	Time time.Time
	Kind EventKind

	// Message is set for EventNewMessage and EventEditedMessage.
	Message tg.MessageClass
	// Entities holds the users and chats that came with the update.
	Entities tg.Entities

	// For EventDeletedMessage: IDs of the deleted messages. ChannelID is the
	// bare channel ID (positive, without the -100 prefix) if the messages were
	// deleted in a channel or supergroup; zero for private chats and basic
	// groups, where Telegram does not tell the chat.
	//
	// For EventGap: ChannelID is the bare ID of the channel or supergroup
	// whose updates are missing; zero if they are those of the private chats
	// and basic groups, where Telegram does not tell the chat.
	DeletedIDs []int
	ChannelID  int64
}

// EventFeed is a bounded in-memory buffer of recent events of an account.
type EventFeed interface {
	// Since returns up to limit events with Seq > after, oldest first, and the
	// Seq of the newest event in the buffer (0 if it is empty). Events older
	// than the buffer are lost; pass after=0 to read everything buffered.
	Since(after uint64, limit int) (events []Event, latest uint64)
	// Wait blocks until an event with Seq > after exists, ctx is done, or the
	// account is removed or the manager is closed. It returns the Seq of the
	// newest event. Losing the authorization or the connection does not end
	// the wait: always pass a ctx with a deadline.
	Wait(ctx context.Context, after uint64) (latest uint64, err error)
}
