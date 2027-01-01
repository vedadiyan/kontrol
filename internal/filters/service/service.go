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

// Package service contains what all filters have in common that call a service.
package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/vedadiyan/exql/lang"

	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/protobuf"
	"github.com/vedadiyan/kontrol/internal/rule"
)

type (
	// Options describes a call.
	Options struct {
		// Method replaces the method.
		Method string
		// Timeout limits the time for the answer.
		Timeout time.Duration
		// Forward passes the request on, and the answer is meant for the client. Without
		// it, the answer is only used by other filters.
		Forward bool
		// SendBody sends the body of the request.
		SendBody bool
		// Body replaces the body for this call. It can be nil.
		Body *rule.Value
		// Request is the protobuf type of the body. It is converted to the format of the
		// service. It can be nil.
		Request pipeline.Message
		// Response is the protobuf type of the answer. With Forward, the answer is converted
		// to the format of the client. It can be nil.
		Response pipeline.Message
		// JSON is set if the service expects JSON and not protobuf.
		JSON bool
		// IgnoreUnknown leaves out the fields of a JSON body that Request does not have.
		// Without it, they are an error.
		IgnoreUnknown bool
		// Headers replaces headers for this call.
		Headers map[string]*rule.Template
		// FailOn decides which statuses count as a failure.
		FailOn StatusCheck
		// MapStatus replaces the status of the answer, both after a success and after a
		// failure. It can be nil.
		MapStatus StatusMap
		// Vars are variables that are set after a success.
		Vars map[string]*rule.Value
		// Rollback undoes what the service has done. It can be nil.
		Rollback *pipeline.Rollback
		// RollbackUnknown also uses Rollback if there was no answer, because the service
		// can have received the request.
		RollbackUnknown bool
		// Breaker stops calls to a service that is broken. It can be nil.
		Breaker *Breaker
	}

	// StatusCheck decides which statuses count as a failure.
	StatusCheck interface {
		// IsFailure returns whether a status counts as a failure.
		IsFailure(status int) bool
	}

	// StatusMap replaces statuses.
	StatusMap interface {
		// Map returns the status to use instead of another one, or 0 for the default. It
		// gets 0 if there was no answer.
		Map(status int) int
	}

	// Successful is the default for FailOn. Everything except 2xx is a failure.
	Successful struct{}

	// Message is what a service gets.
	Message struct {
		// Method is the method of the request.
		Method string
		// Query is the encoded query of a forwarded request.
		Query string
		// Header holds the headers.
		Header http.Header
		// Body is the content.
		Body []byte
	}

	// Caller sends a message to a service.
	Caller interface {
		// Call returns the answer. Errors should be a StatusError.
		Call(ctx context.Context, message *Message, responseNode pipeline.ResponseNode, request *http.Request) (*pipeline.Response, error)
		// String returns the address of the service for logs.
		String() string
	}

	// ServiceFilter calls a service and adds the answer to the chain. It fails if there
	// is no answer, or if its status counts as a failure.
	ServiceFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		pipeline.FailerWrapper
		caller  Caller
		options *Options
	}
)

// hopHeaders only apply to one connection, so they are not passed on.
var hopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

// unknownContentType is the type of a body that is not known.
const unknownContentType = "application/octet-stream"

// errUnclear is returned if a variable has no value.
var errUnclear = errors.New("has no value")

// IsFailure returns whether a status is not 2xx.
func (Successful) IsFailure(status int) bool {
	return status < 200 || status > 299
}

// New returns a filter that uses caller.
func New(id string, caller Caller, options *Options) *ServiceFilter {
	filter := new(ServiceFilter)
	filter.FilterId = id
	filter.caller = caller
	filter.options = options
	filter.ChainerWrapper.Filter = filter
	filter.FailerWrapper.Filter = filter
	return filter
}

// Do calls the service and checks the answer.
func (f *ServiceFilter) Do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	message, err := f.message(ctx, responseNode, request)
	if err == nil {
		err = f.options.Prepare(ctx, f.Id(), request)
	}
	if err != nil {
		return f.HandleError(ctx, responseNode, request, err)
	}
	callCtx, cancel := context.WithTimeout(ctx, f.options.Timeout)
	defer cancel()
	response, err := f.caller.Call(callCtx, message, responseNode, request)
	if err != nil {
		if ctx.Err() == nil && errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			err = pipeline.NewStatusError(http.StatusGatewayTimeout, "%s: no answer within %s", f.caller, f.options.Timeout)
		}
		return f.HandleError(ctx, responseNode, request, f.options.Unanswered(ctx, err))
	}
	responseNode = responseNode.Set(response)
	if err := f.options.Finish(ctx, f.Id(), f.caller.String(), responseNode, request); err != nil {
		return f.HandleError(ctx, responseNode, request, err)
	}
	return f.HandleNext(ctx, responseNode, request)
}

