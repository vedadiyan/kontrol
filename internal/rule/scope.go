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
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/vedadiyan/exql"
	"github.com/vedadiyan/exql/lang"
	"github.com/vedadiyan/exql/lib"
	_http "github.com/vedadiyan/exql/lib/http"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// scope gives a rule access to a request.
	scope struct {
		ctx     context.Context
		node    pipeline.ResponseNode
		request *http.Request
		err     error
		// own is the request for the rule. The responses that the rule has got follow it.
		own exchange
	}
)

var (
	// libraries are the built-in libraries of ExQL. They are only read, so all rules
	// share them.
	libraries = exql.Exports()
	// functions are the functions that do not belong to a library.
	functions = []string{"body", "contextKey", "cookie", "header", "message", "param", "query", "service", "uuid"}
)

// newScope returns the scope for a request.
func newScope(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) *scope {
	return &scope{ctx: ctx, node: responseNode, request: request}
}

// GetVariable returns a variable or a library.
func (s *scope) GetVariable(name string) lang.Value {
	switch name {
	case "request":
		{
			if s.own.value == nil {
				s.own.value = s.newRequest()
			}
			return s.own.value
		}
	case "response":
		{
			return s.newResponse(s.node.Current())
		}
	case "vars":
		{
			return pipeline.StateFrom(s.ctx).Vars()
		}
	case "client":
		{
			return pipeline.StateFrom(s.ctx).Client
		}
	case "error":
		{
			if err := pipeline.PreviousError(s.ctx); err != nil {
				return lang.StringValue(err.Error())
			}
			return nil
		}
	case "null":
		{
			return nil
		}
	default:
		{
			if library, ok := libraries[name]; ok {
				return library
			}
			return s.local(name)
		}
	}
}

// GetFunction returns a function that does not belong to a library.
func (s *scope) GetFunction(name string) lang.Function {
	switch name {
	case "header":
		{
			return s.textFunction(name, func(key string) (lang.Value, error) {
				return lang.StringValue(s.request.Header.Get(key)), nil
			})
		}
	case "query":
		{
			return s.textFunction(name, func(key string) (lang.Value, error) {
				return lang.StringValue(s.request.URL.Query().Get(key)), nil
			})
		}
	case "param":
		{
			return s.textFunction(name, func(key string) (lang.Value, error) {
				return lang.StringValue(s.request.PathValue(key)), nil
			})
		}
	case "cookie":
		{
			return s.textFunction(name, func(key string) (lang.Value, error) {
				cookie, err := s.request.Cookie(key)
				if err != nil {
					return lang.StringValue(""), nil
				}
				return lang.StringValue(cookie.Value), nil
			})
		}
	case "contextKey":
		{
			return s.textFunction(name, func(key string) (lang.Value, error) {
				return lang.StringValue(fmt.Sprintf("%v", s.ctx.Value(pipeline.ContextKey(key)))), nil
			})
		}
	case "body":
		{
			return func(args []lang.Value) (lang.Value, error) {
				if len(args) != 0 {
					return nil, lib.ArgumentError(name, 0)
				}
				if err := pipeline.CheckEncoding(s.request.Header); err != nil {
					return nil, err
				}
				data, err := pipeline.StateFrom(s.ctx).Body.Buffer()
				return lang.StringValue(data), err
			}
		}
	case "message":
		{
			return s.message
		}
	case "service":
		{
			return s.textFunction(name, func(id string) (lang.Value, error) {
				response, err := s.service(id)
				if err != nil {
					return nil, err
				}
				return s.newResponse(response), nil
			})
		}
	case "uuid":
		{
			return func(args []lang.Value) (lang.Value, error) {
				if len(args) != 0 {
					return nil, lib.ArgumentError(name, 0)
				}
				return lang.StringValue(newUUID()), nil
			}
		}
	default:
		{
			return nil
		}
	}
}

// service returns the answer of the service that a filter has called.
func (s *scope) service(id string) (*pipeline.Response, error) {
	out := pipeline.StateFrom(s.ctx).Service(id)
	if out == nil {
		return nil, fmt.Errorf("service %q was not called", id)
	}
	return out, nil
}

// newUUID returns a random ID, as version 4 of RFC 9562.
func newUUID() string {
	var data [16]byte
	_, _ = rand.Read(data[:])
	data[6] = data[6]&0x0f | 0x40
	data[8] = data[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", data[:4], data[4:6], data[6:8], data[8:10], data[10:])
}

// textFunction returns a function with one text as its argument.
func (s *scope) textFunction(name string, fn func(string) (lang.Value, error)) lang.Function {
	return func(args []lang.Value) (lang.Value, error) {
		if len(args) != 1 {
			return nil, lib.ArgumentError(name, 1)
		}
		key, err := lib.ToString(args[0])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		return fn(string(key))
	}
}

// newRequest returns the request for the http library. It is a copy, because the
// library replaces the body.
func (s *scope) newRequest() lang.Value {
	state := pipeline.StateFrom(s.ctx)
	copied := *s.request
	address := new(url.URL)
	*address = *s.request.URL
	address.Scheme, address.Host = state.Scheme, s.request.Host
	copied.URL = address
	copied.RemoteAddr = state.ClientIP
	s.own.scope = s
	copied.Body = &s.own
	return _http.New(&copied)
}

// newResponse returns a response for the http library.
func (s *scope) newResponse(current *pipeline.Response) lang.Value {
	response := &http.Response{StatusCode: current.StatusCode, Header: current.Header, Trailer: current.Trailer, ContentLength: current.ContentLength}
	out := &exchange{scope: s, response: current, next: s.own.next}
	response.Body = out
	out.value = _http.New(response)
	s.own.next = out
	return out.value
}

// toValue converts texts and numbers of Go to the ones of ExQL, also in lists and
// maps.
func toValue(value lang.Value) lang.Value {
	switch value := value.(type) {
	case string:
		{
			return lang.StringValue(value)
		}
	case bool:
		{
			return lang.BoolValue(value)
		}
	case int:
		{
			return lang.NumberValue(value)
		}
	case float64:
		{
			return lang.NumberValue(value)
		}
	case lang.ListValue:
		{
			for i := range value {
				value[i] = toValue(value[i])
			}
			return value
		}
	case lang.MapValue:
		{
			for name := range value {
				value[name] = toValue(value[name])
			}
			return value
		}
	default:
		{
			return value
		}
	}
}

// toText converts a value to text.
func toText(value lang.Value) (string, error) {
	if list, ok := value.(lang.ListValue); ok {
		out := make([]string, len(list))
		for i, item := range list {
			text, err := toText(item)
			if err != nil {
				return "", err
			}
			out[i] = text
		}
		return strings.Join(out, ","), nil
	}
	out, err := lib.ToString(value)
	return string(out), err
}

var _ io.ReadCloser = (*exchange)(nil)
