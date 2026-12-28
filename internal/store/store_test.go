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

package store_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vedadiyan/kontrol/internal/store"
	"github.com/vedadiyan/kontrol/internal/store/jetstream"
	"github.com/vedadiyan/kontrol/internal/store/redis"
	"github.com/vedadiyan/kontrol/internal/testenv"
)

const lease = 2 * time.Second

var key = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("k"), 32))

// each runs a test with every implementation.
func each(t *testing.T, fn func(t *testing.T, s store.Store)) {
	t.Run("memory", func(t *testing.T) { fn(t, store.NewMemory(lease)) })
	t.Run("redis", func(t *testing.T) {
		s, err := redis.New(testenv.Redis(t), "", "", nil, "test", lease)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		fn(t, s)
	})
	newJetStream := func(t *testing.T) store.Store {
		return jetstream.New(testenv.NATS(t), jetstream.Options{Prefix: "test", Replicas: 1, Lease: lease, CacheBytes: 1 << 20})
	}
	t.Run("jetstream", func(t *testing.T) {
		s := newJetStream(t)
		defer s.Close()
		fn(t, s)
	})
	t.Run("sealed", func(t *testing.T) {
		s := newJetStream(t)
		defer s.Close()
		sealed, err := store.NewSealed(s, key)
		if err != nil {
			t.Fatal(err)
		}
		fn(t, sealed)
	})
}

func TestValues(t *testing.T) {
	ctx := context.Background()
	each(t, func(t *testing.T, s store.Store) {
		t.Parallel()
		values := s.Values()
		for _, key := range []string{"cache:a b/*>.\n", "plain"} {
			if _, err := values.Get(ctx, key); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("got %v", err)
			}
			if ok, err := values.Create(ctx, key, []byte("1"), time.Minute); err != nil || !ok {
				t.Fatalf("got %t, %v", ok, err)
			}
			if ok, err := values.Create(ctx, key, []byte("2"), time.Minute); err != nil || ok {
				t.Fatalf("created twice: %t, %v", ok, err)
			}
			if data, err := values.Get(ctx, key); err != nil || string(data) != "1" {
				t.Fatalf("got %q, %v", data, err)
			}
			if err := values.Set(ctx, key, []byte{}, time.Minute); err != nil {
				t.Fatal(err)
			}
			if data, err := values.Get(ctx, key); err != nil || len(data) != 0 {
				t.Fatalf("got %q, %v", data, err)
			}
			if err := values.Delete(ctx, key); err != nil {
				t.Fatal(err)
			}
			if _, err := values.Get(ctx, key); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("got %v", err)
			}
			if ok, err := values.Create(ctx, key, []byte("3"), 100*time.Millisecond); err != nil || !ok {
				t.Fatalf("after a delete: got %t, %v", ok, err)
			}
			time.Sleep(150 * time.Millisecond)
			if _, err := values.Get(ctx, key); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("after its end: got %v", err)
			}
			if ok, err := values.Create(ctx, key, []byte("4"), time.Minute); err != nil || !ok {
				t.Fatalf("after its end: got %t, %v", ok, err)
			}
		}

		// Only one of several pods can create a value.
		var created atomic.Int32
		var group sync.WaitGroup
		for range 8 {
			group.Go(func() {
				if ok, err := values.Create(ctx, "race", []byte("x"), time.Minute); err == nil && ok {
					created.Add(1)
				}
			})
		}
		group.Wait()
		if created.Load() != 1 {
			t.Errorf("created %d times", created.Load())
		}
	})
}

func TestIncrement(t *testing.T) {
	ctx := context.Background()
	each(t, func(t *testing.T, s store.Store) {
		t.Parallel()
		values := s.Values()
		var mut sync.Mutex
		var got []int64
		var group sync.WaitGroup
		for range 4 {
			group.Go(func() {
				for range 5 {
					number, err := values.Increment(ctx, "n", 3*time.Second)
					if err != nil {
						t.Error(err)
						return
					}
					mut.Lock()
					got = append(got, number)
					mut.Unlock()
				}
			})
		}
		group.Wait()
		slices.Sort(got)
		for i := range got {
			if got[i] != int64(i+1) {
				t.Fatalf("got %v", got)
			}
		}
		time.Sleep(3100 * time.Millisecond)
		if number, err := values.Increment(ctx, "n", time.Second); err != nil || number != 1 {
			t.Errorf("after its end: got %d, %v", number, err)
		}
	})
}

