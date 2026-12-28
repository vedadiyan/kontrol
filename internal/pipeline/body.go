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

package pipeline

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"sync"
)

type (
	// Body is the body of a request. It is streamed to the first filter that sends
	// it. If other filters need it too, it has to be kept in memory.
	Body struct {
		mut      sync.Mutex
		source   io.ReadCloser
		length   int64
		limit    int64
		keep     bool
		started  bool
		buffered bool
		data     []byte
	}

	// recorder keeps what is read from the source, up to the limit.
	recorder struct {
		body *Body
		done bool
	}

	// errorReader returns an error for every read.
	errorReader struct{ err error }
)

// ErrBodyConsumed is returned if a body was already sent and not kept in memory.
var ErrBodyConsumed = errors.New("body was already sent and is not in memory")

// NewBody returns the body of a request. Its length is -1 if it is not known. If
// keep is set, up to limit bytes are kept in memory while it is sent, so that it can
// be sent again.
func NewBody(source io.ReadCloser, length int64, limit int64, keep bool) *Body {
	out := new(Body)
	out.source = source
	out.length = length
	out.limit = limit
	out.keep = keep
	if source == nil || length == 0 {
		out.buffered = true
		out.length = 0
	}
	return out
}

// Replace replaces the body.
func (b *Body) Replace(data []byte) {
	b.mut.Lock()
	defer b.mut.Unlock()
	b.buffered = true
	b.data = data
	b.length = int64(len(data))
}

// Limit lets reads fail with http.MaxBytesError after the given number of bytes. It
// returns an error if the body is known to be larger.
func (b *Body) Limit(max int64) error {
	b.mut.Lock()
	defer b.mut.Unlock()
	if b.length > max {
		return &http.MaxBytesError{Limit: max}
	}
	if !b.buffered && b.length < 0 {
		b.source = http.MaxBytesReader(nil, b.source, max)
	}
	return nil
}

// Length returns the length of the body, or -1 if it is not known.
func (b *Body) Length() int64 {
	b.mut.Lock()
	defer b.mut.Unlock()
	return b.length
}

// Buffer reads the body to memory and returns it. It returns ErrBodyTooLarge if the
// body is larger than the limit.
func (b *Body) Buffer() ([]byte, error) {
	b.mut.Lock()
	defer b.mut.Unlock()
	if b.buffered {
		return b.data, nil
	}
	if b.length > b.limit {
		return nil, ErrBodyTooLarge
	}
	if b.started && !b.keep {
		return nil, ErrBodyConsumed
	}
	rest, err := io.ReadAll(io.LimitReader(b.source, b.limit+1-int64(len(b.data))))
	b.started = true
	b.keep = b.keep && err == nil
	b.data = append(b.data, rest...)
	if err != nil {
		return nil, err
	}
	if int64(len(b.data)) > b.limit {
		b.keep = false
		return nil, ErrBodyTooLarge
	}
	b.buffered = true
	b.length = int64(len(b.data))
	return b.data, nil
}

// Reader returns a reader for the whole body. It returns ErrBodyConsumed if a part
// of it is gone.
func (b *Body) Reader() (io.ReadCloser, error) {
	b.mut.Lock()
	if b.buffered {
		defer b.mut.Unlock()
		if len(b.data) == 0 {
			return nil, nil
		}
		return io.NopCloser(bytes.NewReader(b.data)), nil
	}
	if !b.started {
		defer b.mut.Unlock()
		b.started = true
		if !b.keep || b.length > b.limit {
			b.keep = false
			return io.NopCloser(b.source), nil
		}
		return io.NopCloser(&recorder{body: b}), nil
	}
	b.mut.Unlock()

	// A part was sent before. The rest is read now, which only works if everything
	// was kept.
	data, err := b.Buffer()
	if err != nil {
		if errors.Is(err, ErrBodyTooLarge) {
			return nil, ErrBodyConsumed
		}
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// Read reads from the source and keeps the data. It is used after the reader before
// it was closed at the latest, so the lock only protects from a late read of the HTTP
// transport.
func (r *recorder) Read(p []byte) (int, error) {
	b := r.body
	b.mut.Lock()
	defer b.mut.Unlock()
	if r.done {
		return 0, io.EOF
	}
	if b.buffered {
		return 0, ErrBodyConsumed
	}
	n, err := b.source.Read(p)
	r.done = err == io.EOF
	if b.keep {
		if int64(len(b.data)+n) > b.limit {
			b.keep, b.data = false, nil
		} else {
			b.data = append(b.data, p[:n]...)
			if err == io.EOF {
				b.buffered = true
				b.length = int64(len(b.data))
			}
		}
	}
	return n, err
}

// Read returns the error.
func (r errorReader) Read([]byte) (int, error) {
	return 0, r.err
}
