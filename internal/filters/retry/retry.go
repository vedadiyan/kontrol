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

// Package retry contains the filter that runs a failed filter again.
package retry

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"time"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// options holds the settings.
	options struct {
		maxInterval time.Duration
		methods     []string
	}

	// Option configures a RetryFilter.
	Option func(*options)

	// RetryFilter runs the filter that failed again, after a pause. It fails if that is
	// not possible or did not help.
	RetryFilter struct {
		pipeline.FilterWrapper
		pipeline.FailerWrapper
		interval time.Duration
		max      int
		options  options
	}
)

// DefaultMethods are the methods that can be repeated without a different result.
var DefaultMethods = []string{http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPut, http.MethodDelete, http.MethodTrace}

// WithBackoff doubles the pause after every attempt, up to maxInterval.
func WithBackoff(maxInterval time.Duration) Option {
	return func(o *options) {
		o.maxInterval = maxInterval
	}
}

// WithMethods sets the methods of requests that are repeated. The default is
// DefaultMethods. Without any, all requests are repeated.
func WithMethods(methods ...string) Option {
	return func(o *options) {
		o.methods = methods
	}
}

// New returns a filter that runs a failed filter again, at most max times.
func New(id string, interval time.Duration, max int, opts ...Option) *RetryFilter {
	filter := new(RetryFilter)
	filter.FilterId = id
	filter.interval = interval
	filter.max = max
	filter.options.methods = DefaultMethods
	filter.Handler(filter.do)
	filter.FailerWrapper.Filter = filter

	for _, opt := range opts {
		opt(&filter.options)
	}

	return filter
}

// do waits and runs the failed filter again.
func (f *RetryFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	previous, cause := f.PreviousFilter(ctx), f.PreviousError(ctx)
	if previous == nil {
		return f.HandleError(ctx, responseNode, request, fmt.Errorf("there is no failed filter"))
	}
	if f.options.methods != nil && !slices.Contains(f.options.methods, request.Method) {
		return f.HandleError(ctx, responseNode, request, fmt.Errorf("%s requests are not repeated: %w", request.Method, cause))
	}
	ctx, n := increment(ctx, f)
	if n > f.max {
		return f.HandleError(ctx, responseNode, request, fmt.Errorf("failed after %d retries: %w", f.max, cause))
	}

	timer := time.NewTimer(f.pause(n))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		{
			return f.HandleError(ctx, responseNode, request, ctx.Err())
		}
	}

	responseNode.Current().Close()
	ctx = context.WithValue(ctx, pipeline.CONTEXT_ERR, nil)
	return previous.Do(ctx, responseNode, request)
}

// pause returns the time before attempt n. With a backoff, it is up to half as long
// again, so that many clients do not try again at the same moment.
func (f *RetryFilter) pause(n int) time.Duration {
	if f.options.maxInterval == 0 || f.interval <= 0 {
		return f.interval
	}
	out := f.interval
	for ; n > 1 && out < f.options.maxInterval; n-- {
		out *= 2
	}
	out = min(out, f.options.maxInterval)
	return out + rand.N(out/2+1)
}

// increment counts the attempts of a filter in the context.
func increment(ctx context.Context, f *RetryFilter) (context.Context, int) {
	n, _ := ctx.Value(f).(int)
	n++
	return context.WithValue(ctx, f, n), n
}
