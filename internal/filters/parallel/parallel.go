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

// Package parallel provides a filter that runs several flows at the same time.
package parallel

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// ParallelFilter runs flows at the same time and waits for all of them. It fails if
	// one of them fails. The flows share variables and the answers of services, but
	// changes to the request and responses stay in each flow.
	ParallelFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		pipeline.FailerWrapper
		flows []pipeline.Filter
		body  bool
	}
)

// New returns a filter that runs flows. With body, the body of the request is read to
// memory first, because several flows can need it.
func New(id string, body bool, flows ...pipeline.Filter) *ParallelFilter {
	filter := new(ParallelFilter)
	filter.FilterId = id
	filter.body = body
	filter.flows = flows
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter
	filter.FailerWrapper.Filter = filter
	return filter
}

// do runs the flows. It does not stop the others after a failure, because it would
// then not be known what their services have done.
func (f *ParallelFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	if f.body {
		if _, err := pipeline.StateFrom(ctx).Body.Buffer(); err != nil {
			return f.HandleError(ctx, responseNode, request, err)
		}
	}
	errs := make([]error, len(f.flows))
	var group sync.WaitGroup
	for i := range f.flows {
		copied := *request
		copied.Header = request.Header.Clone()
		group.Go(func() {
			errs[i] = run(ctx, f.flows[i], &copied)
		})
	}
	group.Wait()
	if err := errors.Join(errs...); err != nil {
		// The status is the one of the first failure.
		status, header := http.StatusInternalServerError, http.Header(nil)
		for _, item := range errs {
			if item != nil {
				status, header = pipeline.StatusOf(item)
				break
			}
		}
		failure := pipeline.NewStatusError(status, "%w", err)
		failure.Header = header
		return f.HandleError(ctx, responseNode, request, failure)
	}
	return f.HandleNext(ctx, responseNode, request)
}

// run runs a flow. A panic would end the process, because it happens in another
// goroutine than the one of the server.
func run(ctx context.Context, flow pipeline.Filter, request *http.Request) (err error) {
	root := pipeline.DefaultResponseNode(nil)
	defer pipeline.CloseAll(root)
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return flow.Do(ctx, root, request)
}
