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

// Package secureheaders provides a filter for the protections of browsers.
package secureheaders

import (
	"context"
	"net/http"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (

	// SecureHeadersFilter adds headers that turn on protections of browsers.
	SecureHeadersFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		headers map[string]string
	}
)

// New returns a filter that adds DefaultHeaders. The given ones replace them, and an
// empty value leaves one out.
func New(id string, headers map[string]string) *SecureHeadersFilter {
	filter := new(SecureHeadersFilter)
	filter.FilterId = id
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter

	filter.headers = make(map[string]string)
	for _, source := range []map[string]string{DefaultHeaders, headers} {
		for name, value := range source {
			filter.headers[http.CanonicalHeaderKey(name)] = value
		}
	}
	return filter
}

// do adds the headers to the response.
func (f *SecureHeadersFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	state := pipeline.StateFrom(ctx)
	for name, value := range f.headers {
		if value != "" {
			state.SetHeader(name, value)
		}
	}
	return f.HandleNext(ctx, responseNode, request)
}

// DefaultHeaders are the headers that suit most applications.
var DefaultHeaders = map[string]string{
	"Strict-Transport-Security":    "max-age=31536000",
	"X-Content-Type-Options":       "nosniff",
	"X-Frame-Options":              "DENY",
	"Referrer-Policy":              "strict-origin-when-cross-origin",
	"Cross-Origin-Opener-Policy":   "same-origin",
	"Cross-Origin-Resource-Policy": "same-origin",
}
