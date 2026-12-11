package tgcore

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/telegram/updates"
)

func discardLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func openTestKV(t *testing.T, path string) *kvStore {
	t.Helper()
	kv, err := openKV(path, discardLog())
	require.NoError(t, err)
	t.Cleanup(func() { _ = kv.close() })
	return kv
}

func TestKVPersistsAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "peers.db")
	kv := openTestKV(t, path)
	kv.put("a", "k1", []byte("v1"))
	kv.put("a", "k2", []byte("v2"))
	kv.put("b", "k1", []byte("other"))

	v, ok := kv.get("a", "k1")
	require.True(t, ok, "a write is readable before it is flushed")
	require.Equal(t, "v1", string(v))
	_, ok = kv.get("a", "missing")
	require.False(t, ok)

	require.NoError(t, kv.flush())
	kv.put("a", "k2", []byte("v2b")) // flushed by close
	require.NoError(t, kv.close())
	require.NoError(t, kv.close(), "close is idempotent")

	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	kv = openTestKV(t, path)
	v, _ = kv.get("a", "k1")
	require.Equal(t, "v1", string(v))
	v, _ = kv.get("a", "k2")
	require.Equal(t, "v2b", string(v))
	v, _ = kv.get("b", "k1")
	require.Equal(t, "other", string(v))
}

func TestKVPrefixAndUnchangedWrites(t *testing.T) {
	kv := openTestKV(t, filepath.Join(t.TempDir(), "peers.db"))
	kv.put("b", "user1/a", []byte("1"))
	kv.put("b", "user1/b", []byte("2"))
	kv.put("b", "user2/a", []byte("3"))

	var keys []string
	for _, e := range kv.withPrefix("b", "user1/") {
		keys = append(keys, e.key)
	}
	sort.Strings(keys)
	require.Equal(t, []string{"user1/a", "user1/b"}, keys)
	require.Empty(t, kv.withPrefix("missing", ""))

	require.NoError(t, kv.flush())
	kv.put("b", "user1/a", []byte("1"))
	kv.mu.RLock()
	dirty := len(kv.dirty)
	kv.mu.RUnlock()
	require.Zero(t, dirty, "writing the same value does not dirty the store")
}

func TestKVRecreatesDamagedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "peers.db")
	require.NoError(t, os.WriteFile(path, []byte("this is not a bbolt database, but it is long enough to be read as one"), 0o600))
	kv := openTestKV(t, path)
	kv.put("a", "k", []byte("v"))
	require.NoError(t, kv.flush())
}

func TestKVSecondOpenFailsInsteadOfHanging(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the lock timeout")
	}
	path := filepath.Join(t.TempDir(), "peers.db")
	openTestKV(t, path)
	start := time.Now()
	_, err := openKV(path, discardLog())
	require.Error(t, err)
	require.Less(t, time.Since(start), 2*kvOpenTimeout)
	_, statErr := os.Stat(path)
	require.NoError(t, statErr, "a locked database must not be deleted")
}

func TestPeerStore(t *testing.T) {
	ctx := context.Background()
	s := &peerStore{kv: openTestKV(t, filepath.Join(t.TempDir(), "peers.db"))}
	user := peers.Key{Prefix: peerPrefixUsers, ID: 10}
	channel := peers.Key{Prefix: peerPrefixChannels, ID: 10}

	_, found, err := s.Find(ctx, user)
	require.NoError(t, err)
	require.False(t, found)
	require.False(t, s.hasAccessHash(peerPrefixUsers, 10))

	require.NoError(t, s.Save(ctx, user, peers.Value{AccessHash: 111}))
	require.NoError(t, s.Save(ctx, channel, peers.Value{AccessHash: -222}))
	v, found, err := s.Find(ctx, user)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, int64(111), v.AccessHash)
	v, _, _ = s.Find(ctx, channel)
	require.Equal(t, int64(-222), v.AccessHash, "same ID, different kind")
	require.True(t, s.hasAccessHash(peerPrefixChannels, 10))

	// A response without the access hash must not destroy a known one.
	require.NoError(t, s.Save(ctx, user, peers.Value{}))
	v, _, _ = s.Find(ctx, user)
	require.Equal(t, int64(111), v.AccessHash)
	// But a new hash replaces the old one, and zero is stored for new peers.
	require.NoError(t, s.Save(ctx, user, peers.Value{AccessHash: 112}))
	v, _, _ = s.Find(ctx, user)
	require.Equal(t, int64(112), v.AccessHash)
	chat := peers.Key{Prefix: "chats_", ID: 5}
	require.NoError(t, s.Save(ctx, chat, peers.Value{}))
	_, found, _ = s.Find(ctx, chat)
	require.True(t, found)
	require.False(t, s.hasAccessHash("chats_", 5))

	require.NoError(t, s.SavePhone(ctx, "15550001", user))
	key, v, found, err := s.FindPhone(ctx, "15550001")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, user, key)
	require.Equal(t, int64(112), v.AccessHash)
	_, _, found, _ = s.FindPhone(ctx, "19990000")
	require.False(t, found)

	hash, err := s.GetContactsHash(ctx)
	require.NoError(t, err)
	require.Zero(t, hash)
	require.NoError(t, s.SaveContactsHash(ctx, 42))
	hash, _ = s.GetContactsHash(ctx)
	require.Equal(t, int64(42), hash)
}