// message returns what is sent.
func (f *ServiceFilter) message(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) (*Message, error) {
	out := &Message{Method: request.Method, Header: request.Header.Clone()}
	if f.options.Method != "" {
		out.Method = f.options.Method
	}
	if out.Header == nil {
		out.Header = make(http.Header)
	}
	RemoveHopHeaders(out.Header)
	// These have a meaning for NATS and gRPC, so a client must not set them.
	pipeline.RemoveHeader(out.Header, "Nats-*")
	pipeline.RemoveHeader(out.Header, "Grpc-*")
	if f.options.Forward {
		out.Query = request.URL.RawQuery
	}
	for name, values := range pipeline.StateFrom(ctx).Forwarded {
		out.Header[name] = values
	}
	if !f.options.Forward {
		out.Header.Set("X-Forwarded-Method", request.Method)
		out.Header.Set("X-Forwarded-Uri", request.URL.RequestURI())
	}
	if f.options.SendBody && !f.options.Replaces() {
		data, err := pipeline.StateFrom(ctx).Body.Buffer()
		if err != nil {
			return nil, fmt.Errorf("body of the request: %w", err)
		}
		out.Body = data
	} else if !f.options.SendBody {
		RemoveContentHeaders(out.Header)
	}
	body, err := f.options.Apply(ctx, out.Header, responseNode, request)
	if f.options.Replaces() {
		out.Body = body
	}
	out.Header.Del("Content-Length")
	return out, err
}

// Replaces returns whether Apply returns the body for the call.
func (o *Options) Replaces() bool {
	return o.Body != nil || o.Request != nil
}

