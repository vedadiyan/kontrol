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

// Package timeout provides a filter that limits the time of a flow.
package timeout

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (

	// TimeoutFilter fails with status 504 if the filters after it take too long. The body
	// of a response can take longer.
	TimeoutFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		pipeline.FailerWrapper
		timeout time.Duration
	}
)

// New returns a filter with the given limit.
func New(id string, timeout time.Duration) *TimeoutFilter {
	filter := new(TimeoutFilter)
	filter.FilterId = id
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter
	filter.FailerWrapper.Filter = filter
	filter.timeout = timeout
	return filter
}

// do runs the rest of the flow with a limit.
func (f *TimeoutFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	limited, cancel := context.WithCancel(ctx)
	// The body of the response may still be received.
	pipeline.StateFrom(ctx).Defer(cancel)
	var expired atomic.Bool
	timer := time.AfterFunc(f.timeout, func() {
		expired.Store(true)
		cancel()
	})
	err := f.HandleNext(limited, responseNode, request.WithContext(limited))
	timer.Stop()
	if err != nil && expired.Load() {
		return f.HandleError(ctx, responseNode, request, pipeline.NewStatusError(http.StatusGatewayTimeout, "flow took longer than %s: %w", f.timeout, err))
	}
	return err
}
