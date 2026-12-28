// Copyright (c) 2025 Pouya Vedadiyan. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package jetstream implements the store on NATS JetStream.
package jetstream

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	_nats "github.com/vedadiyan/kontrol/internal/filters/nats"
	"github.com/vedadiyan/kontrol/internal/store"
)

type (
	// Options describes the buckets.
	Options struct {
		// Prefix is the beginning of the names of the buckets.
		Prefix string
		// Replicas is the number of servers that store each bucket.
		Replicas int
		// Lease is the time after which a lease ends.
		Lease time.Duration
		// CacheBytes is the size of the bucket for cached responses.
		CacheBytes int64
	}

	// Store is a connection to JetStream. Its buckets are created when they are used for
	// the first time.
	Store struct {
		conn    *_nats.Conn
		options Options

		mut     sync.Mutex
		buckets *buckets
	}

	// buckets holds the buckets of a store.
	buckets struct {
		cache  jetstream.KeyValue
		values jetstream.KeyValue
		sagas  jetstream.KeyValue
		leases jetstream.KeyValue
		buried jetstream.KeyValue
		stream jetstream.Stream
	}

	// values implements store.Values.
	values struct{ *Store }

	// journal implements store.Journal.
	journal struct{ *Store }
)

const (
	// maxAge is the longest time for which a value is kept.
	maxAge = 7 * 24 * time.Hour
	// maxTries limits how often a number is read again because of other changes.
	maxTries = 20
	// headerBytes is the size of the time in front of every value.
	headerBytes = 8
)

// New returns a store on a server or on a list of servers, separated by commas.
func New(url string, options Options, opts ...nats.Option) *Store {
	return &Store{conn: _nats.NewConn(url, opts...), options: options}
}

// Values returns the values.
func (s *Store) Values() store.Values {
	return values{s}
}

// Journal returns the journal.
func (s *Store) Journal() store.Journal {
	return journal{s}
}

// Close closes the connection.
func (s *Store) Close() {
	s.conn.Close()
}

// open returns the buckets and creates them if they do not exist.
func (s *Store) open(ctx context.Context) (*buckets, error) {
	conn, err := s.conn.Get()
	if err != nil {
		return nil, err
	}
	s.mut.Lock()
	defer s.mut.Unlock()
	if s.buckets != nil {
		return s.buckets, nil
	}
	js, err := jetstream.New(conn)
	if err != nil {
		return nil, err
	}
	out := new(buckets)
	for _, item := range []struct {
		target *jetstream.KeyValue
		config jetstream.KeyValueConfig
	}{
		{&out.cache, jetstream.KeyValueConfig{Bucket: "cache", TTL: maxAge, MaxBytes: s.options.CacheBytes}},
		{&out.values, jetstream.KeyValueConfig{Bucket: "values", TTL: maxAge}},
		{&out.sagas, jetstream.KeyValueConfig{Bucket: "sagas"}},
		{&out.leases, jetstream.KeyValueConfig{Bucket: "leases", TTL: s.options.Lease}},
		{&out.buried, jetstream.KeyValueConfig{Bucket: "buried"}},
	} {
		item.config.Bucket = s.options.Prefix + "_" + item.config.Bucket
		item.config.Replicas = s.options.Replicas
		item.config.Storage = jetstream.FileStorage
		if *item.target, err = js.CreateOrUpdateKeyValue(ctx, item.config); err != nil {
			return nil, fmt.Errorf("bucket %s: %w", item.config.Bucket, err)
		}
	}
	if out.stream, err = js.Stream(ctx, "KV_"+s.options.Prefix+"_sagas"); err != nil {
		return nil, err
	}
	s.buckets = out
	return out, nil
}

// bucket returns the bucket and the name for a value. Names are hashed, because NATS
// does not allow every character.
func (v values) bucket(ctx context.Context, key string) (jetstream.KeyValue, string, error) {
	found, err := v.open(ctx)
	if err != nil {
		return nil, "", err
	}
	hash := sha256.Sum256([]byte(key))
	name := hex.EncodeToString(hash[:])
	if strings.HasPrefix(key, "cache:") {
		return found.cache, name, nil
	}
	return found.values, name, nil
}

// encode puts the time at which a value ends in front of it.
func encode(value []byte, ttl time.Duration) []byte {
	out := make([]byte, headerBytes, headerBytes+len(value))
	binary.BigEndian.PutUint64(out, uint64(time.Now().Add(ttl).UnixMilli()))
	return append(out, value...)
}

