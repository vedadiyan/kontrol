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

// Package idempotency provides a filter that handles repeated requests only once.
package idempotency

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/rule"
	"github.com/vedadiyan/kontrol/internal/store"
)

type (
	// Options describes how keys are used.
	Options struct {
		// Header is the header with the key.
		Header string
		// Scope separates the keys of users.
		Scope *rule.Template
		// Required refuses requests without a key.
		Required bool
		// TTL is the time for which a response is kept.
		TTL time.Duration
		// Lock is the time after which a request that was never finished is forgotten.
		Lock time.Duration
		// Logger is used for errors of the store.
		Logger *slog.Logger
	}

	// entry is what is stored for a key.
	entry struct {
		Fingerprint string      `json:"fingerprint"`
		Status      int         `json:"status,omitempty"`
		Header      http.Header `json:"header,omitempty"`
		Body        []byte      `json:"body,omitempty"`
	}

	// IdempotencyFilter makes sure that a request with a key is only handled once. If the
	// client sends it again, it gets the first response.
	IdempotencyFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		pipeline.FailerWrapper
		values  store.Values
		options *Options
	}
)

const (
	// maxKeyBytes is the longest key.
	maxKeyBytes = 255
	// storeTimeout limits the time for storing a response.
	storeTimeout = 3 * time.Second
)

// New returns a filter that keeps responses in values.
func New(id string, values store.Values, options *Options) *IdempotencyFilter {
	filter := new(IdempotencyFilter)
	filter.FilterId = id
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter
	filter.FailerWrapper.Filter = filter
	filter.values = values
	filter.options = options
	return filter
}

// do looks for an earlier request with the same key.
func (f *IdempotencyFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	header := request.Header.Values(f.options.Header)
	if len(header) == 0 && !f.options.Required {
		return f.HandleNext(ctx, responseNode, request)
	}
	if len(header) != 1 || header[0] == "" || len(header[0]) > maxKeyBytes {
		return f.HandleError(ctx, responseNode, request, pipeline.NewStatusError(http.StatusBadRequest, "%s is missing or not valid", f.options.Header))
	}
	state := pipeline.StateFrom(ctx)
	scope, err := f.options.Scope.Execute(ctx, responseNode, request)
	if err != nil {
		return f.HandleError(ctx, responseNode, request, err)
	}
	body, err := state.Body.Buffer()
	if err != nil {
		return f.HandleError(ctx, responseNode, request, err)
	}
	key := "idempotency:" + hash(state.Route, scope, header[0])
	fingerprint := hash(request.Method, request.URL.RequestURI(), string(body))

	first, err := json.Marshal(entry{Fingerprint: fingerprint})
	if err != nil {
		return err
	}
	created, err := f.values.Create(ctx, key, first, f.options.Lock)
	if err != nil {
		return f.HandleError(ctx, responseNode, request, pipeline.NewStatusError(http.StatusServiceUnavailable, "store: %w", err))
	}
	if !created {
		return f.replay(ctx, key, fingerprint, responseNode, request)
	}
	state.Finally(func(response *pipeline.Response) { f.finish(ctx, key, fingerprint, response) })
	return f.HandleNext(ctx, responseNode, request)
}

// replay returns the response to an earlier request.
func (f *IdempotencyFilter) replay(ctx context.Context, key string, fingerprint string, responseNode pipeline.ResponseNode, request *http.Request) error {
	data, err := f.values.Get(ctx, key)
	var found entry
	if err == nil {
		err = json.Unmarshal(data, &found)
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return f.HandleError(ctx, responseNode, request, pipeline.NewStatusError(http.StatusServiceUnavailable, "store: %w", err))
	}
	if err == nil && found.Fingerprint != fingerprint {
		return f.HandleError(ctx, responseNode, request, pipeline.NewStatusError(http.StatusUnprocessableEntity, "%s was used for another request", f.options.Header))
	}
	if found.Status == 0 {
		failure := pipeline.NewStatusError(http.StatusConflict, "the first request is not finished")
		failure.Header = http.Header{"Retry-After": {"1"}}
		return f.HandleError(ctx, responseNode, request, failure)
	}
	if found.Header == nil {
		found.Header = make(http.Header)
	}
	found.Header.Set("Idempotent-Replayed", "true")
	responseNode.Set(&pipeline.Response{StatusCode: found.Status, Header: found.Header, Body: found.Body, ContentLength: int64(len(found.Body))})
	return nil
}

// finish stores the response. After a failure, it removes the key, so that the client
// can try again.
func (f *IdempotencyFilter) finish(ctx context.Context, key string, fingerprint string, response *pipeline.Response) {
	limit := pipeline.StateFrom(ctx).BufferLimit
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	if response == nil || response.StatusCode >= http.StatusInternalServerError || response.StatusCode == http.StatusSwitchingProtocols {
		_ = f.values.Delete(ctx, key)
		return
	}
	out := entry{Fingerprint: fingerprint, Status: response.StatusCode, Header: response.Header}
	body, err := response.Buffer(limit)
	if err == nil {
		out.Body = body
	} else {
		// The request must not be handled again only because its response is large.
		out.Header = http.Header{"Idempotent-Body": {"omitted"}}
	}
	data, err := json.Marshal(out)
	if err == nil {
		err = f.values.Set(ctx, key, data, f.options.TTL)
	}
	if err != nil {
		f.options.Logger.Warn("response for repeated requests was not stored", "filter", f.Id(), "error", err)
	}
}

// hash returns a short name for several texts.
func hash(texts ...string) string {
	out := sha256.New()
	for _, text := range texts {
		fmt.Fprintf(out, "%d:%s", len(text), text)
	}
	return hex.EncodeToString(out.Sum(nil))
}
