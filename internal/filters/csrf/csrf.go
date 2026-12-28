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

// Package csrf provides a filter against forged requests from other websites.
package csrf

import (
	"context"
	"net/http"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (

	// CSRFFilter fails with status 403 if a website sends a request that changes something
	// to another website without the knowledge of the user. It uses the headers that
	// browsers add, so it needs no tokens.
	CSRFFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		pipeline.FailerWrapper
		protection *http.CrossOriginProtection
	}
)

// New returns a filter that also accepts requests from the given origins.
func New(id string, origins []string) (*CSRFFilter, error) {
	filter := new(CSRFFilter)
	filter.FilterId = id
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter
	filter.FailerWrapper.Filter = filter
	filter.protection = http.NewCrossOriginProtection()
	for _, origin := range origins {
		if err := filter.protection.AddTrustedOrigin(origin); err != nil {
			return nil, err
		}
	}
	return filter, nil
}

// do checks where the request comes from.
func (f *CSRFFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	if err := f.protection.Check(request); err != nil {
		return f.HandleError(ctx, responseNode, request, pipeline.NewStatusError(http.StatusForbidden, "%w", err))
	}
	return f.HandleNext(ctx, responseNode, request)
}
