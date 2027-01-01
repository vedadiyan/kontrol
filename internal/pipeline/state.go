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

package pipeline

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"

	"github.com/vedadiyan/exql/lang"

	"github.com/vedadiyan/kontrol/internal/store"
)

type (
	// State holds what filters know about a request. It is shared by all filters of a
	// flow.
	State struct {
		// Body is the body of the request.
		Body *Body
		// BufferLimit is the size up to which bodies are kept in memory.
		BufferLimit int64
		// Route is the name of the route.
		Route string
		// Scheme is http or https.
		Scheme string
		// ClientIP is the address of the client. It is only taken from a header if a
		// trusted proxy has set it.
		ClientIP string
		// Client describes the client for rules.
		Client lang.MapValue
		// Forwarded holds the X-Forwarded headers for other services.
		Forwarded http.Header
		// Background runs functions that may take longer than the request. It can be nil.
		Background Runner
		// Policy describes how services are rolled back.
		Policy RollbackPolicy
		// Journal stores rollbacks outside of this process. It can be nil.
		Journal store.Journal
		// RequestID is the ID of the request in logs, if a filter has set one.
		RequestID string
		// Message is the type of the body of the request. It can be nil.
		Message Message
		// Compress is set if the response can be compressed for the client.
		Compress bool

		mut      sync.Mutex
		services map[string]*Response
		vars     lang.MapValue
		saga     *saga
		header   http.Header
		finally  []func(*Response)
		closers  []func()
		failures []Failure
	}

	// Runner runs functions in the background.
	Runner interface {
		// Run starts a function. It returns false if too many of them are running.
		Run(fn func(context.Context)) bool
	}

	// Message converts bodies of one protobuf type.
	Message interface {
		// Name returns the full name of the type.
		Name() string
		// Decode returns the fields of a body for rules.
		Decode(contentType string, data []byte) (lang.Value, error)
		// Encode converts JSON to protobuf. Unknown fields are errors, unless lenient is
		// set.
		Encode(data []byte, lenient bool) ([]byte, error)
		// ToJSON converts protobuf to JSON.
		ToJSON(data []byte) ([]byte, error)
	}

	// Failure is an error of a filter.
	Failure struct {
		// Filter is the name of the filter.
		Filter string
		// Err is the error.
		Err error
	}

	// StatusError is an error with the status that a client gets if no filter handles
	// it.
	StatusError struct {
		// Status is the status for the client.
		Status int
		// Answer is set if the latest response caused the error. The client then gets that
		// response.
		Answer bool
		// Header holds headers for the client, or nil.
		Header http.Header
		// Err is the error. The client does not see it.
		Err error
	}
)

// NewStatusError returns an error that leads to the given status.
func NewStatusError(status int, format string, args ...any) *StatusError {
	return &StatusError{Status: status, Err: fmt.Errorf(format, args...)}
}

// Error returns the message for logs.
func (e *StatusError) Error() string {
	return e.Err.Error()
}

// Unwrap returns the error without the status.
func (e *StatusError) Unwrap() error {
	return e.Err
}

// StatusOf returns the status for err. It is 500 if err has none.
func StatusOf(err error) (int, http.Header) {
	var status *StatusError
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &status):
		{
			return status.Status, status.Header
		}
	case errors.Is(err, ErrEncoded):
		{
			return http.StatusUnsupportedMediaType, nil
		}
	case errors.Is(err, ErrBodyTooLarge), errors.As(err, &tooLarge):
		{
			return http.StatusRequestEntityTooLarge, nil
		}
	default:
		{
			return http.StatusInternalServerError, nil
		}
	}
}

// WithState returns a context with the state of a request.
func WithState(ctx context.Context, state *State) context.Context {
	return context.WithValue(ctx, CONTEXT_STATE, state)
}

// StateFrom returns the state of a request. It returns an empty one if there is
// none, so that filters can be used on their own.
func StateFrom(ctx context.Context) *State {
	if state, ok := ctx.Value(CONTEXT_STATE).(*State); ok {
		return state
	}
	return &State{Body: NewBody(nil, 0, 0, false)}
}

