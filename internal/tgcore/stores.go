package tgcore

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gotd/td/constant"
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/telegram/updates"
)

// Buckets of the account database.
const (
	bucketPeers     = "peers"     // peer key -> access hash
	bucketPhones    = "phones"    // phone number -> peer key
	bucketUsernames = "usernames" // normalized username -> peer ID, time seen
	bucketMeta      = "meta"
	bucketState     = "state"    // user ID -> pts, qts, date, seq
	bucketChannels  = "channels" // user ID, channel ID -> pts

	metaContactsHash = "contacts_hash"
)

// usernameRefresh is how often the "seen" time of an unchanged username is
// rewritten, to keep the database from being written on every sighting.
const usernameRefresh = time.Hour

func be64(v int64) []byte { return binary.BigEndian.AppendUint64(nil, uint64(v)) }

func fromBE64(b []byte) int64 { return int64(binary.BigEndian.Uint64(b)) }

// peerStore is the persistent peers.Storage of an account: access hashes of
// users and channels, contacts by phone number and a username index.
type peerStore struct {
	kv *kvStore
}

var _ peers.Storage = (*peerStore)(nil)

// peerKey encodes a storage key as prefix, a zero separator and the ID.
func peerKey(key peers.Key) string {
	return key.Prefix + "\x00" + string(be64(key.ID))
}

func parsePeerKey(s string) (peers.Key, bool) {
	if len(s) < 9 || s[len(s)-9] != 0 {
		return peers.Key{}, false
	}
	return peers.Key{Prefix: s[:len(s)-9], ID: fromBE64([]byte(s[len(s)-8:]))}, true
}

// Save implements peers.Storage. A zero access hash never replaces a known
// one: some responses carry users and channels without it.
func (s *peerStore) Save(_ context.Context, key peers.Key, value peers.Value) error {
	k := peerKey(key)
	if value.AccessHash == 0 {
		if old, ok := s.kv.get(bucketPeers, k); ok && len(old) == 8 && fromBE64(old) != 0 {
			return nil
		}
	}
	s.kv.put(bucketPeers, k, be64(value.AccessHash))
	return nil
}

// Find implements peers.Storage.
func (s *peerStore) Find(_ context.Context, key peers.Key) (peers.Value, bool, error) {
	v, ok := s.kv.get(bucketPeers, peerKey(key))
	if !ok || len(v) != 8 {
		return peers.Value{}, false, nil
	}
	return peers.Value{AccessHash: fromBE64(v)}, true, nil
}

// SavePhone implements peers.Storage.
func (s *peerStore) SavePhone(_ context.Context, phone string, key peers.Key) error {
	s.kv.put(bucketPhones, phone, []byte(peerKey(key)))
	return nil
}

// FindPhone implements peers.Storage.
func (s *peerStore) FindPhone(ctx context.Context, phone string) (peers.Key, peers.Value, bool, error) {
	raw, ok := s.kv.get(bucketPhones, phone)
	if !ok {
		return peers.Key{}, peers.Value{}, false, nil
	}
	key, ok := parsePeerKey(string(raw))
	if !ok {
		return peers.Key{}, peers.Value{}, false, nil
	}
	value, found, err := s.Find(ctx, key)
	if err != nil || !found {
		return peers.Key{}, peers.Value{}, false, err
	}
	return key, value, true, nil
}

// GetContactsHash implements peers.Storage.
func (s *peerStore) GetContactsHash(context.Context) (int64, error) {
	v, ok := s.kv.get(bucketMeta, metaContactsHash)
	if !ok || len(v) != 8 {
		return 0, nil
	}
	return fromBE64(v), nil
}

// SaveContactsHash implements peers.Storage.
func (s *peerStore) SaveContactsHash(_ context.Context, hash int64) error {
	s.kv.put(bucketMeta, metaContactsHash, be64(hash))
	return nil
}

// saveUsername remembers that a normalized username belongs to a peer.
func (s *peerStore) saveUsername(name string, id constant.TDLibPeerID, now time.Time) {
	if name == "" || id == 0 {
		return
	}
	if old, ok := s.kv.get(bucketUsernames, name); ok && len(old) == 16 &&
		fromBE64(old[:8]) == int64(id) && now.Sub(time.Unix(fromBE64(old[8:]), 0)) < usernameRefresh {
		return
	}
	s.kv.put(bucketUsernames, name, append(be64(int64(id)), be64(now.Unix())...))
}

// findUsername returns the peer a normalized username was last seen on, if
// that was less than peers.UsernameTTL ago: usernames change owners.
func (s *peerStore) findUsername(name string, now time.Time) (constant.TDLibPeerID, bool) {
	v, ok := s.kv.get(bucketUsernames, name)
	if !ok || len(v) != 16 {
		return 0, false
	}
	if now.Sub(time.Unix(fromBE64(v[8:]), 0)) >= peers.UsernameTTL {
		return 0, false
	}
	return constant.TDLibPeerID(fromBE64(v[:8])), true
}

