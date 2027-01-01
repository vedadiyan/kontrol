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
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"time"

	"github.com/vedadiyan/exql/lang"
)

type (
	// record is a saga in the store. It only contains what the rollbacks use.
	record struct {
		Version   int                       `json:"version"`
		Owner     string                    `json:"owner"`
		Route     string                    `json:"route"`
		Created   time.Time                 `json:"created"`
		Next      time.Time                 `json:"next,omitzero"`
		Rounds    int                       `json:"rounds,omitempty"`
		Scheme    string                    `json:"scheme,omitempty"`
		ClientIP  string                    `json:"clientIp,omitempty"`
		Client    map[string]any            `json:"client,omitempty"`
		Forwarded http.Header               `json:"forwarded,omitempty"`
		Vars      map[string]any            `json:"vars,omitempty"`
		Services  map[string]recordResponse `json:"services,omitempty"`
		Steps     []recordStep              `json:"steps,omitempty"`
	}

	// recordStep is a step in the store.
	recordStep struct {
		Key      string         `json:"key"`
		Id       string         `json:"id"`
		Pending  bool           `json:"pending,omitempty"`
		Response recordResponse `json:"response"`
		Request  recordRequest  `json:"request"`
	}

	// recordResponse is a response in the store.
	recordResponse struct {
		Status int         `json:"status"`
		Header http.Header `json:"header,omitempty"`
		Body   []byte      `json:"body,omitempty"`
		// Message is the name of the protobuf type of the body.
		Message string `json:"message,omitempty"`
	}

	// recordRequest is a request in the store, without its body.
	recordRequest struct {
		Method  string            `json:"method"`
		URL     string            `json:"url"`
		Host    string            `json:"host,omitempty"`
		Address string            `json:"address,omitempty"`
		Header  http.Header       `json:"header,omitempty"`
		Pattern string            `json:"pattern,omitempty"`
		Params  map[string]string `json:"params,omitempty"`
	}
)

// recordVersion is the version of the format.
const recordVersion = 1

// params finds the names of parameters in a pattern.
var params = regexp.MustCompile(`\{(\w+)(\.\.\.)?\}`)

// encode returns the record of a saga. The lock of the saga must be held.
func (s *State) encode(current *saga) ([]byte, error) {
	out := record{
		Version: recordVersion, Owner: current.owner, Route: s.Route, Created: current.created, Rounds: current.rounds,
		Scheme: s.Scheme, ClientIP: s.ClientIP, Client: toMap(s.Client), Forwarded: s.Forwarded,
	}
	if current.rounds > 0 {
		out.Next = time.Now().Add(min(maxRoundInterval, 10*time.Second<<min(current.rounds-1, 10)))
	}
	vars := s.Vars()
	for _, item := range current.steps {
		for name, value := range vars {
			if item.rollback.AllVars || slices.Contains(item.rollback.Vars, name) {
				if out.Vars == nil {
					out.Vars = make(map[string]any)
				}
				out.Vars[name] = value
			}
		}
		for _, id := range item.rollback.Services {
			if response := s.Service(id); response != nil {
				if out.Services == nil {
					out.Services = make(map[string]recordResponse)
				}
				out.Services[id] = newRecordResponse(response)
			}
		}
		request := recordRequest{Method: item.request.Method, URL: item.request.URL.String(), Host: item.request.Host, Address: item.request.RemoteAddr, Header: item.request.Header, Pattern: item.request.Pattern}
		for _, match := range params.FindAllStringSubmatch(item.request.Pattern, -1) {
			if request.Params == nil {
				request.Params = make(map[string]string)
			}
			request.Params[match[1]] = item.request.PathValue(match[1])
		}
		out.Steps = append(out.Steps, recordStep{
			Key: item.rollback.Key, Id: item.id, Pending: item.pending, Request: request,
			Response: newRecordResponse(item.response),
		})
	}
	return json.Marshal(out)
}

