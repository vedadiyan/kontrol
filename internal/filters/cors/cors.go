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

// Package cors provides a filter for requests from other websites.
package cors

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// Options describes what other websites can do.
	Options struct {
		// Origins lists the websites, such as https://example.com, or * for all.
		Origins []string
		// Methods lists the methods.
		Methods []string
		// Headers lists the headers of requests.
		Headers []string
		// Expose lists the headers of responses that a website can read.
		Expose []string
		// Credentials allows requests with cookies.
		Credentials bool
		// MaxAge is the time for which a browser remembers this.
		MaxAge time.Duration
	}

	// CORSFilter answers preflight requests, and adds the headers with which a browser
	// lets other websites read a response.
	CORSFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		options *Options
	}
)

// New returns a filter for requests from the origins in options.
func New(id string, options *Options) *CORSFilter {
	filter := new(CORSFilter)
	filter.FilterId = id
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter

	filter.options = options
	return filter
}

// do answers a preflight request, or adds the headers to the response.
func (f *CORSFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	state := pipeline.StateFrom(ctx)
	if !slices.Contains(f.options.Origins, "*") || f.options.Credentials {
		state.AddHeader("Vary", "Origin")
	}
	// Only this filter decides, so the headers of the application are left out.
	for _, name := range []string{"Origin", "Credentials", "Methods", "Headers"} {
		state.SetHeader("Access-Control-Allow-" + name)
	}
	origin := request.Header.Get("Origin")
	if origin == "" || !f.allows(origin) {
		return f.HandleNext(ctx, responseNode, request)
	}
	if f.options.Credentials {
		state.SetHeader("Access-Control-Allow-Credentials", "true")
	} else if slices.Contains(f.options.Origins, "*") {
		origin = "*"
	}
	state.SetHeader("Access-Control-Allow-Origin", origin)

	if request.Method != http.MethodOptions || request.Header.Get("Access-Control-Request-Method") == "" {
		if len(f.options.Expose) != 0 {
			state.SetHeader("Access-Control-Expose-Headers", strings.Join(f.options.Expose, ", "))
		}
		return f.HandleNext(ctx, responseNode, request)
	}
	state.SetHeader("Access-Control-Allow-Methods", strings.Join(f.options.Methods, ", "))
	if len(f.options.Headers) != 0 {
		state.SetHeader("Access-Control-Allow-Headers", strings.Join(f.options.Headers, ", "))
	}
	state.SetHeader("Access-Control-Max-Age", strconv.Itoa(int(f.options.MaxAge.Seconds())))
	responseNode.Set(&pipeline.Response{StatusCode: http.StatusNoContent, Header: make(http.Header)})
	return nil
}

// allows returns whether an origin is in the list. An entry can start with a
// wildcard, such as https://*.example.com.
func (f *CORSFilter) allows(origin string) bool {
	for _, allowed := range f.options.Origins {
		if allowed == "*" || allowed == origin {
			return true
		}
		scheme, domain, ok := strings.Cut(allowed, "*")
		if !ok || len(origin) <= len(scheme)+len(domain) || !strings.HasPrefix(origin, scheme) || !strings.HasSuffix(origin, domain) {
			continue
		}
		if !strings.ContainsAny(origin[len(scheme):len(origin)-len(domain)], "/:@?#") {
			return true
		}
	}
	return false
}