// Detach returns a copy for a flow that runs longer than the request. With body, it
// reads the body to memory, because it is gone when the request ends.
func (s *State) Detach(body bool) (*State, error) {
	out := new(State)
	out.BufferLimit = s.BufferLimit
	out.Route = s.Route
	out.Scheme = s.Scheme
	out.ClientIP = s.ClientIP
	out.Client = s.Client
	out.Forwarded = s.Forwarded
	out.Background = s.Background
	out.Policy = s.Policy
	out.Journal = s.Journal
	out.RequestID = s.RequestID
	out.Message = s.Message
	s.mut.Lock()
	out.vars = maps.Clone(s.vars)
	for id, response := range s.services {
		// The original may still be received, so the copy only has a body if it is in
		// memory.
		out.SetService(id, response.Clone())
	}
	s.mut.Unlock()

	if !body {
		out.Body = NewBody(nil, 0, 0, false)
		return out, nil
	}
	data, err := s.Body.Buffer()
	out.Body = &Body{buffered: true, data: data, length: int64(len(data)), limit: s.Body.limit}
	return out, err
}

// Service returns the answer of the service that the filter with the given name has
// called, or nil if it did not run.
func (s *State) Service(id string) *Response {
	s.mut.Lock()
	defer s.mut.Unlock()
	return s.services[id]
}

// SetService stores the answer of a service.
func (s *State) SetService(id string, response *Response) {
	s.mut.Lock()
	defer s.mut.Unlock()
	if s.services == nil {
		s.services = make(map[string]*Response)
	}
	s.services[id] = response
}

// Vars returns the variables that filters have set. The map must not be changed.
func (s *State) Vars() lang.MapValue {
	s.mut.Lock()
	defer s.mut.Unlock()
	return s.vars
}

// SetVars adds variables.
func (s *State) SetVars(vars lang.MapValue) {
	s.mut.Lock()
	defer s.mut.Unlock()
	next := make(lang.MapValue, len(s.vars)+len(vars))
	maps.Copy(next, s.vars)
	maps.Copy(next, vars)
	s.vars = next
}

// SetHeader sets a header of the response to the client, whatever it will be.
func (s *State) SetHeader(name string, values ...string) {
	s.mut.Lock()
	defer s.mut.Unlock()
	if s.header == nil {
		s.header = make(http.Header)
	}
	s.header[http.CanonicalHeaderKey(name)] = values
}

// AddHeader adds a value to a header of the response to the client.
func (s *State) AddHeader(name string, value string) {
	s.mut.Lock()
	defer s.mut.Unlock()
	if s.header == nil {
		s.header = make(http.Header)
	}
	s.header.Add(name, value)
}

// Header returns the headers that were set with SetHeader.
func (s *State) Header() http.Header {
	s.mut.Lock()
	defer s.mut.Unlock()
	return s.header
}

// Finally adds a function that gets the response before the client does, after it is
// certain that nothing will be rolled back. It gets nil if the request has failed.
func (s *State) Finally(fn func(*Response)) {
	s.mut.Lock()
	defer s.mut.Unlock()
	s.finally = append(s.finally, fn)
}

// Settle calls the functions of Finally.
func (s *State) Settle(response *Response) {
	s.mut.Lock()
	finally := s.finally
	s.finally = nil
	s.mut.Unlock()
	for _, fn := range finally {
		fn(response)
	}
}

// Defer adds a function that is called after the response was sent.
func (s *State) Defer(fn func()) {
	s.mut.Lock()
	defer s.mut.Unlock()
	s.closers = append(s.closers, fn)
}

// Close calls the functions of Defer, beginning with the latest one.
func (s *State) Close() {
	s.mut.Lock()
	closers := s.closers
	s.closers = nil
	s.mut.Unlock()
	for _, fn := range slices.Backward(closers) {
		fn()
	}
}

// AddFailure stores an error of a filter.
func (s *State) AddFailure(filter string, err error) {
	s.mut.Lock()
	defer s.mut.Unlock()
	s.failures = append(s.failures, Failure{Filter: filter, Err: err})
}

// Failures returns the errors of all filters, also those that were handled.
func (s *State) Failures() []Failure {
	s.mut.Lock()
	defer s.mut.Unlock()
	return s.failures
}
