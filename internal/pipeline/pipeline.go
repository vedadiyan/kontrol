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

// Package pipeline connects filters to a flow. Every filter decides what happens
// next: it continues with the filter for success or with the one for failure. The
// responses that are received on the way are kept in a chain.
package pipeline

import (
	"context"
	"net/http"
)

type (
	// ContextKey is the type of the keys that this package adds to a context.
	ContextKey string

	// Chainer is a filter that can be followed by another one.
	Chainer interface {
		// Next returns the filter for success, or nil.
		Next() Filter
	}

	// Failer is a filter that can fail.
	Failer interface {
		// Fail returns the filter for failure, or nil.
		Fail() Filter
	}

	// Filter is a step of a flow. It runs the rest of the flow itself, so its result
	// is the result of the whole flow after it.
	Filter interface {
		// Do handles a request. An error means that something failed and no filter was
		// there to handle it.
		Do(context.Context, ResponseNode, *http.Request) error
		// Id returns the name of the filter in logs.
		Id() string
	}

	// FilterWrapper is embedded in filters. It implements Filter with the function
	// given to Handler.
	FilterWrapper struct {
		// FilterId is the name of the filter.
		FilterId string
		do       func(context.Context, ResponseNode, *http.Request) error
	}

	// ChainerWrapper is embedded in filters that can be followed by another one.
	ChainerWrapper struct {
		// Filter is the filter in which the wrapper is embedded.
		Filter Filter
		onNext Filter
	}

	// FailerWrapper is embedded in filters that can fail.
	FailerWrapper struct {
		// Filter is the filter in which the wrapper is embedded.
		Filter Filter
		onFail Filter
	}
)

const (
	// CONTEXT_ERR is the key of the error that led to the current filter.
	CONTEXT_ERR ContextKey = "error"
	// CONTEXT_PREV is the key of the filter that failed.
	CONTEXT_PREV ContextKey = "previous"
	// CONTEXT_NODE is the key of the latest response at the time of the failure.
	CONTEXT_NODE ContextKey = "node"
	// CONTEXT_STATE is the key of the State of a request.
	CONTEXT_STATE ContextKey = "state"
)

// Id returns the name of the filter.
func (f *FilterWrapper) Id() string {
	return f.FilterId
}

// Handler sets the function that handles requests.
func (f *FilterWrapper) Handler(fn func(context.Context, ResponseNode, *http.Request) error) {
	f.do = fn
}

// Do handles a request.
func (f *FilterWrapper) Do(ctx context.Context, rs ResponseNode, rq *http.Request) error {
	return f.do(ctx, rs, rq)
}

// PreviousFilter returns the filter that failed, or nil.
func (f *FilterWrapper) PreviousFilter(ctx context.Context) Filter {
	filter, _ := ctx.Value(CONTEXT_PREV).(Filter)
	return filter
}

// PreviousError returns the error that led to this filter, or nil.
func (f *FilterWrapper) PreviousError(ctx context.Context) error {
	return PreviousError(ctx)
}

// PreviousError returns the error that led to the current filter, or nil.
func PreviousError(ctx context.Context) error {
	err, _ := ctx.Value(CONTEXT_ERR).(error)
	return err
}

// FailureAt returns the error that led to the current filter if there was no
// response since then. Otherwise, it returns nil.
func FailureAt(ctx context.Context, responseNode ResponseNode) error {
	if node, ok := ctx.Value(CONTEXT_NODE).(ResponseNode); !ok || node != responseNode {
		return nil
	}
	return PreviousError(ctx)
}

// IsUnanswered returns whether the client has got no response since the failure that
// led to the current filter.
func IsUnanswered(ctx context.Context, responseNode ResponseNode) bool {
	failed, _ := ctx.Value(CONTEXT_NODE).(ResponseNode)
	for node := responseNode; node != nil && node != failed; node = node.Prev() {
		if current := node.Current(); !current.Internal && current.StatusCode != 0 {
			return false
		}
	}
	return true
}

// OnFail sets the filter for failure. It returns the filter itself.
func (f *FailerWrapper) OnFail(l Filter) Filter {
	f.onFail = l
	return f.Filter
}

// Fail returns the filter for failure, or nil.
func (f *FailerWrapper) Fail() Filter {
	return f.onFail
}

// HandleError continues with the filter for failure. Without one, it returns err,
// and the request is refused.
func (f *FailerWrapper) HandleError(ctx context.Context, responseNode ResponseNode, request *http.Request, err error) error {
	StateFrom(ctx).AddFailure(f.Filter.Id(), err)
	if f.onFail == nil {
		return err
	}
	ctx = context.WithValue(ctx, CONTEXT_ERR, err)
	ctx = context.WithValue(ctx, CONTEXT_PREV, f.Filter)
	ctx = context.WithValue(ctx, CONTEXT_NODE, responseNode)
	return f.onFail.Do(ctx, responseNode, request)
}

// OnNext sets the filter for success. It returns the filter itself.
func (f *ChainerWrapper) OnNext(l Filter) Filter {
	f.onNext = l
	return f.Filter
}

// Next returns the filter for success, or nil.
func (f *ChainerWrapper) Next() Filter {
	return f.onNext
}

// HandleNext continues with the filter for success. Without one, the flow is
// complete.
func (f *ChainerWrapper) HandleNext(ctx context.Context, responseNode ResponseNode, request *http.Request) error {
	if f.onNext == nil {
		return nil
	}
	return f.onNext.Do(ctx, responseNode, request)
}
