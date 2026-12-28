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

// Package requestid provides a filter that gives every request an ID.
package requestid

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"strings"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (

	// RequestIDFilter gives every request an ID. The services, the client and the log get
	// it. It also adds a traceparent header if there is none.
	RequestIDFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		header string
		trust  bool
	}
)

// New returns a filter that uses the given header. With trust, it keeps the ID of the
// client.
func New(id string, header string, trust bool) *RequestIDFilter {
	filter := new(RequestIDFilter)
	filter.FilterId = id
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter

	filter.header = header
	filter.trust = trust
	return filter
}

// do sets the ID.
func (f *RequestIDFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	id := request.Header.Get(f.header)
	if !f.trust || !isValid(id) {
		id = strings.ToLower(rand.Text())
	}
	_ = pipeline.SetHeader(request.Header, f.header, id)
	if request.Header.Get("Traceparent") == "" {
		var data [24]byte
		_, _ = rand.Read(data[:])
		request.Header.Set("Traceparent", fmt.Sprintf("00-%x-%x-00", data[:16], data[16:]))
	}
	state := pipeline.StateFrom(ctx)
	state.RequestID = id
	state.SetHeader(f.header, id)
	return f.HandleNext(ctx, responseNode, request)
}

// isValid returns whether an ID of a client can be used in logs.
func isValid(id string) bool {
	return id != "" && len(id) <= 128 && strings.IndexFunc(id, func(r rune) bool { return r <= ' ' || r > '~' }) < 0
}
