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

// Package compress provides a filter that compresses responses.
package compress

import (
	"context"
	"net/http"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (

	// CompressFilter allows the response to be compressed with gzip if the client accepts
	// that.
	CompressFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
	}
)

// New returns a filter that compresses responses.
func New(id string) *CompressFilter {
	filter := new(CompressFilter)
	filter.FilterId = id
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter

	return filter
}

// do only sets a mark, because the response is compressed while it is sent.
func (f *CompressFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	pipeline.StateFrom(ctx).Compress = true
	return f.HandleNext(ctx, responseNode, request)
}
