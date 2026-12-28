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

// Package inspector contains the filter that checks a rule.
package inspector

import (
	"context"
	"net/http"

	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/rule"
)

type (
	// options holds the settings.
	options struct {
		status int
	}

	// Option configures an InspectorFilter.
	Option func(*options)

	// InspectorFilter continues if its rule is true. It fails if the rule is false or
	// cannot be evaluated.
	InspectorFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		pipeline.FailerWrapper
		rule    *rule.Rule
		options options
	}
)

// WithStatus sets the status for clients if the failure is not handled. The default
// is 403.
func WithStatus(status int) Option {
	return func(o *options) {
		o.status = status
	}
}

// New returns a filter that checks an expression. It returns an error if the
// expression is invalid.
func New(id string, query string, opts ...Option) (*InspectorFilter, error) {
	compiled, err := rule.Compile(query)
	if err != nil {
		return nil, err
	}
	filter := new(InspectorFilter)
	filter.FilterId = id
	filter.rule = compiled
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter
	filter.FailerWrapper.Filter = filter
	filter.options.status = http.StatusForbidden

	for _, opt := range opts {
		opt(&filter.options)
	}

	return filter, nil
}

// do evaluates the rule.
func (f *InspectorFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	ok, err := f.rule.Bool(ctx, responseNode, request)
	if err != nil {
		status := f.options.status
		if bodyStatus, _ := pipeline.StatusOf(err); bodyStatus == http.StatusRequestEntityTooLarge {
			status = bodyStatus
		}
		return f.HandleError(ctx, responseNode, request, pipeline.NewStatusError(status, "%w", err))
	}
	if !ok {
		return f.HandleError(ctx, responseNode, request, pipeline.NewStatusError(f.options.status, "inspection did not meet expectation: %s", f.rule))
	}
	return f.HandleNext(ctx, responseNode, request)
}
