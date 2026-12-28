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

// Package background contains the filter that runs a flow without making the client
// wait.
package background

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// options holds the settings.
	options struct {
		logger *slog.Logger
	}

	// Option configures a BackgroundFilter.
	Option func(*options)

	// BackgroundFilter starts another filter with a copy of the request and the latest
	// response, and continues without waiting for it. The result of the other filter
	// has no influence on the response.
	BackgroundFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		wrapped pipeline.Filter
		options options
	}
)

// WithLogger sets the logger for errors of the other filter. The default is the one
// of the slog package.
func WithLogger(logger *slog.Logger) Option {
	return func(o *options) {
		o.logger = logger
	}
}

// New returns a filter that runs wrappedFilter in the background.
func New(id string, wrappedFilter pipeline.Filter, opts ...Option) *BackgroundFilter {
	filter := new(BackgroundFilter)
	filter.FilterId = id
	filter.wrapped = wrappedFilter
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter
	filter.options.logger = slog.Default()

	for _, opt := range opts {
		opt(&filter.options)
	}

	return filter
}

// do starts the other filter and continues.
func (f *BackgroundFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	state := pipeline.StateFrom(ctx)
	detached, err := state.Detach(true)
	if err != nil {
		f.options.logger.WarnContext(ctx, "background flow runs without the body", "filter", f.Id(), "route", state.Route, "error", err)
	}
	node := responseNode.Clone()
	copied := request.Clone(context.WithoutCancel(ctx))

	run := func(limit context.Context) {
		bgCtx, cancel := context.WithCancel(pipeline.WithState(copied.Context(), detached))
		defer cancel()
		defer context.AfterFunc(limit, cancel)()
		defer pipeline.CloseAll(node)
		defer func() {
			if p := recover(); p != nil {
				f.options.logger.Error("background flow panicked", "filter", f.Id(), "route", state.Route, "panic", p)
			}
		}()
		err := f.wrapped.Do(bgCtx, node, copied)
		if err == nil && pipeline.IsSuccess(node, nil) {
			err = detached.Commit(bgCtx)
		}
		if err != nil || !pipeline.IsSuccess(node, nil) {
			detached.RollBack(bgCtx)
			detached.Settle(nil)
		} else {
			detached.Settle(pipeline.Answer(pipeline.Last(node)))
		}
		detached.Close()
		if err != nil {
			f.options.logger.Warn("background flow failed", "filter", f.Id(), "route", state.Route, "error", err)
		}
	}
	if state.Background == nil {
		go run(context.Background())
	} else if !state.Background(run) {
		f.options.logger.WarnContext(ctx, "background flow was left out, too many are running", "filter", f.Id(), "route", state.Route)
	}
	return f.HandleNext(ctx, responseNode, request)
}
