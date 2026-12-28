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

// Package concurrency provides a filter that limits the requests at the same time.
package concurrency

import (
	"context"
	"net/http"
	"time"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (

	// ConcurrencyFilter fails with status 503 if too many requests are after it at the same
	// time. A request can wait for a while.
	ConcurrencyFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		pipeline.FailerWrapper
		slots chan struct{}
		wait  time.Duration
	}
)

// New returns a filter that allows max requests, and lets others wait for the given
// time.
func New(id string, max int, wait time.Duration) *ConcurrencyFilter {
	filter := new(ConcurrencyFilter)
	filter.FilterId = id
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter
	filter.FailerWrapper.Filter = filter
	filter.slots = make(chan struct{}, max)
	filter.wait = wait
	return filter
}

// do waits for a place, which is free again after the response was sent.
func (f *ConcurrencyFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	if !f.acquire(ctx) {
		err := pipeline.NewStatusError(http.StatusServiceUnavailable, "too many requests at the same time")
		err.Header = http.Header{"Retry-After": {"1"}}
		return f.HandleError(ctx, responseNode, request, err)
	}
	pipeline.StateFrom(ctx).Defer(func() { <-f.slots })
	return f.HandleNext(ctx, responseNode, request)
}

// acquire returns whether there was a place in time.
func (f *ConcurrencyFilter) acquire(ctx context.Context) bool {
	select {
	case f.slots <- struct{}{}:
		{
			return true
		}
	default:
	}
	if f.wait <= 0 {
		return false
	}
	timer := time.NewTimer(f.wait)
	defer timer.Stop()
	select {
	case f.slots <- struct{}{}:
		{
			return true
		}
	case <-timer.C:
		{
			return false
		}
	case <-ctx.Done():
		{
			return false
		}
	}
}
