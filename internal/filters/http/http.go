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

// Package http contains the filter that sends requests to other services.
package http

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/vedadiyan/kontrol/internal/filters/service"
	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// options holds the settings.
	options struct {
		service.Options
		preserveHost bool
		identity     *bool
		transport    http.RoundTripper
	}

	// Option configures an HTTPFilter.
	Option func(*options)

	// HTTPFilter sends a request to a service and adds the response to the chain. It
	// fails if the service cannot be reached, or answers with a status that counts as a
	// failure.
	HTTPFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		pipeline.FailerWrapper
		targetURL *url.URL
		options   options
	}

	// body is the body of a response. Closing it also ends the request.
	body struct {
		io.ReadCloser
		cancel context.CancelCauseFunc
	}

	// upgradedBody is the connection after a protocol switch.
	upgradedBody struct {
		body
		io.Writer
	}
)

// errTimeout is the reason for a request that was cancelled after its timeout.
var errTimeout = errors.New("timeout")

// WithOptions sets what all calls have in common.
func WithOptions(call service.Options) Option {
	return func(o *options) {
		o.Options = call
	}
}

// WithPreserveHost sends the host of the request instead of the one in the target
// URL.
func WithPreserveHost() Option {
	return func(o *options) {
		o.preserveHost = true
	}
}

// WithIdentity asks for an answer that is not compressed if *identity is true when a
// request arrives, because other filters read it.
func WithIdentity(identity *bool) Option {
	return func(o *options) {
		o.identity = identity
	}
}

// WithTransport sets the connections to use. The default is http.DefaultTransport.
func WithTransport(transport http.RoundTripper) Option {
	return func(o *options) {
		o.transport = transport
	}
}

// New returns a filter that sends requests to targetURL.
func New(id string, targetURL *url.URL, opts ...Option) *HTTPFilter {
	filter := new(HTTPFilter)
	filter.FilterId = id
	filter.targetURL = targetURL
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter
	filter.FailerWrapper.Filter = filter
	filter.options.transport = http.DefaultTransport
	filter.options.FailOn = service.IsFailure

	for _, opt := range opts {
		opt(&filter.options)
	}

	return filter
}

// do sends the request and checks the answer.
func (f *HTTPFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	if err := f.options.Prepare(ctx, f.Id(), request); err != nil {
		return f.HandleError(ctx, responseNode, request, err)
	}
	response, err := f.send(ctx, responseNode, request)
	if err != nil {
		return f.HandleError(ctx, responseNode, request, f.options.Unanswered(ctx, err))
	}
	responseNode = responseNode.Set(response)
	if response.StatusCode == http.StatusSwitchingProtocols {
		if f.options.Breaker != nil {
			f.options.Breaker.Report(true)
		}
	} else {
		if err := f.options.Finish(ctx, f.Id(), f.targetURL.Redacted(), responseNode, request); err != nil {
			return f.HandleError(ctx, responseNode, request, err)
		}
	}
	return f.HandleNext(ctx, responseNode, request)
}

// send sends the request and waits for the headers of the response.
func (f *HTTPFilter) send(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) (*pipeline.Response, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	outgoing, err := f.newRequest(ctx, responseNode, request)
	if err != nil {
		cancel(nil)
		return nil, err
	}

	if f.options.Timeout > 0 {
		timer := time.AfterFunc(f.options.Timeout, func() { cancel(errTimeout) })
		defer timer.Stop()
	}
	httpResponse, err := f.options.transport.RoundTrip(outgoing)
	if err != nil {
		cause := context.Cause(ctx)
		cancel(nil)
		status := http.StatusBadGateway
		var tooLarge *http.MaxBytesError
		switch {
		case errors.Is(cause, errTimeout):
			{
				status, err = http.StatusGatewayTimeout, fmt.Errorf("no answer within %s", f.options.Timeout)
			}
		case errors.As(err, &tooLarge):
			{
				status = http.StatusRequestEntityTooLarge
			}
		}
		return nil, pipeline.NewStatusError(status, "%s: %w", f.targetURL.Redacted(), err)
	}

	closer := body{httpResponse.Body, cancel}
	if httpResponse.StatusCode == http.StatusSwitchingProtocols {
		writer, ok := httpResponse.Body.(io.Writer)
		if !ok || !isWebSocket(outgoing.Header) || !isWebSocket(httpResponse.Header) {
			_ = closer.Close()
			return nil, pipeline.NewStatusError(http.StatusBadGateway, "%s switched to a protocol that was not requested", f.targetURL.Redacted())
		}
		httpResponse.Body = upgradedBody{closer, writer}
		return pipeline.ToResponse(httpResponse), nil
	}
	httpResponse.Body = closer
	service.RemoveHopHeaders(httpResponse.Header)
	return pipeline.ToResponse(httpResponse), nil
}

