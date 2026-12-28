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

// Package vars provides a filter that sets variables.
package vars

import (
	"context"
	"fmt"
	"net/http"

	"github.com/vedadiyan/exql/lang"

	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/rule"
)

type (
	// VarsFilter sets variables, which rules can use as vars.name. It fails if one has
	// no value.
	VarsFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		pipeline.FailerWrapper
		values map[string]*rule.Value
	}
)

// New returns a filter that sets variables.
func New(id string, values map[string]*rule.Value) *VarsFilter {
	filter := new(VarsFilter)
	filter.FilterId = id
	filter.values = values
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter
	filter.FailerWrapper.Filter = filter
	return filter
}

// do sets the variables.
func (f *VarsFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	out := make(lang.MapValue, len(f.values))
	for name, value := range f.values {
		result, err := value.Evaluate(ctx, responseNode, request)
		if err == nil && result == nil {
			err = fmt.Errorf("variable %s has no value", name)
		}
		if err != nil {
			return f.HandleError(ctx, responseNode, request, err)
		}
		out[name] = result
	}
	pipeline.StateFrom(ctx).SetVars(out)
	return f.HandleNext(ctx, responseNode, request)
}
