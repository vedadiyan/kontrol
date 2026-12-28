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
	"sync"
	"time"
)

type (
	// Memory keeps everything in this process. It is meant for tests and for a single
	// pod whose data can be lost.
	Memory struct {
		mut      sync.Mutex
		lease    time.Duration
		values   map[string]memoryValue
		records  map[string]memoryRecord
		leases   map[string]memoryValue
		buried   map[string][]byte
		revision uint64
		swept    time.Time
	}

	// memoryValue is a value with the time at which it ends.
	memoryValue struct {
		data    []byte
		number  int64
		expires time.Time
	}

	// memoryRecord is a record of the journal.
	memoryRecord struct {
		data     []byte
		revision uint64
	}
)

// sweepInterval is the time between two searches for old values.
const sweepInterval = time.Minute

// NewMemory returns an empty store, whose leases end after the given time.
func NewMemory(lease time.Duration) *Memory {
	return &Memory{lease: lease, values: make(map[string]memoryValue), records: make(map[string]memoryRecord), leases: make(map[string]memoryValue), buried: make(map[string][]byte)}
}

// Values returns the store itself.
func (m *Memory) Values() Values {
	return (*memoryValues)(m)
}

// Journal returns the journal.
func (m *Memory) Journal() Journal {
	return (*memoryJournal)(m)
}

// Close does nothing.
func (m *Memory) Close() {}

type (
	// memoryValues implements Values.
	memoryValues Memory
	// memoryJournal implements Journal.
	memoryJournal Memory
)

// find returns a value that has not ended. The lock must be held.
func (m *memoryValues) find(key string) (memoryValue, bool) {
	now := time.Now()
	if now.Sub(m.swept) > sweepInterval {
		m.swept = now
		for key, value := range m.values {
			if now.After(value.expires) {
				delete(m.values, key)
			}
		}
	}
	out, ok := m.values[key]
	return out, ok && now.Before(out.expires)
}

// Get returns a value.
func (m *memoryValues) Get(_ context.Context, key string) ([]byte, error) {
	m.mut.Lock()
	defer m.mut.Unlock()
	value, ok := m.find(key)
	if !ok {
		return nil, ErrNotFound
	}
	return value.data, nil
}

// Set stores a value.
func (m *memoryValues) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	m.mut.Lock()
	defer m.mut.Unlock()
	m.values[key] = memoryValue{data: value, expires: time.Now().Add(ttl)}
	return nil
}

// Create stores a value if there is none.
func (m *memoryValues) Create(_ context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	m.mut.Lock()
	defer m.mut.Unlock()
	if _, ok := m.find(key); ok {
		return false, nil
	}
	m.values[key] = memoryValue{data: value, expires: time.Now().Add(ttl)}
	return true, nil
}

// Delete removes a value.
func (m *memoryValues) Delete(_ context.Context, key string) error {
	m.mut.Lock()
	defer m.mut.Unlock()
	delete(m.values, key)
	return nil
}

// Increment adds one to a number.
func (m *memoryValues) Increment(_ context.Context, key string, ttl time.Duration) (int64, error) {
	m.mut.Lock()
	defer m.mut.Unlock()
	value, ok := m.find(key)
	if !ok {
		value = memoryValue{expires: time.Now().Add(ttl)}
	}
	value.number++
	m.values[key] = value
	return value.number, nil
}

// put stores a record with a new revision. The lock must be held.
func (m *memoryJournal) put(id string, data []byte) uint64 {
	m.revision++
	m.records[id] = memoryRecord{data: data, revision: m.revision}
	return m.revision
}

// check returns an error if a revision is not the latest one. The lock must be held.
func (m *memoryJournal) check(id string, revision uint64) error {
	record, ok := m.records[id]
	switch {
	case !ok:
		{
			return ErrNotFound
		}
	case record.revision != revision:
		{
			return ErrConflict
		}
	default:
		{
			return nil
		}
	}
}

// Create stores a new record.
func (m *memoryJournal) Create(_ context.Context, id string, data []byte) (uint64, error) {
	m.mut.Lock()
	defer m.mut.Unlock()
	if _, ok := m.records[id]; ok {
		return 0, ErrConflict
	}
	return m.put(id, data), nil
}

// Get returns a record.
func (m *memoryJournal) Get(_ context.Context, id string) ([]byte, uint64, error) {
	m.mut.Lock()
	defer m.mut.Unlock()
	record, ok := m.records[id]
	if !ok {
		return nil, 0, ErrNotFound
	}
	return record.data, record.revision, nil
}

// Update replaces a record.
func (m *memoryJournal) Update(_ context.Context, id string, data []byte, revision uint64) (uint64, error) {
	m.mut.Lock()
	defer m.mut.Unlock()
	if err := m.check(id, revision); err != nil {
		return 0, err
	}
	return m.put(id, data), nil
}

// Remove removes a record.
func (m *memoryJournal) Remove(_ context.Context, id string, revision uint64) error {
	m.mut.Lock()
	defer m.mut.Unlock()
	if err := m.check(id, revision); err != nil {
		return err
	}
	delete(m.records, id)
	return nil
}

// leased returns whether somebody works on a record. The lock must be held.
func (m *memoryJournal) leased(id string) bool {
	lease, ok := m.leases[id]
	return ok && time.Now().Before(lease.expires)
}

// Unleased returns the records without a lease.
func (m *memoryJournal) Unleased(context.Context) ([]string, error) {
	m.mut.Lock()
	defer m.mut.Unlock()
	var out []string
	for id := range m.records {
		if !m.leased(id) {
			out = append(out, id)
		}
	}
	return out, nil
}

// Acquire creates a lease.
func (m *memoryJournal) Acquire(_ context.Context, id string, owner string) (bool, error) {
	m.mut.Lock()
	defer m.mut.Unlock()
	if m.leased(id) {
		return false, nil
	}
	m.leases[id] = memoryValue{data: []byte(owner), expires: time.Now().Add(m.lease)}
	return true, nil
}

// Renew extends a lease.
func (m *memoryJournal) Renew(_ context.Context, id string, owner string) error {
	m.mut.Lock()
	defer m.mut.Unlock()
	if !m.leased(id) || string(m.leases[id].data) != owner {
		return ErrConflict
	}
	m.leases[id] = memoryValue{data: []byte(owner), expires: time.Now().Add(m.lease)}
	return nil
}

// Release ends a lease.
func (m *memoryJournal) Release(_ context.Context, id string, owner string) error {
	m.mut.Lock()
	defer m.mut.Unlock()
	if string(m.leases[id].data) == owner {
		delete(m.leases, id)
	}
	return nil
}

// Bury moves a record away.
func (m *memoryJournal) Bury(_ context.Context, id string, data []byte, revision uint64) error {
	m.mut.Lock()
	defer m.mut.Unlock()
	if err := m.check(id, revision); err != nil {
		return err
	}
	delete(m.records, id)
	m.buried[id] = data
	return nil
}

// Buried returns the records that were moved away.
func (m *memoryJournal) Buried(context.Context) (map[string][]byte, error) {
	m.mut.Lock()
	defer m.mut.Unlock()
	out := make(map[string][]byte, len(m.buried))
	for id, data := range m.buried {
		out[id] = data
	}
	return out, nil
}

// Revive moves a record back.
func (m *memoryJournal) Revive(_ context.Context, id string, data []byte) error {
	m.mut.Lock()
	defer m.mut.Unlock()
	if _, ok := m.buried[id]; !ok {
		return ErrNotFound
	}
	delete(m.buried, id)
	m.put(id, data)
	return nil
}