// newRequest returns the request for the service.
func (f *HTTPFilter) newRequest(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) (*http.Request, error) {
	state := pipeline.StateFrom(ctx)
	out := new(http.Request).WithContext(ctx)
	out.Method = request.Method
	if f.options.Method != "" {
		out.Method = f.options.Method
	}
	out.URL = f.targetURL
	out.Host = f.targetURL.Host
	if f.options.preserveHost {
		out.Host = request.Host
	}
	out.Header = request.Header.Clone()
	if out.Header == nil {
		out.Header = make(http.Header)
	}

	upgrade := isWebSocket(request.Header)
	trailers := acceptsTrailers(request.Header)
	service.RemoveHopHeaders(out.Header)
	if f.options.Forward {
		out.URL = joinURL(f.targetURL, request.URL)
		if upgrade {
			out.Header.Set("Connection", "Upgrade")
			out.Header.Set("Upgrade", "websocket")
		}
		if trailers {
			out.Header.Set("Te", "trailers")
		}
	}
	if !f.options.Forward || f.options.identity != nil && *f.options.identity {
		out.Header.Del("Accept-Encoding")
	}
	if !f.options.Forward {
		out.Header.Set("X-Forwarded-Method", request.Method)
		out.Header.Set("X-Forwarded-Uri", request.URL.RequestURI())
	}
	for name, values := range state.Forwarded {
		out.Header[name] = values
	}
	if _, ok := out.Header["User-Agent"]; !ok {
		// Go would add its own name.
		out.Header.Set("User-Agent", "")
	}

	if !f.options.SendBody {
		service.RemoveContentHeaders(out.Header)
	}
	body, err := f.options.Apply(ctx, out.Header, responseNode, request)
	if err != nil {
		return nil, err
	}
	if f.options.Replaces() {
		out.Body = io.NopCloser(bytes.NewReader(body))
		out.ContentLength = int64(len(body))
		if len(body) == 0 {
			out.Body = http.NoBody
		}
		return out, nil
	}
	if !f.options.SendBody {
		return out, nil
	}
	reader, err := state.Body.Reader()
	if err != nil {
		return nil, fmt.Errorf("body of the request: %w", err)
	}
	if reader != nil {
		out.Body = reader
		out.ContentLength = state.Body.Length()
		out.Trailer = request.Trailer
	}
	return out, nil
}

// Close ends the request to the service.
func (b body) Close() error {
	defer b.cancel(nil)
	return b.ReadCloser.Close()
}

// joinURL adds the path and the query of a request to the target URL. Escaped
// characters in the path are kept.
func joinURL(target *url.URL, request *url.URL) *url.URL {
	out := *target
	out.Path = strings.TrimSuffix(target.Path, "/") + request.Path
	out.RawPath = ""
	if request.RawPath != "" || target.RawPath != "" {
		out.RawPath = strings.TrimSuffix(target.EscapedPath(), "/") + request.EscapedPath()
	}
	switch {
	case target.RawQuery == "":
		{
			out.RawQuery = request.RawQuery
		}
	case request.RawQuery != "":
		{
			out.RawQuery = target.RawQuery + "&" + request.RawQuery
		}
	}
	return &out
}

// isWebSocket returns whether the client wants to switch to WebSocket. Other
// protocols are not passed on: with h2c, a client could send any request through the
// connection without a check.
func isWebSocket(header http.Header) bool {
	return hasToken(header["Connection"], "upgrade") && len(header["Upgrade"]) == 1 && strings.EqualFold(header["Upgrade"][0], "websocket")
}

// acceptsTrailers returns whether the client accepts trailers, which gRPC needs.
func acceptsTrailers(header http.Header) bool {
	return hasToken(header["Te"], "trailers")
}

// hasToken returns whether a list of values contains a token.
func hasToken(values []string, token string) bool {
	for _, value := range values {
		for _, item := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(item), token) {
				return true
			}
		}
	}
	return false
}
