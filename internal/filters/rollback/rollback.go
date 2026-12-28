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

// Package rollback provides a filter that undoes what services have done.
package rollback

import (
	"context"
	"net/http"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// RollbackFilter starts all rollbacks of a request and continues. This also happens
	// at the end of a request that has failed, so the filter is only needed if the
	// client gets a success although something was undone.
	RollbackFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
	}
)

// New returns a filter that starts the rollbacks.
func New(id string) *RollbackFilter {
	filter := new(RollbackFilter)
	filter.FilterId = id
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter
	return filter
}

// do starts the rollbacks.
func (f *RollbackFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	pipeline.StateFrom(ctx).RollBack(ctx)
	return f.HandleNext(ctx, responseNode, request)
}
