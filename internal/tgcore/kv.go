package tgcore

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
)

const (
	// kvFlushInterval is how often changed keys are written to disk.
	kvFlushInterval = time.Second
	// kvOpenTimeout bounds the wait for the file lock: bbolt blocks forever
	// when the file is already open, e.g. by a second daemon.
	kvOpenTimeout = 3 * time.Second
)

// kvStore is the per-account database: a bbolt file fully mirrored in memory
// with write-behind persistence.
//
// The peer cache is written on the request path (every API response may bring
// hundreds of users and chats) and the updates state on every update. bbolt
// syncs the file on each transaction, so writing through would cost one fsync
// per key. Instead, writes go to memory and all changed keys are committed in
// one transaction per kvFlushInterval. A crash loses at most that interval,
// which is harmless: peers are learned again, and updates newer than the
// stored state are fetched again by the updates manager.
type kvStore struct {
	db  *bolt.DB
	log *slog.Logger

	mu    sync.RWMutex
	data  map[string]map[string][]byte
	dirty map[string]map[string]struct{}

	// flushMu serializes flushes, so that an older value never overwrites a
	// newer one on disk.
	flushMu sync.Mutex

	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
}

// openKV opens (or creates) the database file and loads it into memory. A
// damaged file is replaced by an empty one: everything in it can be rebuilt.
func openKV(path string, log *slog.Logger) (*kvStore, error) {
	db, err := openBolt(path)
	if isDamaged(err) {
		log.Warn("peer database is damaged, recreating it", "error", err)
		if rmErr := os.Remove(path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return nil, fmt.Errorf("remove damaged peer database: %w", rmErr)
		}
		db, err = openBolt(path)
	}
	if err != nil {
		return nil, fmt.Errorf("open peer database: %w", err)
	}

	s := &kvStore{
		db:    db,
		log:   log,
		data:  map[string]map[string][]byte{},
		dirty: map[string]map[string]struct{}{},
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	if err := s.load(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("read peer database: %w", err)
	}
	go s.flushLoop()
	return s, nil
}

// isDamaged reports whether bbolt refused the file for its content. Other
// errors (a lock held by another process, permissions, I/O) must not cost
// the data.
func isDamaged(err error) bool {
	return errors.Is(err, bolt.ErrInvalid) || errors.Is(err, bolt.ErrChecksum) || errors.Is(err, bolt.ErrVersionMismatch)
}

func openBolt(path string) (*bolt.DB, error) {
	return bolt.Open(path, 0o600, &bolt.Options{Timeout: kvOpenTimeout})
}

func (s *kvStore) load() error {
	return s.db.View(func(tx *bolt.Tx) error {
		return tx.ForEach(func(name []byte, b *bolt.Bucket) error {
			bucket := map[string][]byte{}
			s.data[string(name)] = bucket
			return b.ForEach(func(k, v []byte) error {
				if v != nil { // nil is a nested bucket, which this store never creates
					bucket[string(k)] = bytes.Clone(v)
				}
				return nil
			})
		})
	})
}

// get returns the value of a key. The returned slice must not be modified.
func (s *kvStore) get(bucket, key string) ([]byte, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.data[bucket][key]
	return v, ok
}

// put sets the value of a key. The store keeps the slice: the caller must not
// modify it afterwards.
func (s *kvStore) put(bucket, key string, value []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.data[bucket]
	if b == nil {
		b = map[string][]byte{}
		s.data[bucket] = b
	}
	if old, ok := b[key]; ok && bytes.Equal(old, value) {
		return
	}
	b[key] = value
	d := s.dirty[bucket]
	if d == nil {
		d = map[string]struct{}{}
		s.dirty[bucket] = d
	}
	d[key] = struct{}{}
}

// kvEntry is a key with its value.
type kvEntry struct {
	key   string
	value []byte
}

// withPrefix returns a snapshot of the entries of a bucket whose key starts
// with prefix, in no particular order.
func (s *kvStore) withPrefix(bucket, prefix string) []kvEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []kvEntry
	for k, v := range s.data[bucket] {
		if strings.HasPrefix(k, prefix) {
			out = append(out, kvEntry{key: k, value: v})
		}
	}
	return out
}

// flush commits all changed keys in one transaction.
func (s *kvStore) flush() error {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()

	s.mu.Lock()
	pending := make(map[string][]kvEntry, len(s.dirty))
	for bucket, keys := range s.dirty {
		entries := make([]kvEntry, 0, len(keys))
		for k := range keys {
			entries = append(entries, kvEntry{key: k, value: s.data[bucket][k]})
		}
		pending[bucket] = entries
	}
	s.dirty = map[string]map[string]struct{}{}
	s.mu.Unlock()
	if len(pending) == 0 {
		return nil
	}

	err := s.db.Update(func(tx *bolt.Tx) error {
		for bucket, entries := range pending {
			b, err := tx.CreateBucketIfNotExists([]byte(bucket))
			if err != nil {
				return err
			}
			for _, e := range entries {
				if err := b.Put([]byte(e.key), e.value); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err == nil {
		return nil
	}

	// Keep the keys dirty, so that the next flush retries them.
	s.mu.Lock()
	for bucket, entries := range pending {
		d := s.dirty[bucket]
		if d == nil {
			d = map[string]struct{}{}
			s.dirty[bucket] = d
		}
		for _, e := range entries {
			d[e.key] = struct{}{}
		}
	}
	s.mu.Unlock()
	return err
}

func (s *kvStore) flushLoop() {
	defer close(s.done)
	ticker := time.NewTicker(kvFlushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if err := s.flush(); err != nil {
				s.log.Warn("save peer database", "error", err)
			}
		case <-s.stop:
			return
		}
	}
}

// close writes the pending changes and closes the file. It is idempotent.
// Writers must have stopped: later puts are not persisted.
func (s *kvStore) close() error {
	s.closeOnce.Do(func() {
		close(s.stop)
		<-s.done
		flushErr := s.flush()
		s.closeErr = errors.Join(flushErr, s.db.Close())
	})
	return s.closeErr
}
