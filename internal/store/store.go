// Package store persists the installation state: settings, account records,
// MCP access tokens and the admin password. Everything lives in one JSON file
// that is rewritten atomically.
//
// The running daemon is the only writer of the file. Other processes (the CLI)
// must go through the daemon's control API instead of opening the store.
package store

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/core"
)

// TokenPrefix starts every MCP access token secret.
const TokenPrefix = "tgmcp_"

// Errors.
var (
	ErrNotFound     = errors.New("not found")
	ErrInvalidInput = errors.New("invalid input")
)

// Settings are the user-editable settings of the installation.
type Settings struct {
	// APIID and APIHash are the Telegram API credentials from
	// https://my.telegram.org. APIHash is a secret.
	APIID   int    `json:"api_id,omitempty"`
	APIHash string `json:"api_hash,omitempty"`
	// Listen is the address the daemon listens on. Empty means
	// config.DefaultListen. Changing it takes effect on restart.
	Listen string `json:"listen,omitempty"`
	// PublicURL is the external base URL when the daemon is published behind a
	// reverse proxy, e.g. "https://tg.example.com". Empty for local use.
	PublicURL string `json:"public_url,omitempty"`
	// Proxy is an optional proxy for Telegram connections:
	// "socks5://[user:pass@]host:port".
	Proxy string `json:"proxy,omitempty"`
	// TestDC connects to the Telegram test servers instead of production.
	// For development only.
	TestDC bool `json:"test_dc,omitempty"`
}