// hasAccessHash reports whether a usable access hash of the peer is stored.
func (s *peerStore) hasAccessHash(prefix string, id int64) bool {
	v, ok := s.kv.get(bucketPeers, peerKey(peers.Key{Prefix: prefix, ID: id}))
	return ok && len(v) == 8 && fromBE64(v) != 0
}

// errNoState is returned by the partial setters of stateStore when the user
// has no stored state, as updates.StateStorage requires.
var errNoState = errors.New("updates state not found")

// stateStore is the persistent updates.StateStorage of an account.
type stateStore struct {
	kv *kvStore
	// mu serializes read-modify-write of the user state.
	mu sync.Mutex
}

var _ updates.StateStorage = (*stateStore)(nil)

func encodeState(st updates.State) []byte {
	b := make([]byte, 0, 32)
	for _, v := range []int{st.Pts, st.Qts, st.Date, st.Seq} {
		b = binary.BigEndian.AppendUint64(b, uint64(v))
	}
	return b
}

func decodeState(b []byte) (updates.State, bool) {
	if len(b) != 32 {
		return updates.State{}, false
	}
	return updates.State{
		Pts:  int(fromBE64(b[0:8])),
		Qts:  int(fromBE64(b[8:16])),
		Date: int(fromBE64(b[16:24])),
		Seq:  int(fromBE64(b[24:32])),
	}, true
}

// GetState implements updates.StateStorage.
func (s *stateStore) GetState(_ context.Context, userID int64) (updates.State, bool, error) {
	v, ok := s.kv.get(bucketState, string(be64(userID)))
	if !ok {
		return updates.State{}, false, nil
	}
	st, ok := decodeState(v)
	return st, ok, nil
}

// SetState implements updates.StateStorage.
func (s *stateStore) SetState(_ context.Context, userID int64, state updates.State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kv.put(bucketState, string(be64(userID)), encodeState(state))
	return nil
}

func (s *stateStore) update(userID int64, fn func(*updates.State)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := string(be64(userID))
	v, ok := s.kv.get(bucketState, key)
	if !ok {
		return fmt.Errorf("user %d: %w", userID, errNoState)
	}
	st, ok := decodeState(v)
	if !ok {
		return fmt.Errorf("user %d: %w", userID, errNoState)
	}
	fn(&st)
	s.kv.put(bucketState, key, encodeState(st))
	return nil
}

// SetPts implements updates.StateStorage.
func (s *stateStore) SetPts(_ context.Context, userID int64, pts int) error {
	return s.update(userID, func(st *updates.State) { st.Pts = pts })
}

// SetQts implements updates.StateStorage.
func (s *stateStore) SetQts(_ context.Context, userID int64, qts int) error {
	return s.update(userID, func(st *updates.State) { st.Qts = qts })
}

// SetDate implements updates.StateStorage.
func (s *stateStore) SetDate(_ context.Context, userID int64, date int) error {
	return s.update(userID, func(st *updates.State) { st.Date = date })
}

// SetSeq implements updates.StateStorage.
func (s *stateStore) SetSeq(_ context.Context, userID int64, seq int) error {
	return s.update(userID, func(st *updates.State) { st.Seq = seq })
}

// SetDateSeq implements updates.StateStorage.
func (s *stateStore) SetDateSeq(_ context.Context, userID int64, date, seq int) error {
	return s.update(userID, func(st *updates.State) { st.Date, st.Seq = date, seq })
}

func channelKey(userID, channelID int64) string {
	return string(be64(userID)) + string(be64(channelID))
}

// GetChannelPts implements updates.StateStorage.
func (s *stateStore) GetChannelPts(_ context.Context, userID, channelID int64) (int, bool, error) {
	v, ok := s.kv.get(bucketChannels, channelKey(userID, channelID))
	if !ok || len(v) != 8 {
		return 0, false, nil
	}
	return int(fromBE64(v)), true, nil
}

// SetChannelPts implements updates.StateStorage.
func (s *stateStore) SetChannelPts(_ context.Context, userID, channelID int64, pts int) error {
	s.kv.put(bucketChannels, channelKey(userID, channelID), be64(int64(pts)))
	return nil
}

// ForEachChannels implements updates.StateStorage. f runs on a snapshot, so
// it may use the database, as the access hasher of the updates manager does.
func (s *stateStore) ForEachChannels(
	ctx context.Context, userID int64, f func(ctx context.Context, channelID int64, pts int) error,
) error {
	for _, e := range s.kv.withPrefix(bucketChannels, string(be64(userID))) {
		if len(e.key) != 16 || len(e.value) != 8 {
			continue
		}
		if err := f(ctx, fromBE64([]byte(e.key[8:])), int(fromBE64(e.value))); err != nil {
			return err
		}
	}
	return nil
}