// decode returns a value and the time that is left. It returns ErrNotFound if it has
// ended.
func decode(data []byte) ([]byte, time.Duration, error) {
	if len(data) < headerBytes {
		return nil, 0, store.ErrNotFound
	}
	left := time.Until(time.UnixMilli(int64(binary.BigEndian.Uint64(data))))
	if left <= 0 {
		return nil, 0, store.ErrNotFound
	}
	return data[headerBytes:], left, nil
}

// find returns a value that has not ended, and the latest revision even if there is
// no such value.
func find(ctx context.Context, bucket jetstream.KeyValue, name string) ([]byte, time.Duration, uint64, error) {
	entry, err := bucket.Get(ctx, name)
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return nil, 0, 0, store.ErrNotFound
	}
	if err != nil {
		return nil, 0, 0, err
	}
	data, left, err := decode(entry.Value())
	return data, left, entry.Revision(), err
}

// Get returns a value.
func (v values) Get(ctx context.Context, key string) ([]byte, error) {
	bucket, name, err := v.bucket(ctx, key)
	if err != nil {
		return nil, err
	}
	out, _, _, err := find(ctx, bucket, name)
	return out, err
}

// Set stores a value.
func (v values) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	bucket, name, err := v.bucket(ctx, key)
	if err != nil {
		return err
	}
	_, err = bucket.Put(ctx, name, encode(value, ttl))
	return err
}

// Create stores a value if there is none.
func (v values) Create(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	bucket, name, err := v.bucket(ctx, key)
	if err != nil {
		return false, err
	}
	_, _, revision, err := find(ctx, bucket, name)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	err = write(ctx, bucket, name, encode(value, ttl), revision)
	if errors.Is(err, store.ErrConflict) {
		return false, nil
	}
	return err == nil, err
}

// write stores a value if its revision is still the latest one. 0 means that there is
// none.
func write(ctx context.Context, bucket jetstream.KeyValue, name string, data []byte, revision uint64) error {
	var err error
	if revision == 0 {
		_, err = bucket.Create(ctx, name, data)
	} else {
		_, err = bucket.Update(ctx, name, data, revision)
	}
	return convert(err)
}

// convert returns the errors of the package store.
func convert(err error) error {
	var api *jetstream.APIError
	switch {
	case errors.Is(err, jetstream.ErrKeyExists), errors.As(err, &api) && api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence:
		{
			return store.ErrConflict
		}
	case errors.Is(err, jetstream.ErrKeyNotFound):
		{
			return store.ErrNotFound
		}
	default:
		{
			return err
		}
	}
}

// Delete removes a value.
func (v values) Delete(ctx context.Context, key string) error {
	bucket, name, err := v.bucket(ctx, key)
	if err != nil {
		return err
	}
	return bucket.Delete(ctx, name)
}

// Increment adds one to a number.
func (v values) Increment(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	bucket, name, err := v.bucket(ctx, key)
	if err != nil {
		return 0, err
	}
	for range maxTries {
		data, left, revision, err := find(ctx, bucket, name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return 0, err
		}
		number := uint64(1)
		if err == nil && len(data) == 8 {
			number, ttl = binary.BigEndian.Uint64(data)+1, left
		}
		err = write(ctx, bucket, name, encode(binary.BigEndian.AppendUint64(nil, number), ttl), revision)
		if !errors.Is(err, store.ErrConflict) {
			return int64(number), err
		}
	}
	return 0, fmt.Errorf("too many changes at the same time: %w", store.ErrConflict)
}

// Create stores a new record.
func (j journal) Create(ctx context.Context, id string, data []byte) (uint64, error) {
	found, err := j.open(ctx)
	if err != nil {
		return 0, err
	}
	out, err := found.sagas.Create(ctx, id, data)
	return out, convert(err)
}

// Get returns a record. An empty one is left if a pod has ended between the two steps
// of Remove.
func (j journal) Get(ctx context.Context, id string) ([]byte, uint64, error) {
	found, err := j.open(ctx)
	if err != nil {
		return nil, 0, err
	}
	entry, err := found.sagas.Get(ctx, id)
	if err != nil {
		return nil, 0, convert(err)
	}
	if len(entry.Value()) == 0 {
		_ = j.purge(ctx, found, id)
		return nil, 0, store.ErrNotFound
	}
	return entry.Value(), entry.Revision(), nil
}

// Update replaces a record.
func (j journal) Update(ctx context.Context, id string, data []byte, revision uint64) (uint64, error) {
	found, err := j.open(ctx)
	if err != nil {
		return 0, err
	}
	out, err := found.sagas.Update(ctx, id, data, revision)
	return out, convert(err)
}

