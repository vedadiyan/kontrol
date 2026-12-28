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

// Package condition provides a filter that only runs another one if a rule is true.
package condition

import (
	"context"
	"net/http"

	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/rule"
)

type (
	// ConditionFilter continues with one of two filters. If the rule cannot be
	// evaluated, the flow fails.
	ConditionFilter struct {
		pipeline.FilterWrapper
		rule      *rule.Rule
		then      pipeline.Filter
		otherwise pipeline.Filter
	}
)

// New returns a filter that continues with then if the rule is true. Otherwise, it
// continues with otherwise, which can be nil.
func New(id string, rule *rule.Rule, then pipeline.Filter, otherwise pipeline.Filter) *ConditionFilter {
	filter := new(ConditionFilter)
	filter.FilterId = id
	filter.rule = rule
	filter.then = then
	filter.otherwise = otherwise
	filter.Handler(filter.do)
	return filter
}

// do evaluates the rule.
func (f *ConditionFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	ok, err := f.rule.Bool(ctx, responseNode, request)
	switch {
	case err != nil:
		{
			pipeline.StateFrom(ctx).AddFailure(f.Id(), err)
			return err
		}
	case ok:
		{
			return f.then.Do(ctx, responseNode, request)
		}
	case f.otherwise == nil:
		{
			return nil
		}
	default:
		{
			return f.otherwise.Do(ctx, responseNode, request)
		}
	}
}
