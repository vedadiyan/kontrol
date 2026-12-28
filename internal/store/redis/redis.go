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

// Package redis implements the store on Redis and on servers that are compatible with
// it, such as Valkey.
package redis

import (
	"context"
	"crypto/tls"
	"errors"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/vedadiyan/kontrol/internal/store"
)

type (
	// Store is a connection to Redis.
	Store struct {
		client redis.UniversalClient
		prefix string
		lease  time.Duration
	}

	// values implements store.Values.
	values struct{ *Store }

	// journal implements store.Journal. All its keys have the same hash tag, so that a
	// transaction can use them in a cluster.
	journal struct{ *Store }
)

const (
	// dataField is the field of a record with its content.
	dataField = "d"
	// revisionField is the field of a record with its revision.
	revisionField = "r"
)

// silent ignores the log of the library, because every error is also returned.
type silent struct{}

// Printf does nothing.
func (silent) Printf(context.Context, string, ...any) {}

// New returns a store. The connection is opened when it is used for the first time. A
// list of addresses, separated by commas, belongs to a cluster. A user, a password and
// config can be empty.
func New(url string, user string, password string, config *tls.Config, prefix string, lease time.Duration) (*Store, error) {
	redis.SetLogger(silent{})
	first, others, _ := strings.Cut(url, ",")
	options, err := redis.ParseURL(first)
	if err != nil {
		return nil, err
	}
	universal := &redis.UniversalOptions{Addrs: []string{options.Addr}, Username: options.Username, Password: options.Password, DB: options.DB, TLSConfig: options.TLSConfig, ClientName: "kontrol"}
	for _, address := range strings.Split(others, ",") {
		if address == "" {
			continue
		}
		other, err := redis.ParseURL(address)
		if err != nil {
			return nil, err
		}
		universal.Addrs = append(universal.Addrs, other.Addr)
	}
	if user != "" {
		universal.Username = user
	}
	if password != "" {
		universal.Password = password
	}
	if config != nil {
		universal.TLSConfig = config
	}
	return &Store{client: redis.NewUniversalClient(universal), prefix: prefix, lease: lease}, nil
}

// Values returns the values.
func (s *Store) Values() store.Values {
	return values{s}
}

// Journal returns the journal.
func (s *Store) Journal() store.Journal {
	return journal{s}
}

// Close closes the connections.
func (s *Store) Close() {
	_ = s.client.Close()
}

// key returns the name of a value.
func (v values) key(key string) string {
	return v.prefix + ":value:" + key
}

// Get returns a value.
func (v values) Get(ctx context.Context, key string) ([]byte, error) {
	out, err := v.client.Get(ctx, v.key(key)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, store.ErrNotFound
	}
	return out, err
}

// Set stores a value.
func (v values) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return v.client.Set(ctx, v.key(key), value, ttl).Err()
}

// Create stores a value if there is none.
func (v values) Create(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	return create(v.client.SetArgs(ctx, v.key(key), value, redis.SetArgs{Mode: "NX", TTL: ttl}))
}

// Delete removes a value.
func (v values) Delete(ctx context.Context, key string) error {
	return v.client.Del(ctx, v.key(key)).Err()
}

// Increment adds one to a number.
func (v values) Increment(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	name := v.key(key)
	var out *redis.IntCmd
	// Both commands run together, so a number never exists without its end.
	_, err := v.client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.SetArgs(ctx, name, 0, redis.SetArgs{Mode: "NX", TTL: max(time.Millisecond, ttl)})
		out = pipe.Incr(ctx, name)
		return nil
	})
	if err != nil && !errors.Is(err, redis.Nil) {
		return 0, err
	}
	return out.Result()
}

// create returns whether a command with NX has stored its value.
func create(result *redis.StatusCmd) (bool, error) {
	err := result.Err()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	return err == nil, err
}

// key returns the name of a key of the journal.
func (j journal) key(kind string, id string) string {
	return "{" + j.prefix + "}:" + kind + ":" + id
}

// transaction runs the commands of write if nobody else changes the record or the
// lease with the given key between read and write. Redis checks that, so no pod can
// overwrite the change of another one.
func (j journal) transaction(ctx context.Context, key string, read func(tx *redis.Tx) error, write func(pipe redis.Pipeliner)) error {
	err := j.client.Watch(ctx, func(tx *redis.Tx) error {
		if err := read(tx); err != nil {
			return err
		}
		_, err := tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
			write(pipe)
			return nil
		})
		return err
	}, key)
	if errors.Is(err, redis.TxFailedErr) {
		return store.ErrConflict
	}
	return err
}

// expect returns a function that checks the revision of a record.
func (j journal) expect(ctx context.Context, key string, revision uint64) func(tx *redis.Tx) error {
	return func(tx *redis.Tx) error {
		current, err := tx.HGet(ctx, key, revisionField).Uint64()
		switch {
		case errors.Is(err, redis.Nil):
			{
				return store.ErrNotFound
			}
		case err != nil:
			{
				return err
			}
		case current != revision:
			{
				return store.ErrConflict
			}
		default:
			{
				return nil
			}
		}
	}
}

// put adds the commands that store a record.
func (j journal) put(ctx context.Context, pipe redis.Pipeliner, id string, data []byte, revision uint64) {
	pipe.HSet(ctx, j.key("saga", id), dataField, data, revisionField, revision)
	pipe.SAdd(ctx, j.key("sagas", ""), id)
}

