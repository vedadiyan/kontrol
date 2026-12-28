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

package rule

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"

	"github.com/vedadiyan/exql/lang"
	_http "github.com/vedadiyan/exql/lib/http"

	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/protobuf"
)

type (
	// exchange is a request or a response in a rule. It also is the body that the http
	// library reads, which is only read to memory once a rule asks for it.
	exchange struct {
		scope *scope
		// value is what the rule gets.
		value lang.Value
		// next is another one of the same scope.
		next *exchange
		// response is nil for a request.
		response *pipeline.Response
		reader   *bytes.Reader
	}
)

// errMessage is returned for a call of message with another argument.
var errMessage = errors.New("message needs request, response or service('id') as its argument")

// message returns the fields of a body, which is JSON or protobuf.
func (s *scope) message(args []lang.Value) (lang.Value, error) {
	if len(args) != 1 {
		return nil, errMessage
	}
	if _, ok := args[0].(_http.HttpProtocol); !ok {
		return nil, errMessage
	}
	source := &s.own
	for source != nil && source.value != args[0] {
		source = source.next
	}
	if source == nil {
		return nil, errMessage
	}
	out, err := source.decode()
	if err != nil {
		s.err = err
	}
	return out, err
}

// decode returns the fields of the body. Without a type, it must be JSON.
func (e *exchange) decode() (lang.Value, error) {
	data, err := e.load()
	if err != nil {
		return nil, err
	}
	header, message, status := e.scope.request.Header, pipeline.StateFrom(e.scope.ctx).Message, http.StatusBadRequest
	if e.response != nil {
		header, message, status = e.response.Header, e.response.Message, http.StatusBadGateway
	}
	contentType := header.Get("Content-Type")
	var out lang.Value
	switch {
	case message != nil:
		{
			out, err = message.Decode(contentType, data)
		}
	case protobuf.IsProtobuf(contentType):
		{
			err = fmt.Errorf("body has the type %s, but its message is not known, set request or response", contentType)
		}
	default:
		{
			out, err = protobuf.DecodeJSON(data)
		}
	}
	if err != nil {
		return nil, pipeline.NewStatusError(status, "%w", err)
	}
	return out, nil
}

// load returns the body.
func (e *exchange) load() ([]byte, error) {
	state := pipeline.StateFrom(e.scope.ctx)
	if e.response == nil {
		if err := pipeline.CheckEncoding(e.scope.request.Header); err != nil {
			return nil, err
		}
		return state.Body.Buffer()
	}
	if err := pipeline.CheckEncoding(e.response.Header); err != nil {
		// This is not the fault of the client.
		return nil, fmt.Errorf("response: %s", err)
	}
	return e.response.Buffer(state.BufferLimit)
}

// Read reads the body. An error is also stored in the scope, so that a rule cannot
// hide it.
func (e *exchange) Read(p []byte) (int, error) {
	if e.reader == nil {
		data, err := e.load()
		if err != nil {
			e.scope.err = err
			return 0, err
		}
		e.reader = bytes.NewReader(data)
	}
	return e.reader.Read(p)
}

// Close does nothing, because the body belongs to the request.
func (e *exchange) Close() error {
	return nil
}

// checkMessage returns an error if the argument of message is not a request or a
// response.
func (r *Rule) checkMessage(args []lang.ExprNode) error {
	if len(args) != 1 {
		return errMessage
	}
	switch node := args[0].(type) {
	case *lang.VariableNode:
		{
			switch node.Name {
			case "request":
				{
					r.refs.RequestBody = true
					return nil
				}
			case "response":
				{
					r.refs.ResponseBody = true
					return nil
				}
			}
		}
	case *lang.FunctionCallNode:
		{
			if node.Namespace == nil && node.Name == "service" {
				r.refs.ResponseBody = true
				return nil
			}
		}
	}
	return errMessage
}