// AccountRecord is the persisted part of an account. Sessions are stored
// separately, see config.Paths.SessionFile.
type AccountRecord struct {
	ID        string    `json:"id"`
	Label     string    `json:"label,omitempty"`
	ReadOnly  bool      `json:"read_only,omitempty"`
	UserID    int64     `json:"user_id,omitempty"`
	FirstName string    `json:"first_name,omitempty"`
	LastName  string    `json:"last_name,omitempty"`
	Username  string    `json:"username,omitempty"`
	Phone     string    `json:"phone,omitempty"`
	Premium   bool      `json:"premium,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type tokenRecord struct {
	core.TokenInfo
	// Hash is the hex SHA-256 of the secret. Secrets have 238 bits of entropy,
	// so a fast hash is sufficient.
	Hash string `json:"hash"`
}

type state struct {
	Version        int             `json:"version"`
	Settings       Settings        `json:"settings"`
	Accounts       []AccountRecord `json:"accounts"`
	DefaultAccount string          `json:"default_account,omitempty"`
	Tokens         []tokenRecord   `json:"tokens"`
	// AdminPassword is the argon2id hash of the optional admin UI password.
	AdminPassword string `json:"admin_password,omitempty"`
	// ChatHooks are the chats agents are attached to, see ChatHook.
	ChatHooks []ChatHook `json:"chat_hooks,omitempty"`
}

// Store is the persistent state. It is safe for concurrent use.
type Store struct {
	path string

	mu sync.Mutex
	st state
	// lastUsedSaved is when a token's LastUsedAt was last written to disk.
	lastUsedSaved time.Time
}

// Open loads the state file, creating an empty state if it does not exist.
func Open(path string) (*Store, error) {
	s := &Store{path: path, st: state{Version: 1}}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, fmt.Errorf("read state: %w", err)
	}
	if err := json.Unmarshal(data, &s.st); err != nil {
		return nil, fmt.Errorf("parse state file %s: %w", path, err)
	}
	if s.st.Version == 0 {
		s.st.Version = 1
	}
	return s, nil
}

// saveLocked writes the state atomically. s.mu must be held.
func (s *Store) saveLocked() error {
	data, err := json.MarshalIndent(&s.st, "", "  ")
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".state-*.tmp")
	if err != nil {
		return fmt.Errorf("write state: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write state: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write state: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("write state: %w", err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		cleanup()
		return fmt.Errorf("write state: %w", err)
	}
	return nil
}

// Settings returns the stored settings, without environment overrides.
func (s *Store) Settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.Settings
}

// UpdateSettings applies fn to the settings and saves them. If fn returns an
// error nothing is changed.
func (s *Store) UpdateSettings(fn func(*Settings) error) (Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.st.Settings
	if err := fn(&next); err != nil {
		return s.st.Settings, err
	}
	prev := s.st.Settings
	s.st.Settings = next
	if err := s.saveLocked(); err != nil {
		s.st.Settings = prev
		return prev, err
	}
	return next, nil
}

// Credentials returns the effective Telegram API credentials: the environment
// (TGMCP_API_ID, TGMCP_API_HASH) overrides the settings. ok is false if they
// are not configured. fromEnv reports that the environment provided them.
func (s *Store) Credentials() (apiID int, apiHash string, ok, fromEnv bool) {
	if id, err := strconv.Atoi(strings.TrimSpace(os.Getenv(config.EnvAPIID))); err == nil && id > 0 {
		if hash := strings.TrimSpace(os.Getenv(config.EnvAPIHash)); hash != "" {
			return id, hash, true, true
		}
	}
	set := s.Settings()
	if set.APIID > 0 && set.APIHash != "" {
		return set.APIID, set.APIHash, true, false
	}
	return 0, "", false, false
}

// ListenAddr returns the effective listen address: environment, settings,
// default.
func (s *Store) ListenAddr() string {
	if v := strings.TrimSpace(os.Getenv(config.EnvListen)); v != "" {
		return v
	}
	if v := s.Settings().Listen; v != "" {
		return v
	}
	return config.DefaultListen
}

// PublicURL returns the effective external base URL without a trailing slash,
// or "" if none is configured.
func (s *Store) PublicURL() string {
	v := strings.TrimSpace(os.Getenv(config.EnvPublicURL))
	if v == "" {
		v = s.Settings().PublicURL
	}
	return strings.TrimRight(v, "/")
}

// Accounts returns the account records ordered by creation time.
func (s *Store) Accounts() []AccountRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.st.Accounts)
	slices.SortStableFunc(out, func(a, b AccountRecord) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out
}

// Account returns one account record.
func (s *Store) Account(id string) (AccountRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.st.Accounts {
		if a.ID == id {
			return a, true
		}
	}
	return AccountRecord{}, false
}

// PutAccount inserts or replaces an account record. Inserting beyond
// core.MaxAccounts fails with core.ErrAccountLimit. The first account becomes
// the default.
func (s *Store) PutAccount(rec AccountRecord) error {
	if !config.ValidAccountID(rec.ID) {
		return fmt.Errorf("%w: account id %q", ErrInvalidInput, rec.ID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := slices.Clone(s.st.Accounts)
	prevDefault := s.st.DefaultAccount
	idx := slices.IndexFunc(s.st.Accounts, func(a AccountRecord) bool { return a.ID == rec.ID })
	if idx >= 0 {
		s.st.Accounts[idx] = rec
	} else {
		if len(s.st.Accounts) >= core.MaxAccounts {
			return core.ErrAccountLimit
		}
		if rec.CreatedAt.IsZero() {
			rec.CreatedAt = time.Now().UTC()
		}
		s.st.Accounts = append(s.st.Accounts, rec)
	}
	if s.st.DefaultAccount == "" {
		s.st.DefaultAccount = rec.ID
	}
	if err := s.saveLocked(); err != nil {
		s.st.Accounts, s.st.DefaultAccount = prev, prevDefault
		return err
	}
	return nil
}

// DeleteAccount removes an account record. If it was the default, the oldest
// remaining account becomes the default. Tokens restricted to the account
// lose it from their list; a token restricted only to this account is revoked,
// as an empty list would mean "all accounts". The chat hooks of the account
// go with it.
func (s *Store) DeleteAccount(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := slices.IndexFunc(s.st.Accounts, func(a AccountRecord) bool { return a.ID == id })
	if idx < 0 {
		return fmt.Errorf("account %q: %w", id, ErrNotFound)
	}
	prev := s.st
	prev.Accounts = slices.Clone(s.st.Accounts)
	prev.Tokens = slices.Clone(s.st.Tokens)

	s.st.Accounts = slices.Delete(slices.Clone(s.st.Accounts), idx, idx+1)
	if s.st.DefaultAccount == id {
		s.st.DefaultAccount = ""
		if len(s.st.Accounts) > 0 {
			oldest := slices.MinFunc(s.st.Accounts, func(a, b AccountRecord) int { return a.CreatedAt.Compare(b.CreatedAt) })
			s.st.DefaultAccount = oldest.ID
		}
	}
	var tokens []tokenRecord
	for _, t := range s.st.Tokens {
		if i := slices.Index(t.Accounts, id); i >= 0 {
			t.Accounts = slices.Delete(slices.Clone(t.Accounts), i, i+1)
			if len(t.Accounts) == 0 {
				continue
			}
		}
		tokens = append(tokens, t)
	}
	s.st.Tokens = tokens
	s.st.ChatHooks = slices.DeleteFunc(slices.Clone(s.st.ChatHooks), func(h ChatHook) bool { return h.AccountID == id })
	if err := s.saveLocked(); err != nil {
		s.st = prev
		return err
	}
	return nil
}

// DefaultAccount returns the ID of the default account, or "".
func (s *Store) DefaultAccount() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.DefaultAccount
}

// SetDefaultAccount marks an existing account as default.
func (s *Store) SetDefaultAccount(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.ContainsFunc(s.st.Accounts, func(a AccountRecord) bool { return a.ID == id }) {
		return fmt.Errorf("account %q: %w", id, ErrNotFound)
	}
	prev := s.st.DefaultAccount
	s.st.DefaultAccount = id
	if err := s.saveLocked(); err != nil {
		s.st.DefaultAccount = prev
		return err
	}
	return nil
}

// Tokens lists the MCP access tokens, oldest first.
func (s *Store) Tokens() []core.TokenInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]core.TokenInfo, 0, len(s.st.Tokens))
	for _, t := range s.st.Tokens {
		info := t.TokenInfo
		info.Accounts = slices.Clone(info.Accounts)
		out = append(out, info)
	}
	return out
}

// CreateToken creates an MCP access token and returns it with its secret. The
// secret is not stored and cannot be shown again. accounts restricts the token
// to the given account IDs; empty means all accounts.
func (s *Store) CreateToken(name string, access core.Access, accounts []string) (core.TokenInfo, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 {
		return core.TokenInfo{}, "", fmt.Errorf("%w: token name must be 1-64 characters", ErrInvalidInput)
	}
	if !access.Valid() {
		return core.TokenInfo{}, "", fmt.Errorf("%w: access must be read, write or full", ErrInvalidInput)
	}
	secret, err := randomString(40)
	if err != nil {
		return core.TokenInfo{}, "", err
	}
	secret = TokenPrefix + secret
	id, err := randomID(8)
	if err != nil {
		return core.TokenInfo{}, "", err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for _, acc := range accounts {
		if !slices.ContainsFunc(s.st.Accounts, func(a AccountRecord) bool { return a.ID == acc }) {
			return core.TokenInfo{}, "", fmt.Errorf("%w: unknown account %q", ErrInvalidInput, acc)
		}
	}
	rec := tokenRecord{
		TokenInfo: core.TokenInfo{
			ID:        id,
			Name:      name,
			Prefix:    secret[:len(TokenPrefix)+4],
			Access:    access,
			Accounts:  slices.Clone(accounts),
			CreatedAt: time.Now().UTC(),
		},
		Hash: hashToken(secret),
	}
	s.st.Tokens = append(s.st.Tokens, rec)
	if err := s.saveLocked(); err != nil {
		s.st.Tokens = s.st.Tokens[:len(s.st.Tokens)-1]
		return core.TokenInfo{}, "", err
	}
	return rec.TokenInfo, secret, nil
}

// RevokeToken deletes a token.
func (s *Store) RevokeToken(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := slices.IndexFunc(s.st.Tokens, func(t tokenRecord) bool { return t.ID == id })
	if idx < 0 {
		return fmt.Errorf("token %q: %w", id, ErrNotFound)
	}
	prev := slices.Clone(s.st.Tokens)
	s.st.Tokens = slices.Delete(slices.Clone(s.st.Tokens), idx, idx+1)
	if err := s.saveLocked(); err != nil {
		s.st.Tokens = prev
		return err
	}
	return nil
}

// VerifyToken checks a bearer token secret and returns the token it belongs
// to. It also records the time of use.
func (s *Store) VerifyToken(secret string) (core.TokenInfo, bool) {
	if !strings.HasPrefix(secret, TokenPrefix) {
		return core.TokenInfo{}, false
	}
	hash := hashToken(secret)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.st.Tokens {
		t := &s.st.Tokens[i]
		if subtle.ConstantTimeCompare([]byte(t.Hash), []byte(hash)) != 1 {
			continue
		}
		now := time.Now().UTC()
		t.LastUsedAt = now
		// Persist the time of use at most once a minute; losing it is harmless.
		if now.Sub(s.lastUsedSaved) > time.Minute {
			s.lastUsedSaved = now
			_ = s.saveLocked()
		}
		info := t.TokenInfo
		info.Accounts = slices.Clone(info.Accounts)
		return info, true
	}
	return core.TokenInfo{}, false
}

// HasAdminPassword reports whether an admin UI password is set.
func (s *Store) HasAdminPassword() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.AdminPassword != ""
}

// SetAdminPassword sets the admin UI password. An empty password removes it.
func (s *Store) SetAdminPassword(password string) error {
	encoded := ""
	if password != "" {
		if len(password) < 8 {
			return fmt.Errorf("%w: password must be at least 8 characters", ErrInvalidInput)
		}
		salt := make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			return fmt.Errorf("generate salt: %w", err)
		}
		encoded = encodePassword(password, salt)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.st.AdminPassword
	s.st.AdminPassword = encoded
	if err := s.saveLocked(); err != nil {
		s.st.AdminPassword = prev
		return err
	}
	return nil
}

// CheckAdminPassword reports whether password is the admin UI password. It is
// false if no password is set.
func (s *Store) CheckAdminPassword(password string) bool {
	s.mu.Lock()
	encoded := s.st.AdminPassword
	s.mu.Unlock()
	if encoded == "" || password == "" {
		return false
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 3 || parts[0] != "argon2id" {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(encodePassword(password, salt)), []byte(encoded)) == 1
}

func encodePassword(password string, salt []byte) string {
	// OWASP-recommended argon2id parameters: 19 MiB, 2 iterations, 1 thread.
	sum := argon2.IDKey([]byte(password), salt, 2, 19*1024, 1, 32)
	return "argon2id$" + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(sum)
}

func hashToken(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// randomString returns n random base62 characters.
func randomString(n int) (string, error) {
	out := make([]byte, n)
	max := big.NewInt(int64(len(alphabet)))
	for i := range out {
		v, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", fmt.Errorf("generate random string: %w", err)
		}
		out[i] = alphabet[v.Int64()]
	}
	return string(out), nil
}

// randomID returns n random lowercase base36 characters, valid as an account
// or token ID.
func randomID(n int) (string, error) {
	const idAlphabet = "0123456789abcdefghijklmnopqrstuvwxyz"
	out := make([]byte, n)
	max := big.NewInt(int64(len(idAlphabet)))
	for i := range out {
		v, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", fmt.Errorf("generate id: %w", err)
		}
		out[i] = idAlphabet[v.Int64()]
	}
	return string(out), nil
}

// NewAccountID returns a new random account ID.
func NewAccountID() (string, error) { return randomID(6) }

// NewSecret returns a random secret of n base62 characters, for per-process
// secrets and one-time tokens.
func NewSecret(n int) (string, error) { return randomString(n) }
