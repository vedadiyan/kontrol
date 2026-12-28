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

// Package store describes storage that several pods share. The implementations are in
// its sub-packages.
package store

import (
	"context"
	"errors"
	"time"
)

type (
	// Values stores values for a limited time.
	Values interface {
		// Get returns a value, or ErrNotFound.
		Get(ctx context.Context, key string) ([]byte, error)
		// Set stores a value.
		Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
		// Create stores a value if there is none. It returns whether it did.
		Create(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error)
		// Delete removes a value.
		Delete(ctx context.Context, key string) error
		// Increment adds one to a number, which starts at 0 and is removed ttl after its
		// first use. It returns the new number.
		Increment(ctx context.Context, key string, ttl time.Duration) (int64, error)
	}

	// Journal stores records until they are removed. Every change gives a record a new
	// revision, so that nobody can change it without knowing its content. A lease shows
	// that somebody works on a record. It ends by itself if it is not renewed.
	Journal interface {
		// Create stores a new record.
		Create(ctx context.Context, id string, data []byte) (uint64, error)
		// Get returns a record, or ErrNotFound.
		Get(ctx context.Context, id string) ([]byte, uint64, error)
		// Update replaces a record. It returns ErrConflict if the revision is not the
		// latest one.
		Update(ctx context.Context, id string, data []byte, revision uint64) (uint64, error)
		// Remove removes a record. It returns ErrConflict like Update.
		Remove(ctx context.Context, id string, revision uint64) error
		// Unleased returns the records without a lease.
		Unleased(ctx context.Context) ([]string, error)
		// Acquire creates a lease. It returns false if there is one already.
		Acquire(ctx context.Context, id string, owner string) (bool, error)
		// Renew extends a lease of the owner. It returns ErrConflict if there is none.
		Renew(ctx context.Context, id string, owner string) error
		// Release ends a lease of the owner.
		Release(ctx context.Context, id string, owner string) error
		// Bury moves a record to the ones that nobody works on any more.
		Bury(ctx context.Context, id string, data []byte, revision uint64) error
		// Buried returns the records that were moved by Bury.
		Buried(ctx context.Context) (map[string][]byte, error)
		// Revive moves a record back, so that somebody works on it again.
		Revive(ctx context.Context, id string, data []byte) error
	}

	// Store is a connection to a storage.
	Store interface {
		// Values returns the values.
		Values() Values
		// Journal returns the journal.
		Journal() Journal
		// Close closes the connection.
		Close()
	}
)

var (
	// ErrNotFound is returned if there is no value or record.
	ErrNotFound = errors.New("not found")
	// ErrConflict is returned if somebody else has changed a record or its lease.
	ErrConflict = errors.New("changed by another pod")
)