// Apply returns the body for the call if it is not the one of the request, and
// changes the headers.
func (o *Options) Apply(ctx context.Context, header http.Header, responseNode pipeline.ResponseNode, request *http.Request) ([]byte, error) {
	var out []byte
	if o.Body != nil {
		body, contentType, err := o.Body.Content(ctx, responseNode, request)
		if err == nil {
			body, contentType, err = o.encodeBody(body, contentType)
		}
		if err != nil {
			return nil, err
		}
		RemoveContentHeaders(header)
		header.Set("Content-Type", contentType)
		out = body
	} else if o.Request != nil {
		var err error
		if out, err = o.convertRequest(header, pipeline.StateFrom(ctx)); err != nil {
			return nil, fmt.Errorf("body of the request: %w", err)
		}
	}
	if o.Response != nil {
		header.Del("Accept-Encoding")
		// Without this, a service could answer in the format that the client accepts.
		header.Set("Accept", protobuf.ContentType)
		if o.JSON {
			header.Set("Accept", jsonContentType)
		}
	}
	for name, template := range o.Headers {
		value, err := template.Execute(ctx, responseNode, request)
		if err != nil {
			return nil, err
		}
		if err := pipeline.SetHeader(header, name, value); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// encodeBody converts a body from the configuration to the format of the service.
func (o *Options) encodeBody(body []byte, contentType string) ([]byte, string, error) {
	out, outType, err := Encode(o.Request, body, contentType, o.IgnoreUnknown)
	if err != nil || o.Request == nil || !o.JSON {
		return out, outType, err
	}
	// The way through protobuf has checked the fields.
	return body, contentType, nil
}

// Prepare is called before the service. After an error, it must not be called.
func (o *Options) Prepare(ctx context.Context, id string, request *http.Request) error {
	if o.Breaker != nil {
		if err := o.Breaker.Allow(); err != nil {
			return err
		}
	}
	if o.Rollback == nil {
		return nil
	}
	if err := pipeline.StateFrom(ctx).Prepare(ctx, id, o.Rollback, o.RollbackUnknown, request); err != nil {
		if o.Breaker != nil {
			o.Breaker.Forget()
		}
		return pipeline.NewStatusError(http.StatusServiceUnavailable, "rollback cannot be stored: %w", err)
	}
	return nil
}

// Unanswered is called if there was no answer. It returns the error for the client.
func (o *Options) Unanswered(ctx context.Context, err error) error {
	status, _ := pipeline.StatusOf(err)
	if o.Breaker != nil {
		if ctx.Err() != nil || status < http.StatusInternalServerError {
			// The client is the reason, not the service.
			o.Breaker.Forget()
		} else {
			o.Breaker.Report(false)
		}
	}
	if o.Rollback != nil && o.RollbackUnknown && status < http.StatusInternalServerError {
		pipeline.StateFrom(ctx).DropRollback(o.Rollback)
	}
	if o.MapStatus != nil && status >= http.StatusInternalServerError {
		if mapped := o.MapStatus.Map(0); mapped != 0 {
			return pipeline.NewStatusError(mapped, "%w", err)
		}
	}
	return err
}

// Finish checks the answer. After a success, it stores the variables and the
// rollback.
func (o *Options) Finish(ctx context.Context, id string, target string, responseNode pipeline.ResponseNode, request *http.Request) error {
	response := responseNode.Current()
	state := pipeline.StateFrom(ctx)
	response.Internal = !o.Forward
	if o.Response != nil {
		response.Message = o.Response
		if response.Header.Get("Content-Type") == unknownContentType {
			// A service over NATS or WebSocket often does not send a type.
			response.Header.Set("Content-Type", protobuf.ContentType)
		}
		if o.JSON && response.Header.Get("Content-Type") == protobuf.ContentType {
			response.Header.Set("Content-Type", jsonContentType)
		}
	}
	if o.Breaker != nil {
		o.Breaker.Report(response.StatusCode < http.StatusInternalServerError)
	}
	if !o.Forward && response.Stream != nil {
		// Nobody else reads this body, and the connection can be used again.
		if _, err := response.Buffer(state.BufferLimit); err != nil && !errors.Is(err, pipeline.ErrBodyTooLarge) {
			return pipeline.NewStatusError(http.StatusBadGateway, "%s: %w", target, err)
		}
	}
	state.SetService(id, response)
	if o.FailOn.IsFailure(response.StatusCode) {
		if o.Rollback != nil && o.RollbackUnknown {
			state.DropRollback(o.Rollback)
		}
		return o.newError(target, response.StatusCode)
	}
	if o.MapStatus != nil && !protobuf.IsGRPC(response.Header.Get("Content-Type")) {
		if mapped := o.MapStatus.Map(response.StatusCode); mapped != 0 {
			response.StatusCode = mapped
			if mapped == http.StatusNoContent || mapped == http.StatusResetContent || mapped == http.StatusNotModified {
				response.SetBody(nil)
				response.Header.Del("Content-Type")
			}
		}
	}
	var err error
	if o.Forward && o.Response != nil {
		if err = Negotiate(o.Response, response, request, state.BufferLimit); err != nil {
			err = pipeline.NewStatusError(http.StatusBadGateway, "%s: %w", target, err)
		}
	}

	vars := make(lang.MapValue, len(o.Vars))
	for name, value := range o.Vars {
		if err != nil {
			break
		}
		vars[name], err = value.Evaluate(ctx, responseNode, request)
		if err == nil && vars[name] == nil {
			err = errUnclear
		}
		if err != nil {
			err = pipeline.NewStatusError(http.StatusBadGateway, "vars.%s of %s: %w", name, target, err)
			break
		}
	}
	if err == nil && len(vars) != 0 {
		state.SetVars(vars)
	}
	if o.Rollback != nil {
		// This happens after the variables, because the rollback can need them.
		if failure := state.AddRollback(ctx, id, o.Rollback, response, request); failure != nil && err == nil {
			err = pipeline.NewStatusError(http.StatusServiceUnavailable, "rollback cannot be stored: %w", failure)
		}
	}
	return err
}

// newError returns the error for a status that counts as a failure. If it is not
// handled, the client gets the answer to a forwarded request. For other services, it
// only gets to know that it was refused, not that something else is broken.
func (o *Options) newError(target string, statusCode int) error {
	out := pipeline.NewStatusError(statusCode, "%s answered with status %d", target, statusCode)
	out.Answer = true
	if !o.Forward && (statusCode < 400 || statusCode >= 500) {
		out.Status, out.Answer = http.StatusBadGateway, false
	}
	if o.MapStatus != nil {
		if mapped := o.MapStatus.Map(statusCode); mapped != 0 {
			out.Status, out.Answer = mapped, mapped == statusCode
		}
	}
	return out
}

// RemoveHopHeaders removes the headers that only apply to one connection, including
// those that the Connection header names.
func RemoveHopHeaders(header http.Header) {
	for _, value := range header["Connection"] {
		for _, name := range strings.Split(value, ",") {
			header.Del(strings.TrimSpace(name))
		}
	}
	for _, name := range hopHeaders {
		header.Del(name)
	}
}

// RemoveContentHeaders removes the headers that describe a body.
func RemoveContentHeaders(header http.Header) {
	for _, name := range []string{"Content-Length", "Content-Type", "Content-Encoding", "Expect"} {
		header.Del(name)
	}
}

// ParseStatus returns the status that a service has sent as text, or fallback.
func ParseStatus(text string, fallback int) int {
	if len(text) != 3 || strings.Trim(text, "0123456789") != "" || text[0] < '2' || text[0] > '5' {
		return fallback
	}
	return int(text[0]-'0')*100 + int(text[1]-'0')*10 + int(text[2]-'0')
}

// NewResponse returns an answer. If it has no type, it is only marked as JSON if it
// is JSON, so that a browser never treats it as a page.
func NewResponse(status int, header http.Header, body []byte) *pipeline.Response {
	RemoveHopHeaders(header)
	header.Del("Content-Length")
	if len(header["Content-Type"]) == 0 && len(body) != 0 {
		header.Set("Content-Type", contentType(body))
	}
	return &pipeline.Response{StatusCode: status, Header: header, Body: body, ContentLength: int64(len(body))}
}

// contentType returns the type of a body without one.
func contentType(body []byte) string {
	if slices.Contains([]byte("{["), body[0]) {
		return "application/json"
	}
	return unknownContentType
}
