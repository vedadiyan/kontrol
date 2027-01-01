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

// Package ratelimit contains the filter that limits how often a client can send
// requests.
package ratelimit

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/rule"
	"github.com/vedadiyan/kontrol/internal/store"
)

type (
	// options holds the settings.
	options struct {
		burst   int
		maxKeys int
		clock   Clock
		values  store.Values
		logger  *slog.Logger
	}

	// Clock tells the time.
	Clock interface {
		// Now returns the current time.
		Now() time.Time
	}

	// systemClock is the clock of the system.
	systemClock struct{}

	// Option configures a RateLimitFilter.
	Option func(*options)

	// RateLimitFilter fails with status 429 if a key has used up its requests. The
	// requests are refilled evenly. Every pod counts for itself.
	RateLimitFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		pipeline.FailerWrapper
		key     *rule.Template
		rate    float64
		per     time.Duration
		allowed int64
		options options

		mut     sync.Mutex
		buckets map[string]*bucket
		swept   time.Time
	}

	// bucket holds the requests that are left for a key.
	bucket struct {
		tokens float64
		last   time.Time
	}
)

// DefaultMaxKeys is the number of keys that are kept in memory.
const DefaultMaxKeys = 100_000

// storeTimeout limits the time for each access to the store.
const storeTimeout = 500 * time.Millisecond

// WithBurst sets how many requests can be sent at once. The default is the number of
// requests for the whole interval.
func WithBurst(burst int) Option {
	return func(o *options) {
		o.burst = burst
	}
}

// WithMaxKeys sets the number of keys that are kept in memory. The default is
// DefaultMaxKeys.
func WithMaxKeys(maxKeys int) Option {
	return func(o *options) {
		o.maxKeys = maxKeys
	}
}

// WithClock sets the clock. The default is the one of the system.
func WithClock(clock Clock) Option {
	return func(o *options) {
		o.clock = clock
	}
}

// Now returns the current time.
func (systemClock) Now() time.Time {
	return time.Now()
}

// WithValues counts the requests of all pods together, in fixed intervals. If the store
// is not available, every pod counts for itself again.
func WithValues(values store.Values, logger *slog.Logger) Option {
	return func(o *options) {
		o.values = values
		o.logger = logger
	}
}

// New returns a filter that allows the given number of requests per interval for
// every value of key.
func New(id string, key *rule.Template, requests int, per time.Duration, opts ...Option) *RateLimitFilter {
	filter := new(RateLimitFilter)
	filter.FilterId = id
	filter.key = key
	filter.rate = float64(requests) / per.Seconds()
	filter.per = per
	filter.allowed = int64(requests)
	filter.buckets = make(map[string]*bucket)
	filter.options.burst = requests
	filter.options.maxKeys = DefaultMaxKeys
	filter.options.clock = systemClock{}
	filter.ChainerWrapper.Filter = filter
	filter.FailerWrapper.Filter = filter

	for _, opt := range opts {
		opt(&filter.options)
	}

	return filter
}

// Do accepts or refuses a request.
func (f *RateLimitFilter) Do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	key, err := f.key.Execute(ctx, responseNode, request)
	if err != nil {
		return f.HandleError(ctx, responseNode, request, err)
	}
	if wait := f.count(ctx, key); wait > 0 {
		seconds := int(math.Ceil(wait.Seconds()))
		err := pipeline.NewStatusError(http.StatusTooManyRequests, "rate limit reached")
		err.Header = http.Header{"Retry-After": {strconv.Itoa(seconds)}}
		return f.HandleError(ctx, responseNode, request, err)
	}
	return f.HandleNext(ctx, responseNode, request)
}

// count uses one request of a key, in the store or in this process.
func (f *RateLimitFilter) count(ctx context.Context, key string) time.Duration {
	if f.options.values == nil {
		return f.take(key)
	}
	now := f.options.clock.Now()
	start := now.Truncate(f.per)
	limited, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	// The interval belongs to the key, so that all pods change to the next one at the
	// same time.
	number, err := f.options.values.Increment(limited, fmt.Sprintf("rate:%s:%d:%s", f.Id(), start.UnixMilli(), key), f.per+time.Second)
	if err != nil {
		f.options.logger.Warn("shared rate limit is not available", "filter", f.Id(), "error", err)
		return f.take(key)
	}
	if number <= f.allowed {
		return 0
	}
	return max(1, start.Add(f.per).Sub(now))
}

// take uses one request of a key. If there is none left, it returns the time until
// the next one.
func (f *RateLimitFilter) take(key string) time.Duration {
	now := f.options.clock.Now()
	burst := float64(f.options.burst)

	f.mut.Lock()
	defer f.mut.Unlock()
	current, ok := f.buckets[key]
	if !ok {
		if len(f.buckets) >= f.options.maxKeys {
			f.sweep(now)
		}
		current = &bucket{tokens: burst, last: now}
		f.buckets[key] = current
	}
	current.tokens = min(burst, current.tokens+now.Sub(current.last).Seconds()*f.rate)
	current.last = now
	if current.tokens < 1 {
		return time.Duration((1 - current.tokens) / f.rate * float64(time.Second))
	}
	current.tokens--
	return 0
}

// sweep makes room for a key. It removes the keys that have all their requests again,
// and otherwise any of them. The lock must be held.
func (f *RateLimitFilter) sweep(now time.Time) {
	full := time.Duration(float64(f.options.burst) / f.rate * float64(time.Second))
	if now.Sub(f.swept) >= full/2 {
		f.swept = now
		for key, value := range f.buckets {
			if now.Sub(value.last) >= full {
				delete(f.buckets, key)
			}
		}
	}
	for key := range f.buckets {
		if len(f.buckets) < f.options.maxKeys {
			return
		}
		delete(f.buckets, key)
	}
}
