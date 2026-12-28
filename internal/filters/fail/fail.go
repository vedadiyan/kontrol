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

// Package fail provides a filter that ends a flow with the error that led to it.
package fail

import (
	"context"
	"errors"
	"net/http"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// Fail ends a flow with the error that led to it, so that the client gets the same
	// status as without a flow for the failure.
	Fail struct {
		pipeline.FilterWrapper
		unanswered bool
	}
)

// ErrNoFailure is returned if nothing has failed.
var ErrNoFailure = errors.New("there is no failure")

// New returns a filter that ends a flow with an error.
func New() *Fail {
	out := new(Fail)
	out.FilterId = "fail"
	out.Handler(out.do)
	return out
}

// NewUnanswered returns a filter that ends a flow with an error if the client has got
// no response since the failure. Otherwise, the flow has handled the failure.
func NewUnanswered() *Fail {
	out := New()
	out.unanswered = true
	return out
}

// do returns the error.
func (f *Fail) do(ctx context.Context, responseNode pipeline.ResponseNode, _ *http.Request) error {
	if f.unanswered && !pipeline.IsUnanswered(ctx, responseNode) {
		return nil
	}
	if err := f.PreviousError(ctx); err != nil {
		return err
	}
	return ErrNoFailure
}