// decode fills a saga and the state from a record. It returns the time before which
// nothing should be done.
func (s *State) decode(current *saga, data []byte, find func(string) *Rollback) (time.Time, error) {
	var in record
	if err := json.Unmarshal(data, &in); err != nil {
		return time.Time{}, fmt.Errorf("record %s: %w", current.id, err)
	}
	if in.Version != recordVersion {
		return time.Time{}, fmt.Errorf("record %s has the unknown version %d", current.id, in.Version)
	}
	current.created, current.rounds = in.Created, in.Rounds
	s.Route, s.Scheme, s.ClientIP, s.Forwarded = in.Route, in.Scheme, in.ClientIP, in.Forwarded
	s.Client = fromMap(in.Client)
	s.Body = NewBody(nil, 0, 0, false)
	s.SetVars(fromMap(in.Vars))
	for _, item := range in.Steps {
		rollback := find(item.Key)
		if rollback == nil {
			return time.Time{}, fmt.Errorf("record %s needs the rollback %q, which is not in the configuration", current.id, item.Key)
		}
		address, err := url.Parse(item.Request.URL)
		if err != nil {
			return time.Time{}, fmt.Errorf("record %s: %w", current.id, err)
		}
		request := &http.Request{Method: item.Request.Method, URL: address, Host: item.Request.Host, RemoteAddr: item.Request.Address, Header: item.Request.Header, Pattern: item.Request.Pattern, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1}
		if request.Header == nil {
			request.Header = make(http.Header)
		}
		for name, value := range item.Request.Params {
			request.SetPathValue(name, value)
		}
		current.steps = append(current.steps, &step{rollback: rollback, id: item.Id, response: item.Response.response(rollback), request: request, pending: item.Pending, saved: true})
	}
	for id, response := range in.Services {
		// All rollbacks of a route know the same types.
		var rollback *Rollback
		if len(current.steps) != 0 {
			rollback = current.steps[0].rollback
		}
		s.SetService(id, response.response(rollback))
	}
	return in.Next, nil
}

// newRecordResponse returns a response in the form of the store.
func newRecordResponse(response *Response) recordResponse {
	out := recordResponse{Status: response.StatusCode, Header: response.Header, Body: response.Body}
	if response.Message != nil {
		out.Message = response.Message.Name()
	}
	return out
}

// response returns the response in its usual form. The rollback knows the types.
func (r recordResponse) response(rollback *Rollback) *Response {
	header := r.Header
	if header == nil {
		header = make(http.Header)
	}
	out := &Response{StatusCode: r.Status, Header: header, Body: r.Body, ContentLength: int64(len(r.Body)), Internal: true}
	if r.Message != "" && rollback != nil && rollback.Types != nil {
		out.Message = rollback.Types.Message(r.Message)
	}
	return out
}

// ownerOf returns the owner in a record.
func ownerOf(data []byte) string {
	var out struct {
		Owner string `json:"owner"`
	}
	_ = json.Unmarshal(data, &out)
	return out.Owner
}

// RouteOf returns the route in a record, and the names of the filters that still have
// to be undone.
func RouteOf(data []byte) (string, []string, time.Time) {
	var in record
	_ = json.Unmarshal(data, &in)
	var out []string
	for _, item := range in.Steps {
		out = append(out, item.Id)
	}
	return in.Route, out, in.Created
}

// Renewed returns a record that starts from the beginning, for one that was given up.
func Renewed(data []byte) ([]byte, error) {
	var in record
	if err := json.Unmarshal(data, &in); err != nil {
		return nil, err
	}
	in.Created, in.Rounds, in.Next, in.Owner = time.Now(), 0, time.Time{}, ""
	return json.Marshal(in)
}

// toMap returns a map for encoding/json.
func toMap(values lang.MapValue) map[string]any {
	out := make(map[string]any, len(values))
	for name, value := range values {
		out[name] = value
	}
	return out
}

// fromMap returns the values of encoding/json for rules.
func fromMap(values map[string]any) lang.MapValue {
	out := make(lang.MapValue, len(values))
	for name, value := range values {
		out[name] = fromJSON(value)
	}
	return out
}

// fromJSON returns a value of encoding/json for rules.
func fromJSON(value any) lang.Value {
	switch value := value.(type) {
	case string:
		{
			return lang.StringValue(value)
		}
	case float64:
		{
			return lang.NumberValue(value)
		}
	case bool:
		{
			return lang.BoolValue(value)
		}
	case []any:
		{
			out := make(lang.ListValue, len(value))
			for i := range value {
				out[i] = fromJSON(value[i])
			}
			return out
		}
	case map[string]any:
		{
			return fromMap(value)
		}
	default:
		{
			return nil
		}
	}
}
