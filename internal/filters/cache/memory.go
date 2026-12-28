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

package cache

import (
	"container/list"
	"sync"
	"time"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// Memory is a cache in the memory of this process. If it is full, it removes the
	// responses that were not used for the longest time.
	Memory struct {
		mut      sync.Mutex
		maxBytes int64
		bytes    int64
		entries  map[string]*list.Element
		order    *list.List
	}

	// entry is a stored response.
	entry struct {
		key      string
		response *pipeline.Response
		size     int64
		expires  time.Time
	}
)

// NewMemory returns a cache for responses of maxBytes in total.
func NewMemory(maxBytes int64) *Memory {
	out := new(Memory)
	out.maxBytes = maxBytes
	out.entries = make(map[string]*list.Element)
	out.order = list.New()
	return out
}

// Get returns a response, or ErrNotFound.
func (m *Memory) Get(key string) (*pipeline.Response, error) {
	m.mut.Lock()
	defer m.mut.Unlock()
	element, ok := m.entries[key]
	if !ok {
		return nil, ErrNotFound
	}
	found := element.Value.(*entry)
	if time.Now().After(found.expires) {
		m.remove(element)
		return nil, ErrNotFound
	}
	m.order.MoveToFront(element)
	return found.response, nil
}

// Set stores a response. It does nothing if the response is larger than the cache.
func (m *Memory) Set(key string, value *pipeline.Response, ttl time.Duration) error {
	size := int64(len(key)+len(value.Body)) + 256
	for name, values := range value.Header {
		size += int64(len(name))
		for _, value := range values {
			size += int64(len(value))
		}
	}

	m.mut.Lock()
	defer m.mut.Unlock()
	if element, ok := m.entries[key]; ok {
		m.remove(element)
	}
	if size > m.maxBytes {
		return nil
	}
	for m.bytes+size > m.maxBytes {
		m.remove(m.order.Back())
	}
	m.entries[key] = m.order.PushFront(&entry{key: key, response: value, size: size, expires: time.Now().Add(ttl)})
	m.bytes += size
	return nil
}

// remove removes an entry. The lock must be held.
func (m *Memory) remove(element *list.Element) {
	removed := m.order.Remove(element).(*entry)
	delete(m.entries, removed.key)
	m.bytes -= removed.size
}