// Remove removes a record. JetStream cannot remove a message with a condition, so it
// is made empty first. Only that step decides.
func (j journal) Remove(ctx context.Context, id string, revision uint64) error {
	if _, err := j.Update(ctx, id, nil, revision); err != nil {
		return err
	}
	if found, err := j.open(ctx); err == nil {
		_ = j.purge(ctx, found, id)
	}
	return nil
}

// purge removes all traces of a record. Deleting the key would leave a mark forever.
func (j journal) purge(ctx context.Context, found *buckets, id string) error {
	return found.stream.Purge(ctx, jetstream.WithPurgeSubject("$KV."+j.options.Prefix+"_sagas."+id))
}

// list returns the keys of a bucket.
func list(ctx context.Context, bucket jetstream.KeyValue) ([]string, error) {
	keys, err := bucket.Keys(ctx)
	if errors.Is(err, jetstream.ErrNoKeysFound) {
		return nil, nil
	}
	return keys, err
}

// Unleased returns the records without a lease.
func (j journal) Unleased(ctx context.Context) ([]string, error) {
	found, err := j.open(ctx)
	if err != nil {
		return nil, err
	}
	ids, err := list(ctx, found.sagas)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	// The leases are read later than the records, so a new record is never without one.
	leases, err := list(ctx, found.leases)
	if err != nil {
		return nil, err
	}
	leased := make(map[string]bool, len(leases))
	for _, id := range leases {
		leased[id] = true
	}
	var out []string
	for _, id := range ids {
		if !leased[id] {
			out = append(out, id)
		}
	}
	return out, nil
}

// Acquire creates a lease.
func (j journal) Acquire(ctx context.Context, id string, owner string) (bool, error) {
	found, err := j.open(ctx)
	if err != nil {
		return false, err
	}
	_, err = found.leases.Create(ctx, id, []byte(owner))
	if err = convert(err); errors.Is(err, store.ErrConflict) {
		return false, nil
	}
	return err == nil, err
}

// lease returns the revision of a lease of the owner.
func (j journal) lease(ctx context.Context, id string, owner string) (jetstream.KeyValue, uint64, error) {
	found, err := j.open(ctx)
	if err != nil {
		return nil, 0, err
	}
	entry, err := found.leases.Get(ctx, id)
	if errors.Is(err, jetstream.ErrKeyNotFound) || err == nil && string(entry.Value()) != owner {
		return nil, 0, store.ErrConflict
	}
	if err != nil {
		return nil, 0, err
	}
	return found.leases, entry.Revision(), nil
}

// Renew extends a lease.
func (j journal) Renew(ctx context.Context, id string, owner string) error {
	leases, revision, err := j.lease(ctx, id, owner)
	if err != nil {
		return err
	}
	_, err = leases.Update(ctx, id, []byte(owner), revision)
	return convert(err)
}

// Release ends a lease.
func (j journal) Release(ctx context.Context, id string, owner string) error {
	leases, revision, err := j.lease(ctx, id, owner)
	if errors.Is(err, store.ErrConflict) {
		return nil
	}
	if err != nil {
		return err
	}
	return convert(leases.Delete(ctx, id, jetstream.LastRevision(revision)))
}

// Bury moves a record away. If the pod ends between the two steps, the record is in
// both places, and nothing is lost.
func (j journal) Bury(ctx context.Context, id string, data []byte, revision uint64) error {
	found, err := j.open(ctx)
	if err != nil {
		return err
	}
	if _, err := found.buried.Put(ctx, id, data); err != nil {
		return err
	}
	return j.Remove(ctx, id, revision)
}

// Buried returns the records that were moved away.
func (j journal) Buried(ctx context.Context) (map[string][]byte, error) {
	found, err := j.open(ctx)
	if err != nil {
		return nil, err
	}
	ids, err := list(ctx, found.buried)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(ids))
	for _, id := range ids {
		entry, err := found.buried.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		out[id] = entry.Value()
	}
	return out, nil
}

// Revive moves a record back.
func (j journal) Revive(ctx context.Context, id string, data []byte) error {
	found, err := j.open(ctx)
	if err != nil {
		return err
	}
	if _, err := found.buried.Get(ctx, id); err != nil {
		return convert(err)
	}
	if _, err := found.sagas.Create(ctx, id, data); err != nil {
		return convert(err)
	}
	return found.buried.Purge(ctx, id)
}
