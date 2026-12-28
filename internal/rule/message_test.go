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
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/protobuf"
)

func TestMessage(t *testing.T) {
	registry := protobuf.NewRegistry()
	if err := registry.Load("../testenv/orders/orders.proto"); err != nil {
		t.Fatal(err)
	}
	order, err := registry.Message("orders.v1.Order")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name        string
		typ         pipeline.Message
		contentType string
		encoding    string
		body        string
		status      int
		want        string
	}{
		{"protobuf", order, "application/protobuf", "", "\x0a\x01o", 0, ""},
		{"json with type", order, "application/json", "", `{"order_id":"o"}`, 0, ""},
		{"json without type", nil, "application/json", "", `{"orderId":"o"}`, 0, ""},
		{"no type", nil, "application/protobuf", "", "\x0a\x01o", 400, "set request or response"},
		{"broken", order, "application/protobuf", "", "\xff", 400, "not a orders.v1.Order"},
		{"not json", nil, "text/plain", "", "a", 400, "not JSON"},
		{"compressed", order, "application/protobuf", "gzip", "x", 415, ""},
		{"too large", order, "application/protobuf", "", strings.Repeat("x", 21), 413, ""},
	} {
		ctx, node, request := newRequest(test.body)
		request.Header.Set("Content-Type", test.contentType)
		if test.encoding != "" {
			request.Header.Set("Content-Encoding", test.encoding)
		}
		pipeline.StateFrom(ctx).Message = test.typ
		rule, err := Compile("message(request).orderId == 'o'")
		if err != nil {
			t.Fatal(err)
		}
		if !rule.Refs().RequestBody || rule.Refs().ResponseBody {
			t.Errorf("%s: refs %+v", test.name, rule.Refs())
		}
		ok, err := rule.Bool(ctx, node, request)
		if test.status == 0 {
			if err != nil || !ok {
				t.Errorf("%s: got %t, %v", test.name, ok, err)
			}
			continue
		}
		if status, _ := pipeline.StatusOf(err); err == nil || status != test.status || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: got %d, %v", test.name, status, err)
		}
	}

	// The answer of a service is not the fault of the client.
	ctx, _, request := newRequest("")
	for _, encoding := range []string{"", "gzip"} {
		response := &pipeline.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/protobuf"}, "Content-Encoding": {encoding}}, Body: []byte("\xff"), Message: order}
		pipeline.StateFrom(ctx).SetService("a", response)
		for _, text := range []string{"message(response).orderId == 'o'", "message(service('a')).orderId == 'o'"} {
			rule, err := Compile(text)
			if err != nil {
				t.Fatal(err)
			}
			if rule.Refs().RequestBody || !rule.Refs().ResponseBody {
				t.Errorf("%s: refs %+v", text, rule.Refs())
			}
			_, err = rule.Bool(ctx, pipeline.DefaultResponseNode(response), request)
			if status, _ := pipeline.StatusOf(err); err == nil || status < 500 {
				t.Errorf("%s, %q: got %d, %v", text, encoding, status, err)
			}
		}
	}

	for _, text := range []string{"message()", "message(request, response)", "message('a')", "message(vars)", "message(body())", "message(vars.a)"} {
		if _, err := Compile(text + ".a == 1"); !errors.Is(err, errMessage) {
			t.Errorf("%s: got %v", text, err)
		}
	}
	s := new(scope)
	if _, err := s.message(nil); !errors.Is(err, errMessage) {
		t.Errorf("got %v", err)
	}
}
