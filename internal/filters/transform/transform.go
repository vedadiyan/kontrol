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

// Package transform provides a filter that changes the request for the filters after
// it, and the response.
package transform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/vedadiyan/kontrol/internal/filters/service"
	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/protobuf"
	"github.com/vedadiyan/kontrol/internal/rule"
)

type (
	// Headers describes changes to headers. They are applied in the order of the
	// fields.
	Headers struct {
		// Remove lists the headers to remove. A name can end with an asterisk.
		Remove []string
		// Set replaces headers. An empty value removes the header.
		Set map[string]*rule.Template
		// Add adds values to headers.
		Add map[string]*rule.Template
	}

	// Fields describes changes to a JSON object. A field in another object is written
	// with dots, such as user.name. The changes are applied in the order of the fields.
	Fields struct {
		// Rename moves fields.
		Rename map[string]string
		// Remove lists the fields to remove.
		Remove []string
		// Set replaces fields.
		Set map[string]*rule.Value
	}

	// Request describes changes to a request. Everything can be nil or empty.
	Request struct {
		// Method replaces the method.
		Method string
		// Path replaces the path.
		Path *rule.Template
		// Query replaces parameters of the query. An empty value removes one.
		Query map[string]*rule.Template
		// Headers changes headers.
		Headers Headers
		// Body replaces the body.
		Body *rule.Value
		// Message is the protobuf type of Body. It can be nil.
		Message pipeline.Message
		// Fields changes the JSON in the body.
		Fields *Fields
	}

	// Response describes changes to a response. Everything can be nil or empty.
	Response struct {
		// Status replaces the status.
		Status int
		// Headers changes headers.
		Headers Headers
		// Body replaces the body.
		Body *rule.Value
		// Message is the protobuf type of Body. It can be nil.
		Message pipeline.Message
		// Fields changes the JSON in the body.
		Fields *Fields
	}

	// TransformFilter changes a request and a response. All values are computed before
	// anything is changed.
	TransformFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		pipeline.FailerWrapper
		request  *Request
		response *Response
	}

	// changes collects what is changed at the end.
	changes []func()
)

// New returns a filter that changes a request and the latest response. Both can be
// nil.
func New(id string, request *Request, response *Response) *TransformFilter {
	filter := new(TransformFilter)
	filter.FilterId = id
	filter.request = request
	filter.response = response
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter
	filter.FailerWrapper.Filter = filter
	return filter
}

// do computes and applies the changes.
func (f *TransformFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	var out changes
	err := f.prepareRequest(ctx, &out, responseNode, request)
	if err == nil {
		err = f.prepareResponse(ctx, &out, responseNode, request)
	}
	if err != nil {
		return f.HandleError(ctx, responseNode, request, err)
	}
	for _, change := range out {
		change()
	}
	return f.HandleNext(ctx, responseNode, request)
}

// prepareRequest computes the changes to the request.
func (f *TransformFilter) prepareRequest(ctx context.Context, out *changes, responseNode pipeline.ResponseNode, request *http.Request) error {
	if f.request == nil {
		return nil
	}
	state := pipeline.StateFrom(ctx)
	if f.request.Method != "" {
		out.add(func() { request.Method = f.request.Method })
	}
	if err := f.prepareURL(ctx, out, responseNode, request); err != nil {
		return err
	}

	body, contentType, err := newBody(ctx, f.request.Body, f.request.Fields, responseNode, request, func() ([]byte, error) {
		if err := pipeline.CheckEncoding(request.Header); err != nil {
			return nil, err
		}
		return state.Body.Buffer()
	})
	if err == nil {
		body, contentType, err = service.Encode(f.request.Message, body, contentType, false)
		if protobuf.IsGRPC(request.Header.Get("Content-Type")) && f.request.Message != nil && err == nil {
			body, contentType = protobuf.Frame(body), protobuf.GRPCContentType
		}
	}
	if err != nil {
		if errors.Is(err, errNoObject) {
			err = pipeline.NewStatusError(http.StatusBadRequest, "request: %w", err)
		}
		return err
	}
	if contentType != "" {
		out.add(func() {
			state.Body.Replace(body)
			state.Message = f.request.Message
			request.ContentLength = int64(len(body))
			service.RemoveContentHeaders(request.Header)
			request.Header.Set("Content-Type", contentType)
		})
	}
	return f.request.Headers.prepare(ctx, out, func() http.Header { return request.Header }, responseNode, request)
}

// prepareURL computes the changes to the path and to the query.
func (f *TransformFilter) prepareURL(ctx context.Context, out *changes, responseNode pipeline.ResponseNode, request *http.Request) error {
	if f.request.Path == nil && len(f.request.Query) == 0 {
		return nil
	}
	address := *request.URL
	if f.request.Path != nil {
		text, err := f.request.Path.ExecuteWith(ctx, responseNode, request, func(value string) (string, error) {
			return url.PathEscape(value), nil
		})
		if err != nil {
			return err
		}
		address.Path, err = url.PathUnescape(text)
		address.RawPath = text
		if err != nil || !pipeline.IsPlainPath(&address) {
			return pipeline.NewStatusError(http.StatusBadRequest, "new path %q is not valid", text)
		}
	}
	if len(f.request.Query) != 0 {
		query := address.Query()
		for name, template := range f.request.Query {
			value, err := template.Execute(ctx, responseNode, request)
			if err != nil {
				return err
			}
			query.Del(name)
			if value != "" {
				query.Set(name, value)
			}
		}
		address.RawQuery = query.Encode()
	}
	out.add(func() { request.URL = &address })
	return nil
}

