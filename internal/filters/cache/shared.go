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
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/store"
)

type (
	// Shared is a cache that all pods use. If the store is not available, it behaves
	// like an empty cache.
	Shared struct {
		values store.Values
		logger *slog.Logger
	}

	// sharedResponse is a response in the store.
	sharedResponse struct {
		Status  int         `json:"status"`
		Header  http.Header `json:"header,omitempty"`
		Trailer http.Header `json:"trailer,omitempty"`
		Body    []byte      `json:"body,omitempty"`
	}
)

// sharedTimeout limits the time for each access, because the service itself could
// otherwise be faster.
const sharedTimeout = time.Second

// NewShared returns a cache that keeps responses in values.
func NewShared(values store.Values, logger *slog.Logger) *Shared {
	return &Shared{values: values, logger: logger}
}

// Get returns a response, or ErrNotFound.
func (s *Shared) Get(key string) (*pipeline.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), sharedTimeout)
	defer cancel()
	data, err := s.values.Get(ctx, "cache:"+key)
	var in sharedResponse
	if err == nil {
		err = json.Unmarshal(data, &in)
	}
	if err != nil {
		if err != store.ErrNotFound {
			s.logger.Warn("shared cache cannot be read", "error", err)
		}
		return nil, ErrNotFound
	}
	if in.Header == nil {
		in.Header = make(http.Header)
	}
	return &pipeline.Response{StatusCode: in.Status, Header: in.Header, Trailer: in.Trailer, Body: in.Body, ContentLength: int64(len(in.Body))}, nil
}

// Set stores a response.
func (s *Shared) Set(key string, value *pipeline.Response, ttl time.Duration) error {
	data, err := json.Marshal(sharedResponse{Status: value.StatusCode, Header: value.Header, Trailer: value.Trailer, Body: value.Body})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), sharedTimeout)
	defer cancel()
	if err := s.values.Set(ctx, "cache:"+key, data, ttl); err != nil {
		s.logger.Warn("shared cache cannot be written", "error", err)
	}
	return nil
}
