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

// Package cache contains the filters that read responses from a cache and store them.
package cache

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/vedadiyan/kontrol/internal/filters/service"
	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/protobuf"
	"github.com/vedadiyan/kontrol/internal/rule"
)

type (
	// CacheType selects what a CacheFilter does.
	CacheType int

	// Cache stores responses. It must be safe for concurrent use.
	Cache interface {
		// Get returns a response, or ErrNotFound. The caller must not change its body.
		Get(key string) (*pipeline.Response, error)
		// Set stores a response for the given time.
		Set(key string, value *pipeline.Response, ttl time.Duration) error
	}

	// Option configures a CacheFilter.
	Option func(*options)

	// options holds the settings.
	options struct {
		ttl time.Duration
	}

	// CacheFilter reads or stores a response. CACHE_GET fails if there is none.
	CacheFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		pipeline.FailerWrapper
		cacheType CacheType
		key       *rule.Template
		cache     Cache
		options   options
	}
)

const (
	// CACHE_GET reads a response from the cache and adds it to the chain.
	CACHE_GET CacheType = iota
	// CACHE_SET stores the latest response.
	CACHE_SET

	// DefaultTTL is the time for which responses are stored.
	DefaultTTL = time.Minute
)

// ErrNotFound is returned if a cache has no response for a key.
var ErrNotFound = errors.New("not in the cache")

// WithTTL sets the time for which responses are stored. The default is DefaultTTL.
func WithTTL(ttl time.Duration) Option {
	return func(o *options) {
		o.ttl = ttl
	}
}

// New returns a filter that reads or stores responses under the text of key.
func New(id string, cacheType CacheType, key *rule.Template, cache Cache, opts ...Option) *CacheFilter {
	filter := new(CacheFilter)
	filter.FilterId = id
	filter.key = key
	filter.cache = cache
	filter.options.ttl = DefaultTTL
	if cacheType != CACHE_GET && cacheType != CACHE_SET {
		panic("unexpected cache type value")
	}
	filter.cacheType = cacheType
	filter.ChainerWrapper.Filter = filter
	filter.FailerWrapper.Filter = filter

	for _, opt := range opts {
		opt(&filter.options)
	}

	return filter
}

// Do reads or stores a response.
func (f *CacheFilter) Do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	if f.cacheType == CACHE_GET {
		return f.get(ctx, responseNode, request)
	}
	return f.set(ctx, responseNode, request)
}

// get adds a stored response to the chain.
func (f *CacheFilter) get(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	key, err := f.key.Execute(ctx, responseNode, request)
	if err != nil {
		return f.HandleError(ctx, responseNode, request, err)
	}
	value, err := f.cache.Get(key + formatSuffix(request))
	if err != nil {
		return f.HandleError(ctx, responseNode, request, err)
	}
	return f.HandleNext(ctx, responseNode.Set(value.Clone()), request)
}

// set stores the latest response. One that cannot be stored is left out.
func (f *CacheFilter) set(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	current := pipeline.Answer(responseNode)
	if !isStorable(current) {
		return f.HandleNext(ctx, responseNode, request)
	}
	key, err := f.key.Execute(ctx, responseNode, request)
	if err != nil {
		return f.HandleError(ctx, responseNode, request, err)
	}
	if _, err := current.Buffer(pipeline.StateFrom(ctx).BufferLimit); err != nil {
		if errors.Is(err, pipeline.ErrBodyTooLarge) {
			return f.HandleNext(ctx, responseNode, request)
		}
		return f.HandleError(ctx, responseNode, request, err)
	}
	if err := f.cache.Set(key+formatSuffix(request), current.Clone(), f.options.ttl); err != nil {
		return f.HandleError(ctx, responseNode, request, err)
	}
	return f.HandleNext(ctx, responseNode, request)
}

// formatSuffix separates the responses for clients that get protobuf from the ones in
// JSON, because both can have the same key.
func formatSuffix(request *http.Request) string {
	if format := service.Format(request.Header); protobuf.IsProtobuf(format) {
		return "\x00" + format
	}
	return ""
}

// isStorable returns whether other clients may get the response too.
func isStorable(response *pipeline.Response) bool {
	if response.StatusCode == 0 || response.StatusCode == http.StatusSwitchingProtocols || response.StatusCode == http.StatusPartialContent {
		return false
	}
	if len(response.Header["Set-Cookie"]) != 0 {
		return false
	}
	control := strings.ToLower(strings.Join(response.Header["Cache-Control"], ","))
	return !strings.Contains(control, "no-store") && !strings.Contains(control, "private")
}
