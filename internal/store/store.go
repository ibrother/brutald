// Package store persists brutald state in an embedded bbolt (B+tree, copy-on-write,
// fsync on commit) database. The data set is tiny: one record per client IP plus
// the log read position.
package store

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"strconv"
	"time"

	bolt "go.etcd.io/bbolt"
)

var (
	bRules = []byte("rules") // key: prefix string, value: rate(8) lastSeen(8) pinned(1)
	bMeta  = []byte("meta")
)

type Row struct {
	Prefix   netip.Prefix
	Rate     uint64
	LastSeen time.Time
	Pinned   bool // adopted from the kernel and not host-length; never expires
}

// Store opens the database file per operation instead of holding it open, so that
// `brutald dump` can read it while the daemon runs (writes happen every ~30s, and
// opening a bbolt file is a few syscalls).
type Store struct{ path string }

// Open prepares the database file (creating buckets if needed).
func Open(path string) (*Store, error) {
	s := &Store{path: path}
	err := s.update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{bRules, bMeta} {
			if _, err := tx.CreateBucketIfNotExists(b); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) update(fn func(*bolt.Tx) error) error {
	db, err := bolt.Open(s.path, 0o600, &bolt.Options{Timeout: 3 * time.Second})
	if err != nil {
		return fmt.Errorf("open %s: %w", s.path, err)
	}
	defer db.Close()
	return db.Update(fn)
}

func (s *Store) view(fn func(*bolt.Tx) error) error {
	db, err := bolt.Open(s.path, 0o600, &bolt.Options{ReadOnly: true, Timeout: 3 * time.Second})
	if err != nil {
		return fmt.Errorf("open %s: %w", s.path, err)
	}
	defer db.Close()
	return db.View(fn)
}

// OpenReadOnly checks that the database exists and can be read.
func OpenReadOnly(path string) (*Store, error) {
	s := &Store{path: path}
	if err := s.view(func(tx *bolt.Tx) error { return nil }); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return nil }

func encode(r Row) []byte {
	v := make([]byte, 17)
	binary.BigEndian.PutUint64(v[0:], r.Rate)
	binary.BigEndian.PutUint64(v[8:], uint64(r.LastSeen.Unix()))
	if r.Pinned {
		v[16] = 1
	}
	return v
}

func decode(k, v []byte) (Row, bool) {
	pf, err := netip.ParsePrefix(string(k))
	if err != nil || len(v) != 17 {
		return Row{}, false // corrupt record; ignore
	}
	return Row{
		Prefix:   pf,
		Rate:     binary.BigEndian.Uint64(v[0:]),
		LastSeen: time.Unix(int64(binary.BigEndian.Uint64(v[8:])), 0),
		Pinned:   v[16] != 0,
	}, true
}

func (s *Store) All() ([]Row, error) {
	var out []Row
	err := s.view(func(tx *bolt.Tx) error {
		return tx.Bucket(bRules).ForEach(func(k, v []byte) error {
			if r, ok := decode(k, v); ok {
				out = append(out, r)
			}
			return nil
		})
	})
	return out, err
}

// Replace atomically makes the rules table equal to rows.
func (s *Store) Replace(rows []Row) error {
	return s.update(func(tx *bolt.Tx) error {
		if err := tx.DeleteBucket(bRules); err != nil {
			return err
		}
		b, err := tx.CreateBucket(bRules)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if err := b.Put([]byte(r.Prefix.String()), encode(r)); err != nil {
				return err
			}
		}
		return nil
	})
}

// Save upserts rows, deletes the given prefixes and stores meta, in one transaction.
func (s *Store) Save(upserts []Row, deletes []netip.Prefix, meta map[string]string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bRules)
		for _, d := range deletes {
			if err := b.Delete([]byte(d.String())); err != nil {
				return err
			}
		}
		for _, r := range upserts {
			if err := b.Put([]byte(r.Prefix.String()), encode(r)); err != nil {
				return err
			}
		}
		m := tx.Bucket(bMeta)
		for k, v := range meta {
			if err := m.Put([]byte(k), []byte(v)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) Meta(k string) (string, bool) {
	var out string
	var ok bool
	_ = s.view(func(tx *bolt.Tx) error {
		if v := tx.Bucket(bMeta).Get([]byte(k)); v != nil {
			out, ok = string(v), true
		}
		return nil
	})
	return out, ok
}

// TailPos returns the saved log position (inode 0 if none).
func (s *Store) TailPos() (inode uint64, off int64) {
	if v, ok := s.Meta("tail_inode"); ok {
		inode, _ = strconv.ParseUint(v, 10, 64)
	}
	if v, ok := s.Meta("tail_off"); ok {
		off, _ = strconv.ParseInt(v, 10, 64)
	}
	return
}
