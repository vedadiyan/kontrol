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

package store

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

type (
	// Sealed encrypts everything before it is stored. Keys, IDs and numbers are not
	// encrypted.
	Sealed struct {
		Store
		aead cipher.AEAD
	}

	// sealedValues implements Values.
	sealedValues struct {
		Values
		sealed *Sealed
	}

	// sealedJournal implements Journal.
	sealedJournal struct {
		Journal
		sealed *Sealed
	}
)

// NewSealed returns a store that encrypts with XChaCha20-Poly1305. The key is written
// in base64 and has 32 bytes.
func NewSealed(store Store, key string) (*Sealed, error) {
	data, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(data) != chacha20poly1305.KeySize {
		return nil, errors.New("the key must have 32 bytes, written in base64")
	}
	// Its nonce is long enough to be chosen at random for every value.
	aead, err := chacha20poly1305.NewX(data)
	if err != nil {
		return nil, err
	}
	return &Sealed{Store: store, aead: aead}, nil
}

// Values returns the encrypted values.
func (s *Sealed) Values() Values {
	return &sealedValues{s.Store.Values(), s}
}

// Journal returns the encrypted journal.
func (s *Sealed) Journal() Journal {
	return &sealedJournal{s.Store.Journal(), s}
}

// seal encrypts data. The name belongs to it, so that nobody can exchange two values.
func (s *Sealed) seal(name string, data []byte) []byte {
	nonce := make([]byte, s.aead.NonceSize(), s.aead.NonceSize()+len(data)+s.aead.Overhead())
	_, _ = rand.Read(nonce)
	return s.aead.Seal(nonce, nonce, data, []byte(name))
}

// open decrypts data.
func (s *Sealed) open(name string, data []byte) ([]byte, error) {
	size := s.aead.NonceSize()
	if len(data) < size {
		return nil, errors.New("stored data is damaged")
	}
	out, err := s.aead.Open(nil, data[:size], data[size:], []byte(name))
	if err != nil {
		return nil, fmt.Errorf("stored data cannot be decrypted: %w", err)
	}
	return out, nil
}

// Get returns a value.
func (s *sealedValues) Get(ctx context.Context, key string) ([]byte, error) {
	data, err := s.Values.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	return s.sealed.open(key, data)
}

// Set stores a value.
func (s *sealedValues) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return s.Values.Set(ctx, key, s.sealed.seal(key, value), ttl)
}

// Create stores a value if there is none.
func (s *sealedValues) Create(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	return s.Values.Create(ctx, key, s.sealed.seal(key, value), ttl)
}

// Create stores a new record.
func (s *sealedJournal) Create(ctx context.Context, id string, data []byte) (uint64, error) {
	return s.Journal.Create(ctx, id, s.sealed.seal(id, data))
}

// Get returns a record.
func (s *sealedJournal) Get(ctx context.Context, id string) ([]byte, uint64, error) {
	data, revision, err := s.Journal.Get(ctx, id)
	if err != nil {
		return nil, 0, err
	}
	data, err = s.sealed.open(id, data)
	return data, revision, err
}

// Update replaces a record.
func (s *sealedJournal) Update(ctx context.Context, id string, data []byte, revision uint64) (uint64, error) {
	return s.Journal.Update(ctx, id, s.sealed.seal(id, data), revision)
}

// Bury moves a record away.
func (s *sealedJournal) Bury(ctx context.Context, id string, data []byte, revision uint64) error {
	return s.Journal.Bury(ctx, id, s.sealed.seal(id, data), revision)
}

// Buried returns the records that were moved away.
func (s *sealedJournal) Buried(ctx context.Context) (map[string][]byte, error) {
	out, err := s.Journal.Buried(ctx)
	if err != nil {
		return nil, err
	}
	for id, data := range out {
		if out[id], err = s.sealed.open(id, data); err != nil {
			return nil, fmt.Errorf("%s: %w", id, err)
		}
	}
	return out, nil
}

// Revive moves a record back.
func (s *sealedJournal) Revive(ctx context.Context, id string, data []byte) error {
	return s.Journal.Revive(ctx, id, s.sealed.seal(id, data))
}
