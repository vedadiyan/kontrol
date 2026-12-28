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

// Package term contains the filter that ends a flow.
package term

import (
	"context"
	"net/http"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// Term ends a flow. The client gets the latest response.
	Term struct {
		pipeline.FilterWrapper
	}
)

// New returns a filter that ends a flow.
func New() *Term {
	out := new(Term)
	out.FilterId = "term"
	out.Handler(out.do)
	return out
}

// do ends the flow.
func (h *Term) do(ctx context.Context, rs pipeline.ResponseNode, rq *http.Request) error {
	return nil
}
