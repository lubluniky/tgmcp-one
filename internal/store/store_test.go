package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/core"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.json")
	s, err := Open(path)
	require.NoError(t, err)
	return s, path
}

func account(id string, age time.Duration) AccountRecord {
	return AccountRecord{ID: id, CreatedAt: time.Now().Add(-age).UTC()}
}

func TestSettingsPersistAndFileMode(t *testing.T) {
	s, path := open(t)
	_, err := s.UpdateSettings(func(set *Settings) error {
		set.APIID, set.APIHash = 42, "hash"
		return nil
	})
	require.NoError(t, err)

	st, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), st.Mode().Perm(), "state file holds secrets")

	reopened, err := Open(path)
	require.NoError(t, err)
	require.Equal(t, 42, reopened.Settings().APIID)
	require.Equal(t, "hash", reopened.Settings().APIHash)

	// No temporary files are left behind.
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

func TestUpdateSettingsErrorChangesNothing(t *testing.T) {
	s, _ := open(t)
	boom := errors.New("boom")
	_, err := s.UpdateSettings(func(set *Settings) error {
		set.APIID = 7
		return boom
	})
	require.ErrorIs(t, err, boom)
	require.Zero(t, s.Settings().APIID)
}

func TestCredentials(t *testing.T) {
	s, _ := open(t)
	t.Setenv(config.EnvAPIID, "")
	t.Setenv(config.EnvAPIHash, "")

	_, _, ok, _ := s.Credentials()
	require.False(t, ok)

	_, err := s.UpdateSettings(func(set *Settings) error {
		set.APIID, set.APIHash = 1, "from-settings"
		return nil
	})
	require.NoError(t, err)
	id, hash, ok, fromEnv := s.Credentials()
	require.True(t, ok)
	require.False(t, fromEnv)
	require.Equal(t, 1, id)
	require.Equal(t, "from-settings", hash)

	t.Setenv(config.EnvAPIID, "2")
	t.Setenv(config.EnvAPIHash, "from-env")
	id, hash, ok, fromEnv = s.Credentials()
	require.True(t, ok)
	require.True(t, fromEnv)
	require.Equal(t, 2, id)
	require.Equal(t, "from-env", hash)

	// An incomplete environment does not override the settings.
	t.Setenv(config.EnvAPIHash, "")
	id, _, _, fromEnv = s.Credentials()
	require.Equal(t, 1, id)
	require.False(t, fromEnv)
}

func TestAccountLimitAndDefault(t *testing.T) {
	s, _ := open(t)
	require.NoError(t, s.PutAccount(account("aaaa", 3*time.Hour)))
	require.Equal(t, "aaaa", s.DefaultAccount(), "first account becomes default")
	require.NoError(t, s.PutAccount(account("bbbb", 2*time.Hour)))
	require.NoError(t, s.PutAccount(account("cccc", time.Hour)))

	require.ErrorIs(t, s.PutAccount(account("dddd", 0)), core.ErrAccountLimit)
	require.Len(t, s.Accounts(), core.MaxAccounts)

	// Updating an existing account is always allowed.
	rec := account("bbbb", 2*time.Hour)
	rec.Label = "work"
	require.NoError(t, s.PutAccount(rec))
	got, ok := s.Account("bbbb")
	require.True(t, ok)
	require.Equal(t, "work", got.Label)

	require.Error(t, s.PutAccount(AccountRecord{ID: "../evil"}), "IDs are path elements")

	require.NoError(t, s.SetDefaultAccount("cccc"))
	require.Error(t, s.SetDefaultAccount("nope"))

	// Deleting the default falls back to the oldest remaining account.
	require.NoError(t, s.DeleteAccount("cccc"))
	require.Equal(t, "aaaa", s.DefaultAccount())
	require.ErrorIs(t, s.DeleteAccount("cccc"), ErrNotFound)
	require.NoError(t, s.DeleteAccount("aaaa"))
	require.NoError(t, s.DeleteAccount("bbbb"))
	require.Empty(t, s.DefaultAccount())
}