func TestPeerStoreUsernames(t *testing.T) {
	s := &peerStore{kv: openTestKV(t, filepath.Join(t.TempDir(), "peers.db"))}
	now := time.Unix(1_700_000_000, 0)

	_, ok := s.findUsername("durov", now)
	require.False(t, ok)

	s.saveUsername("durov", tdlibUserID(7), now)
	s.saveUsername("", tdlibUserID(8), now)
	id, ok := s.findUsername("durov", now.Add(time.Hour))
	require.True(t, ok)
	require.Equal(t, tdlibUserID(7), id)

	_, ok = s.findUsername("durov", now.Add(peers.UsernameTTL))
	require.False(t, ok, "usernames change owners: an old sighting is not trusted")

	// A sighting shortly after the last one is not rewritten, a later one is.
	s.saveUsername("durov", tdlibUserID(7), now.Add(time.Minute))
	_, ok = s.findUsername("durov", now.Add(peers.UsernameTTL))
	require.False(t, ok)
	s.saveUsername("durov", tdlibUserID(7), now.Add(2*time.Hour))
	_, ok = s.findUsername("durov", now.Add(peers.UsernameTTL))
	require.True(t, ok)

	// The username moved to a channel.
	s.saveUsername("durov", tdlibChannelID(9), now.Add(2*time.Hour))
	id, _ = s.findUsername("durov", now.Add(3*time.Hour))
	require.Equal(t, tdlibChannelID(9), id)
	require.True(t, id.IsChannel())
}

func TestStateStore(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "peers.db")
	kv := openTestKV(t, path)
	s := &stateStore{kv: kv}
	const user = int64(1001)

	_, found, err := s.GetState(ctx, user)
	require.NoError(t, err)
	require.False(t, found)
	// updates.StateStorage: partial setters fail without a state.
	require.ErrorIs(t, s.SetPts(ctx, user, 5), errNoState)
	require.ErrorIs(t, s.SetDateSeq(ctx, user, 1, 2), errNoState)

	require.NoError(t, s.SetState(ctx, user, updates.State{Pts: 1, Qts: 2, Date: 3, Seq: 4}))
	require.NoError(t, s.SetPts(ctx, user, 10))
	require.NoError(t, s.SetQts(ctx, user, 20))
	require.NoError(t, s.SetDate(ctx, user, 30))
	require.NoError(t, s.SetSeq(ctx, user, 40))
	st, found, err := s.GetState(ctx, user)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, updates.State{Pts: 10, Qts: 20, Date: 30, Seq: 40}, st)
	require.NoError(t, s.SetDateSeq(ctx, user, 31, 41))
	st, _, _ = s.GetState(ctx, user)
	require.Equal(t, updates.State{Pts: 10, Qts: 20, Date: 31, Seq: 41}, st)

	_, found, _ = s.GetChannelPts(ctx, user, 77)
	require.False(t, found)
	require.NoError(t, s.SetChannelPts(ctx, user, 77, 700))
	require.NoError(t, s.SetChannelPts(ctx, user, 78, 800))
	require.NoError(t, s.SetChannelPts(ctx, user+1, 79, 900))
	pts, found, _ := s.GetChannelPts(ctx, user, 77)
	require.True(t, found)
	require.Equal(t, 700, pts)

	got := map[int64]int{}
	require.NoError(t, s.ForEachChannels(ctx, user, func(ctx context.Context, channelID int64, pts int) error {
		// The updates manager reads the same database from the callback.
		_, _, err := s.GetChannelPts(ctx, user, channelID)
		got[channelID] = pts
		return err
	}))
	require.Equal(t, map[int64]int{77: 700, 78: 800}, got)

	stop := errors.New("stop")
	require.ErrorIs(t, s.ForEachChannels(ctx, user, func(context.Context, int64, int) error { return stop }), stop)

	// The state survives a restart.
	require.NoError(t, kv.close())
	s = &stateStore{kv: openTestKV(t, path)}
	st, found, _ = s.GetState(ctx, user)
	require.True(t, found)
	require.Equal(t, updates.State{Pts: 10, Qts: 20, Date: 31, Seq: 41}, st)
	pts, _, _ = s.GetChannelPts(ctx, user, 78)
	require.Equal(t, 800, pts)
}