// firstRevision returns the revision of a new record. It depends on the time, so that
// it differs from the ones of an earlier record with the same ID.
func firstRevision() uint64 {
	return uint64(time.Now().UnixNano())
}

// Create stores a new record.
func (j journal) Create(ctx context.Context, id string, data []byte) (uint64, error) {
	key, revision := j.key("saga", id), firstRevision()
	err := j.transaction(ctx, key, func(tx *redis.Tx) error {
		found, err := tx.Exists(ctx, key).Result()
		if err == nil && found != 0 {
			err = store.ErrConflict
		}
		return err
	}, func(pipe redis.Pipeliner) {
		j.put(ctx, pipe, id, data, revision)
	})
	return revision, err
}

// Get returns a record.
func (j journal) Get(ctx context.Context, id string) ([]byte, uint64, error) {
	var out struct {
		Data     []byte `redis:"d"`
		Revision uint64 `redis:"r"`
	}
	result := j.client.HGetAll(ctx, j.key("saga", id))
	if err := result.Err(); err != nil {
		return nil, 0, err
	}
	if len(result.Val()) == 0 {
		return nil, 0, store.ErrNotFound
	}
	err := result.Scan(&out)
	return out.Data, out.Revision, err
}

// Update replaces a record.
func (j journal) Update(ctx context.Context, id string, data []byte, revision uint64) (uint64, error) {
	key := j.key("saga", id)
	err := j.transaction(ctx, key, j.expect(ctx, key, revision), func(pipe redis.Pipeliner) {
		j.put(ctx, pipe, id, data, revision+1)
	})
	return revision + 1, err
}

// Remove removes a record.
func (j journal) Remove(ctx context.Context, id string, revision uint64) error {
	key := j.key("saga", id)
	return j.transaction(ctx, key, j.expect(ctx, key, revision), func(pipe redis.Pipeliner) {
		pipe.Del(ctx, key)
		pipe.SRem(ctx, j.key("sagas", ""), id)
	})
}

// Unleased returns the records without a lease.
func (j journal) Unleased(ctx context.Context) ([]string, error) {
	ids, err := j.client.SMembers(ctx, j.key("sagas", "")).Result()
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = j.key("lease", id)
	}
	leases, err := j.client.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, err
	}
	var out []string
	for i := range ids {
		if leases[i] == nil {
			out = append(out, ids[i])
		}
	}
	return out, nil
}

// Acquire creates a lease.
func (j journal) Acquire(ctx context.Context, id string, owner string) (bool, error) {
	return create(j.client.SetArgs(ctx, j.key("lease", id), owner, redis.SetArgs{Mode: "NX", TTL: j.lease}))
}

// owned returns a function that checks the owner of a lease.
func (j journal) owned(ctx context.Context, key string, owner string) func(tx *redis.Tx) error {
	return func(tx *redis.Tx) error {
		current, err := tx.Get(ctx, key).Result()
		if errors.Is(err, redis.Nil) || err == nil && current != owner {
			return store.ErrConflict
		}
		return err
	}
}

// Renew extends a lease.
func (j journal) Renew(ctx context.Context, id string, owner string) error {
	key := j.key("lease", id)
	var renewed *redis.BoolCmd
	err := j.transaction(ctx, key, j.owned(ctx, key, owner), func(pipe redis.Pipeliner) {
		renewed = pipe.PExpire(ctx, key, j.lease)
	})
	if err == nil && !renewed.Val() {
		// The lease has ended in the meantime.
		return store.ErrConflict
	}
	return err
}

// Release ends a lease.
func (j journal) Release(ctx context.Context, id string, owner string) error {
	key := j.key("lease", id)
	err := j.transaction(ctx, key, j.owned(ctx, key, owner), func(pipe redis.Pipeliner) {
		pipe.Del(ctx, key)
	})
	if errors.Is(err, store.ErrConflict) {
		return nil
	}
	return err
}

// Bury moves a record away.
func (j journal) Bury(ctx context.Context, id string, data []byte, revision uint64) error {
	key := j.key("saga", id)
	return j.transaction(ctx, key, j.expect(ctx, key, revision), func(pipe redis.Pipeliner) {
		pipe.HSet(ctx, j.key("buried", ""), id, data)
		pipe.Del(ctx, key)
		pipe.SRem(ctx, j.key("sagas", ""), id)
	})
}

// Buried returns the records that were moved away.
func (j journal) Buried(ctx context.Context) (map[string][]byte, error) {
	found, err := j.client.HGetAll(ctx, j.key("buried", "")).Result()
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(found))
	for id, data := range found {
		out[id] = []byte(data)
	}
	return out, nil
}

// Revive moves a record back.
func (j journal) Revive(ctx context.Context, id string, data []byte) error {
	buried := j.key("buried", "")
	return j.transaction(ctx, buried, func(tx *redis.Tx) error {
		found, err := tx.HExists(ctx, buried, id).Result()
		if err == nil && !found {
			err = store.ErrNotFound
		}
		return err
	}, func(pipe redis.Pipeliner) {
		pipe.HDel(ctx, buried, id)
		j.put(ctx, pipe, id, data, firstRevision())
	})
}
