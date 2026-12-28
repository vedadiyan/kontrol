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

// Package bodylimit provides a filter for the size of bodies.
package bodylimit

import (
	"context"
	"net/http"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (

	// BodyLimitFilter fails with status 413 if the body of a request is too large.
	BodyLimitFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		pipeline.FailerWrapper
		max int64
	}
)

// New returns a filter that allows max bytes.
func New(id string, max int64) *BodyLimitFilter {
	filter := new(BodyLimitFilter)
	filter.FilterId = id
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter
	filter.FailerWrapper.Filter = filter
	filter.max = max
	return filter
}

// do checks the length. If it is not known, reading the body fails later.
func (f *BodyLimitFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	if err := pipeline.StateFrom(ctx).Body.Limit(f.max); err != nil {
		return f.HandleError(ctx, responseNode, request, err)
	}
	return f.HandleNext(ctx, responseNode, request)
}