// prepareResponse computes the changes to the response.
func (f *TransformFilter) prepareResponse(ctx context.Context, out *changes, responseNode pipeline.ResponseNode, request *http.Request) error {
	if f.response == nil {
		return nil
	}
	current := pipeline.Answer(responseNode)
	if current.StatusCode == 0 {
		return errors.New("there is no response that can be changed")
	}
	body, contentType, err := newBody(ctx, f.response.Body, f.response.Fields, responseNode, request, func() ([]byte, error) {
		if err := pipeline.CheckEncoding(current.Header); err != nil {
			return nil, err
		}
		return current.Buffer(pipeline.StateFrom(ctx).BufferLimit)
	})
	reply := &pipeline.Response{Header: make(http.Header)}
	if err == nil && f.response.Message != nil {
		if body, contentType, err = service.Encode(f.response.Message, body, contentType, false); err == nil {
			reply.Body = body
			reply.Header.Set("Content-Type", contentType)
			err = service.Negotiate(f.response.Message, reply, request, 0)
			body, contentType = reply.Body, reply.Header.Get("Content-Type")
		}
	}
	if err != nil {
		return pipeline.NewStatusError(http.StatusBadGateway, "response: %w", err)
	}
	if current.Header == nil {
		current.Header = make(http.Header)
	}
	if contentType != "" {
		out.add(func() {
			current.SetBody(body)
			current.Message = f.response.Message
			current.Header.Set("Content-Type", contentType)
			if reply.StatusCode != 0 {
				current.StatusCode, current.Trailer = reply.StatusCode, reply.Trailer
			}
			for _, value := range reply.Header["Vary"] {
				current.Header.Add("Vary", value)
			}
		})
	}
	if f.response.Status != 0 {
		out.add(func() { current.StatusCode = f.response.Status })
	}
	return f.response.Headers.prepare(ctx, out, func() http.Header { return current.Header }, responseNode, request)
}

// add adds a change.
func (c *changes) add(change func()) {
	*c = append(*c, change)
}

// prepare computes the changes to headers.
func (h *Headers) prepare(ctx context.Context, out *changes, header func() http.Header, responseNode pipeline.ResponseNode, request *http.Request) error {
	for _, name := range h.Remove {
		out.add(func() { pipeline.RemoveHeader(header(), name) })
	}
	for name, template := range h.Set {
		value, err := template.Execute(ctx, responseNode, request)
		if err != nil {
			return err
		}
		if err := pipeline.SetHeader(make(http.Header), name, value); err != nil {
			return err
		}
		out.add(func() { _ = pipeline.SetHeader(header(), name, value) })
	}
	for name, template := range h.Add {
		value, err := template.Execute(ctx, responseNode, request)
		if err != nil {
			return err
		}
		if err := pipeline.SetHeader(make(http.Header), name, value); err != nil {
			return err
		}
		if value != "" {
			out.add(func() { header().Add(name, value) })
		}
	}
	return nil
}

// errNoObject is returned if the fields of something else than an object are changed.
var errNoObject = errors.New("body is not a JSON object")

// newBody returns a new body and its type. The type is empty if nothing changes.
func newBody(ctx context.Context, value *rule.Value, fields *Fields, responseNode pipeline.ResponseNode, request *http.Request, load func() ([]byte, error)) ([]byte, string, error) {
	if value != nil {
		return value.Content(ctx, responseNode, request)
	}
	if fields == nil {
		return nil, "", nil
	}
	data, err := load()
	if err != nil {
		return nil, "", err
	}
	// Numbers stay as they are, because large ones would be rounded.
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil || object == nil || decoder.More() {
		return nil, "", errNoObject
	}
	if err := fields.apply(ctx, object, responseNode, request); err != nil {
		return nil, "", err
	}
	out, err := rule.MarshalJSON(object)
	return out, "application/json", err
}

// apply changes an object.
func (f *Fields) apply(ctx context.Context, object map[string]any, responseNode pipeline.ResponseNode, request *http.Request) error {
	moved := make(map[string]any, len(f.Rename))
	for from, to := range f.Rename {
		if parent, name := find(object, from, false); parent != nil {
			if value, ok := parent[name]; ok {
				moved[to] = value
			}
		}
	}
	for from := range f.Rename {
		remove(object, from)
	}
	for to, value := range moved {
		if err := set(object, to, value); err != nil {
			return err
		}
	}
	for _, path := range f.Remove {
		remove(object, path)
	}
	for path, template := range f.Set {
		value, err := template.Evaluate(ctx, responseNode, request)
		if err != nil {
			return err
		}
		if err := set(object, path, value); err != nil {
			return err
		}
	}
	return nil
}

// find returns the object that contains a field, and the name of the field in it. With
// create, missing objects on the way are added.
func find(object map[string]any, path string, create bool) (map[string]any, string) {
	names := strings.Split(path, ".")
	for _, name := range names[:len(names)-1] {
		next, ok := object[name].(map[string]any)
		if !ok {
			if value, exists := object[name]; !create || exists && value != nil {
				return nil, ""
			}
			next = make(map[string]any)
			object[name] = next
		}
		object = next
	}
	return object, names[len(names)-1]
}

// remove removes a field. In a list, it is removed from every object.
func remove(object map[string]any, path string) {
	name, rest, more := strings.Cut(path, ".")
	if !more {
		delete(object, name)
		return
	}
	switch value := object[name].(type) {
	case map[string]any:
		{
			remove(value, rest)
		}
	case []any:
		{
			for item := range slices.Values(value) {
				if item, ok := item.(map[string]any); ok {
					remove(item, rest)
				}
			}
		}
	}
}

// set replaces a field.
func set(object map[string]any, path string, value any) error {
	parent, name := find(object, path, true)
	if parent == nil {
		return fmt.Errorf("field %s is not in an object", path)
	}
	parent[name] = value
	return nil
}
