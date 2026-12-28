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

// Package inject contains the filter that creates or changes a response.
package inject

import (
	"context"
	"maps"
	"net/http"

	"github.com/vedadiyan/kontrol/internal/filters/service"
	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/rule"
)

type (
	// options holds the settings.
	options struct {
		body       *rule.Value
		message    pipeline.Message
		statusCode int
		headers    map[string]*rule.Template
		trailers   http.Header
	}

	// Option configures an InjectFilter.
	Option func(*options)

	// InjectFilter adds a response to the chain. It is a copy of the latest one, in
	// which the given parts are replaced.
	InjectFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		options options
	}
)

// WithBody replaces the body. A structure becomes JSON.
func WithBody(body *rule.Value) Option {
	return func(o *options) {
		o.body = body
	}
}

// WithMessage sets the protobuf type of the body. The client gets JSON, protobuf or
// gRPC, depending on its request.
func WithMessage(message pipeline.Message) Option {
	return func(o *options) {
		o.message = message
	}
}

// WithStatusCode replaces the status.
func WithStatusCode(statusCode int) Option {
	return func(o *options) {
		o.statusCode = statusCode
	}
}

// WithHeaders replaces the given headers and keeps the others.
func WithHeaders(headers map[string]*rule.Template) Option {
	return func(o *options) {
		o.headers = headers
	}
}

// WithTrailers replaces the trailers.
func WithTrailers(trailers http.Header) Option {
	return func(o *options) {
		o.trailers = trailers
	}
}

// New returns a filter that adds a response.
func New(id string, opts ...Option) *InjectFilter {
	filter := new(InjectFilter)
	filter.FilterId = id
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter

	for _, opt := range opts {
		opt(&filter.options)
	}

	return filter
}

// do adds the response.
func (f *InjectFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	current := responseNode.Current()
	out := new(pipeline.Response)
	*out = *current
	out.Internal = false
	out.Header = maps.Clone(current.Header)
	if out.Header == nil {
		out.Header = make(http.Header)
	}

	// The texts can use the current response, so they come before the changes.
	headers := make(http.Header, len(f.options.headers))
	for name, template := range f.options.headers {
		value, err := template.Execute(ctx, responseNode, request)
		if err != nil {
			return err
		}
		if err := pipeline.SetHeader(headers, name, value); err != nil {
			return err
		}
	}
	if f.options.body != nil {
		body, contentType, err := f.options.body.Content(ctx, responseNode, request)
		if err == nil {
			body, contentType, err = service.Encode(f.options.message, body, contentType, false)
		}
		if err != nil {
			return err
		}
		out.SetBody(body)
		out.Message = f.options.message
		out.Header.Set("Content-Type", contentType)
	}
	maps.Copy(out.Header, headers)
	if f.options.trailers != nil {
		out.Trailer = f.options.trailers
	}
	if f.options.statusCode != 0 {
		out.StatusCode = f.options.statusCode
	} else if err := pipeline.FailureAt(ctx, responseNode); err != nil {
		// A failure must not look like a success because the status was forgotten.
		out.StatusCode, _ = pipeline.StatusOf(err)
	}
	if out.StatusCode == 0 {
		out.StatusCode = http.StatusOK
	}

	if f.options.message != nil {
		if err := service.Negotiate(f.options.message, out, request, 0); err != nil {
			return err
		}
	}

	// The body belongs to the new response from now on.
	current.Stream = nil
	return f.HandleNext(ctx, responseNode.Set(out), request)
}