func TestJournal(t *testing.T) {
	ctx := context.Background()
	each(t, func(t *testing.T, s store.Store) {
		t.Parallel()
		journal := s.Journal()
		unleased := func(want ...string) {
			t.Helper()
			got, err := journal.Unleased(ctx)
			slices.Sort(got)
			if err != nil || !slices.Equal(got, want) {
				t.Fatalf("unleased: got %q, %v, want %q", got, err, want)
			}
		}
		unleased()
		if _, _, err := journal.Get(ctx, "A"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("got %v", err)
		}
		first, err := journal.Create(ctx, "A", []byte("1"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := journal.Create(ctx, "A", []byte("x")); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("created twice: %v", err)
		}
		unleased("A")
		second, err := journal.Update(ctx, "A", []byte("2"), first)
		if err != nil || second == first {
			t.Fatalf("got %d, %v", second, err)
		}
		if _, err := journal.Update(ctx, "A", []byte("x"), first); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("old revision: %v", err)
		}
		if err := journal.Remove(ctx, "A", first); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("old revision: %v", err)
		}
		if data, revision, err := journal.Get(ctx, "A"); err != nil || string(data) != "2" || revision != second {
			t.Fatalf("got %q, %d, %v", data, revision, err)
		}

		// Leases.
		if ok, err := journal.Acquire(ctx, "A", "one"); err != nil || !ok {
			t.Fatalf("got %t, %v", ok, err)
		}
		if ok, err := journal.Acquire(ctx, "A", "two"); err != nil || ok {
			t.Fatalf("acquired twice: %t, %v", ok, err)
		}
		unleased()
		if err := journal.Renew(ctx, "A", "two"); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("wrong owner: %v", err)
		}
		if err := journal.Release(ctx, "A", "two"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(lease * 2 / 3)
		if err := journal.Renew(ctx, "A", "one"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(lease * 2 / 3)
		unleased()
		time.Sleep(lease)
		unleased("A")
		if err := journal.Renew(ctx, "A", "one"); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("after its end: %v", err)
		}
		if ok, err := journal.Acquire(ctx, "A", "two"); err != nil || !ok {
			t.Fatalf("after its end: got %t, %v", ok, err)
		}
		if err := journal.Release(ctx, "A", "two"); err != nil {
			t.Fatal(err)
		}
		unleased("A")

		// Records that were given up.
		if err := journal.Bury(ctx, "A", []byte("3"), second); err != nil {
			t.Fatal(err)
		}
		unleased()
		if found, err := journal.Buried(ctx); err != nil || len(found) != 1 || string(found["A"]) != "3" {
			t.Fatalf("got %q, %v", found, err)
		}
		if err := journal.Revive(ctx, "A", []byte("4")); err != nil {
			t.Fatal(err)
		}
		if err := journal.Revive(ctx, "A", []byte("4")); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("revived twice: %v", err)
		}
		data, revision, err := journal.Get(ctx, "A")
		if err != nil || string(data) != "4" {
			t.Fatalf("got %q, %v", data, err)
		}
		if err := journal.Remove(ctx, "A", revision); err != nil {
			t.Fatal(err)
		}
		unleased()
		if _, _, err := journal.Get(ctx, "A"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("got %v", err)
		}
		if err := journal.Remove(ctx, "A", revision); err == nil {
			t.Fatal("removed twice")
		}
		if found, err := journal.Buried(ctx); err != nil || len(found) != 0 {
			t.Fatalf("got %q, %v", found, err)
		}
	})
}

func TestSealed(t *testing.T) {
	ctx := context.Background()
	memory := store.NewMemory(lease)
	sealed, err := store.NewSealed(memory, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := sealed.Values().Set(ctx, "a", []byte("secret text"), time.Minute); err != nil {
		t.Fatal(err)
	}
	data, _ := memory.Values().Get(ctx, "a")
	if bytes.Contains(data, []byte("secret")) {
		t.Error("value is not encrypted")
	}
	_ = memory.Values().Set(ctx, "b", data, time.Minute)
	_ = memory.Values().Set(ctx, "c", []byte("short"), time.Minute)
	for _, name := range []string{"b", "c"} {
		if got, err := sealed.Values().Get(ctx, name); err == nil {
			t.Errorf("%s: got %q", name, got)
		}
	}
	other, _ := store.NewSealed(memory, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), 32)))
	if got, err := other.Values().Get(ctx, "a"); err == nil {
		t.Errorf("wrong key: got %q", got)
	}
	revision, _ := memory.Journal().Create(ctx, "a", []byte("damaged"))
	if _, _, err := sealed.Journal().Get(ctx, "a"); err == nil {
		t.Error("a damaged record was returned")
	}
	_ = memory.Journal().Bury(ctx, "a", []byte("damaged"), revision)
	if _, err := sealed.Journal().Buried(ctx); err == nil {
		t.Error("a damaged record was returned")
	}
	for _, text := range []string{"", "x", strings.Repeat("a", 44)} {
		if _, err := store.NewSealed(memory, text); err == nil {
			t.Errorf("key %q was accepted", text)
		}
	}
}

// Without a server, everything must fail soon.
func TestUnavailable(t *testing.T) {
	r, err := redis.New("redis://127.0.0.1:1", "u", "p", nil, "test", lease)
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]store.Store{"redis": r, "jetstream": jetstream.New("nats://127.0.0.1:1", jetstream.Options{Prefix: "test", Replicas: 1, Lease: lease})} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		values, journal := s.Values(), s.Journal()
		_, get := values.Get(ctx, "a")
		_, create := values.Create(ctx, "a", nil, time.Second)
		_, increment := values.Increment(ctx, "a", time.Second)
		_, add := journal.Create(ctx, "a", nil)
		_, _, read := journal.Get(ctx, "a")
		_, update := journal.Update(ctx, "a", nil, 1)
		_, unleased := journal.Unleased(ctx)
		_, acquire := journal.Acquire(ctx, "a", "b")
		_, buried := journal.Buried(ctx)
		for i, err := range []error{get, create, increment, add, read, update, unleased, acquire, buried, values.Set(ctx, "a", nil, time.Second), values.Delete(ctx, "a"),
			journal.Remove(ctx, "a", 1), journal.Renew(ctx, "a", "b"), journal.Release(ctx, "a", "b"), journal.Bury(ctx, "a", nil, 1), journal.Revive(ctx, "a", nil)} {
			if err == nil || errors.Is(err, store.ErrNotFound) {
				t.Errorf("%s: access %d: got %v", name, i, err)
			}
		}
		s.Close()
	}
	for _, url := range []string{"x", "redis://a:1,x"} {
		if _, err := redis.New(url, "", "", nil, "test", lease); err == nil {
			t.Errorf("%s was accepted", url)
		}
	}
}