func TestTokens(t *testing.T) {
	s, path := open(t)
	require.NoError(t, s.PutAccount(account("aaaa", time.Hour)))
	require.NoError(t, s.PutAccount(account("bbbb", 0)))

	_, _, err := s.CreateToken("", core.AccessRead, nil)
	require.ErrorIs(t, err, ErrInvalidInput)
	_, _, err = s.CreateToken("x", core.Access("root"), nil)
	require.ErrorIs(t, err, ErrInvalidInput)
	_, _, err = s.CreateToken("x", core.AccessRead, []string{"nope"})
	require.ErrorIs(t, err, ErrInvalidInput)

	info, secret, err := s.CreateToken("laptop", core.AccessWrite, []string{"aaaa"})
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(secret, TokenPrefix))
	require.True(t, strings.HasPrefix(secret, info.Prefix))
	require.Less(t, len(info.Prefix), len(secret)/2, "the prefix must not reveal the secret")

	// The secret is not stored anywhere on disk.
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(data), secret)

	got, ok := s.VerifyToken(secret)
	require.True(t, ok)
	require.Equal(t, info.ID, got.ID)
	require.Equal(t, core.AccessWrite, got.Access)
	require.Equal(t, []string{"aaaa"}, got.Accounts)
	require.False(t, got.LastUsedAt.IsZero())

	for _, bad := range []string{"", "tgmcp_", secret + "x", strings.TrimPrefix(secret, TokenPrefix), info.Prefix} {
		_, ok := s.VerifyToken(bad)
		require.False(t, ok, "token %q must be rejected", bad)
	}

	// Survives a reload.
	reopened, err := Open(path)
	require.NoError(t, err)
	_, ok = reopened.VerifyToken(secret)
	require.True(t, ok)

	require.NoError(t, s.RevokeToken(info.ID))
	_, ok = s.VerifyToken(secret)
	require.False(t, ok)
	require.ErrorIs(t, s.RevokeToken(info.ID), ErrNotFound)
}

func TestDeleteAccountNarrowsTokens(t *testing.T) {
	s, _ := open(t)
	require.NoError(t, s.PutAccount(account("aaaa", time.Hour)))
	require.NoError(t, s.PutAccount(account("bbbb", 0)))

	_, onlyA, err := s.CreateToken("only-a", core.AccessRead, []string{"aaaa"})
	require.NoError(t, err)
	_, both, err := s.CreateToken("both", core.AccessRead, []string{"aaaa", "bbbb"})
	require.NoError(t, err)
	_, all, err := s.CreateToken("all", core.AccessRead, nil)
	require.NoError(t, err)

	require.NoError(t, s.DeleteAccount("aaaa"))

	// A token scoped only to the deleted account must not silently become a
	// token for all accounts.
	_, ok := s.VerifyToken(onlyA)
	require.False(t, ok)

	got, ok := s.VerifyToken(both)
	require.True(t, ok)
	require.Equal(t, []string{"bbbb"}, got.Accounts)

	got, ok = s.VerifyToken(all)
	require.True(t, ok)
	require.Empty(t, got.Accounts)
}

func TestAdminPassword(t *testing.T) {
	s, path := open(t)
	require.False(t, s.HasAdminPassword())
	require.False(t, s.CheckAdminPassword(""))
	require.ErrorIs(t, s.SetAdminPassword("short"), ErrInvalidInput)

	require.NoError(t, s.SetAdminPassword("correct horse"))
	require.True(t, s.HasAdminPassword())
	require.True(t, s.CheckAdminPassword("correct horse"))
	require.False(t, s.CheckAdminPassword("wrong horse!"))
	require.False(t, s.CheckAdminPassword(""))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(data), "correct horse")

	require.NoError(t, s.SetAdminPassword(""))
	require.False(t, s.HasAdminPassword())
	require.False(t, s.CheckAdminPassword("correct horse"))
}

func TestOpenRejectsCorruptState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o600))
	_, err := Open(path)
	require.Error(t, err, "a corrupt state must not be silently replaced by an empty one")
}

func TestListenAddrAndPublicURL(t *testing.T) {
	s, _ := open(t)
	t.Setenv(config.EnvListen, "")
	t.Setenv(config.EnvPublicURL, "")
	require.Equal(t, config.DefaultListen, s.ListenAddr())
	require.Empty(t, s.PublicURL())

	_, err := s.UpdateSettings(func(set *Settings) error {
		set.Listen, set.PublicURL = "127.0.0.1:9000", "https://tg.example.com/"
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1:9000", s.ListenAddr())
	require.Equal(t, "https://tg.example.com", s.PublicURL())

	t.Setenv(config.EnvListen, "0.0.0.0:1")
	t.Setenv(config.EnvPublicURL, "https://env.example.com")
	require.Equal(t, "0.0.0.0:1", s.ListenAddr())
	require.Equal(t, "https://env.example.com", s.PublicURL())
}

func TestNewAccountIDIsValid(t *testing.T) {
	seen := map[string]bool{}
	for range 50 {
		id, err := NewAccountID()
		require.NoError(t, err)
		require.True(t, config.ValidAccountID(id), id)
		seen[id] = true
	}
	require.Greater(t, len(seen), 45)
}
