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

package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/nats-io/nats.go"
	"github.com/vedadiyan/protolizer"
	"github.com/vedadiyan/protolizer/codecs"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/vedadiyan/kontrol/internal/testenv/orders"
)

const protobufType = "application/protobuf"

// ordersFile returns the path of the file from which protov has generated orders.
func ordersFile(t *testing.T) string {
	t.Helper()
	out, err := filepath.Abs("../testenv/orders/orders.proto")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func marshal(t testing.TB, message codecs.Reflected) []byte {
	t.Helper()
	out, err := protolizer.StaticCodec().Marshal(message)
	if err != nil {
		t.Error(err)
	}
	return out
}

func unmarshal(t testing.TB, data []byte, message codecs.Reflected) {
	t.Helper()
	if err := protolizer.StaticCodec().Unmarshal(data, message); err != nil {
		t.Errorf("%q: %v", data, err)
	}
}

// reserve is a service that only knows protobuf.
func reserve(t testing.TB, data []byte) []byte {
	in, out := new(orders.Reserve), new(orders.Reserved)
	unmarshal(t, data, in)
	if len(in.Items) != 0 {
		out.RollbackToken = in.Items[0].Sku
		out.Id = int64(in.Items[0].Quantity)
	}
	return marshal(t, out)
}

func sameJSON(t *testing.T, got string, want string) {
	t.Helper()
	var a, b any
	if json.Unmarshal([]byte(got), &a) != nil || json.Unmarshal([]byte(want), &b) != nil || !reflect.DeepEqual(a, b) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Clients can use JSON or protobuf although the service only knows protobuf, whatever
// protocol it uses.
func TestProtobufServices(t *testing.T) {
	broker := startNATS(t)
	conn, err := nats.Connect(broker)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Subscribe("stock.reserve", func(m *nats.Msg) {
		if m.Header.Get("Content-Type") != protobufType || m.Header.Get("Accept") != protobufType {
			t.Errorf("headers %v", m.Header)
		}
		_ = m.Respond(reserve(t, m.Data))
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	socket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := new(websocket.Upgrader).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer peer.Close()
		if _, data, err := peer.ReadMessage(); err == nil {
			_ = peer.WriteMessage(websocket.BinaryMessage, reserve(t, data))
		}
	}))
	defer socket.Close()

	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if r.Header.Get("Accept") != protobufType || r.Header.Get("Accept-Encoding") != "" || r.ContentLength != int64(len(data)) {
			t.Errorf("headers %v, length %d", r.Header, r.ContentLength)
		}
		w.Header().Set("Content-Type", protobufType)
		_, _ = w.Write(reserve(t, data))
	}, `
proto: `+ordersFile(t)+`
routes:
  - match: /nats
    flow: [{type: nats, forward: true, url: "`+broker+`", subject: stock.reserve, request: orders.v1.Reserve, response: orders.v1.Reserved}]
  - match: /websocket
    flow: [{type: websocket, forward: true, url: "`+strings.Replace(socket.URL, "http", "ws", 1)+`", request: orders.v1.Reserve, response: orders.v1.Reserved}]
  - match: /http
    flow: [{type: proxy, url: $APP, request: orders.v1.Reserve, response: orders.v1.Reserved}]
  - match: /step
    request: orders.v1.Order
    flow:
      - type: nats
        id: stock
        url: "`+broker+`"
        subject: stock.reserve
        body: {items: "${message(request).items}"}
        request: orders.v1.Reserve
        response: orders.v1.Reserved
        vars: {token: "${message(response).rollbackToken}", id: "${message(response).id}"}
      - {type: inject, body: {token: "${vars.token}", id: "${message(service('stock')).id}"}}
`)
	in := `{"items":[{"sku":"abc","quantity":3}]}`
	binary := string(marshal(t, &orders.Reserve{Items: []orders.Item{{Sku: "abc", Quantity: 3}}}))
	const answer = `{"rollbackToken":"abc","id":"3"}`
	for _, path := range []string{"/nats", "/websocket", "/http"} {
		for _, test := range []struct {
			name, body, contentType, accept, want string
		}{
			{"json", in, "application/json", "*/*", "application/json"},
			{"json without accept", in, "application/json; charset=utf-8", "", "application/json"},
			{"json that wants protobuf", in, "application/json", "application/x-protobuf", protobufType},
			{"protobuf", binary, protobufType, "", protobufType},
			{"protobuf that wants json", binary, protobufType, "text/html, application/json;q=0.9, application/protobuf;q=0.1", "application/json"},
		} {
			response, body := h.send("POST", path, test.body, "Content-Type", test.contentType, "Accept", test.accept)
			if response.StatusCode != 200 || response.Header.Get("Content-Type") != test.want || response.Header.Get("Vary") != "Accept" {
				t.Errorf("%s, %s: got %d %v %q", path, test.name, response.StatusCode, response.Header, body)
				continue
			}
			if test.want == protobufType {
				var out orders.Reserved
				unmarshal(t, []byte(body), &out)
				if out.RollbackToken != "abc" || out.Id != 3 {
					t.Errorf("%s, %s: got %+v", path, test.name, out)
				}
				continue
			}
			sameJSON(t, body, answer)
		}

		// A message without values has no bytes in protobuf, but is not empty in JSON.
		response, body := h.send("POST", path, "{}", "Content-Type", "application/json")
		if response.StatusCode != 200 {
			t.Errorf("%s: got %d", path, response.StatusCode)
		}
		sameJSON(t, body, `{"rollbackToken":"","id":"0"}`)
		h.expect(200, body, "POST", path)

		for contentType, want := range map[string]int{"application/json": 400, "text/plain": 415} {
			if response, _ := h.send("POST", path, `{"unknown":1}`, "Content-Type", contentType); response.StatusCode != want {
				t.Errorf("%s, %s: got %d", path, contentType, response.StatusCode)
			}
		}
	}

	order := &orders.Order{OrderId: "o", Items: []orders.Item{{Sku: "abc", Quantity: 3}}}
	for contentType, body := range map[string]string{protobufType: string(marshal(t, order)), "application/json": `{"orderId":"o","items":[{"sku":"abc","quantity":3}]}`} {
		response, got := h.send("POST", "/step", body, "Content-Type", contentType)
		if response.StatusCode != 200 {
			t.Fatalf("%s: got %d %s", contentType, response.StatusCode, h.log)
		}
		sameJSON(t, got, `{"token":"abc","id":3}`)
	}
	if response, _ := h.send("POST", "/step", "\xff", "Content-Type", protobufType); response.StatusCode != 400 {
		t.Errorf("broken message: got %d", response.StatusCode)
	}
}

// rawCodec sends messages of protolizer through gRPC.
type rawCodec struct{}

func (rawCodec) Marshal(v any) ([]byte, error) {
	return protolizer.StaticCodec().Marshal(v.(codecs.Reflected))
}

func (rawCodec) Unmarshal(data []byte, v any) error {
	return protolizer.StaticCodec().Unmarshal(data, v.(codecs.Reflected))
}

func (rawCodec) Name() string { return "proto" }

// grpcClient returns a client that uses messages of protolizer.
func grpcClient(t *testing.T, h *harness) *grpc.ClientConn {
	t.Helper()
	out, err := grpc.NewClient(strings.TrimPrefix(h.url, "http://"), grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithDefaultCallOptions(grpc.ForceCodec(rawCodec{})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close() })
	return out
}

// A client that uses gRPC can reach a service over NATS, and get an answer that was
// written in the configuration.
func TestProtobufForGRPC(t *testing.T) {
	broker := startNATS(t)
	conn, err := nats.Connect(broker)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Subscribe("stock.reserve", func(m *nats.Msg) { _ = m.Respond(reserve(t, m.Data)) }); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	h := start(t, nil, `
proto: [`+ordersFile(t)+`]
routes:
  - match: /orders.v1.Orders/Reserve
    flow: [{type: nats, forward: true, url: "`+broker+`", subject: stock.reserve, request: orders.v1.Reserve, response: orders.v1.Reserved}]
  - match: /orders.v1.Orders/Inject
    request: orders.v1.Reserve
    flow: [{type: inject, message: orders.v1.Reserved, body: {rollbackToken: "${message(request).items[0].sku}", id: 9}}]
`)
	client := grpcClient(t, h)
	for method, want := range map[string]int64{"Reserve": 3, "Inject": 9} {
		var out orders.Reserved
		in := &orders.Reserve{Items: []orders.Item{{Sku: "abc", Quantity: 3}}}
		if err := client.Invoke(context.Background(), "/orders.v1.Orders/"+method, in, &out); err != nil || out.RollbackToken != "abc" || out.Id != want {
			t.Errorf("%s: got %+v, %v", method, out.Id, err)
		}
	}
}

// Transform can change the type of a body in both directions.
func TestProtobufTransform(t *testing.T) {
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", protobufType)
		_, _ = w.Write(reserve(t, data))
	}, `
proto: `+ordersFile(t)+`
routes:
  - match: /{sku}
    flow:
      - {type: transform, request: {message: orders.v1.Reserve, body: {items: [{sku: "${param('sku')}", quantity: "${1 + 1}"}]}}}
      - {type: inspector, rule: "message(request).items[0].quantity == 2"}
      - {type: proxy, url: $APP, response: orders.v1.Reserved}
      - {type: transform, response: {message: orders.v1.Release, body: {rollbackToken: "${message(response).rollbackToken}", id: 5}}}
      - {type: inspector, rule: "message(response).id == 5"}
`)
	response, body := h.send("POST", "/abc", "", "Accept", protobufType)
	var out orders.Release
	unmarshal(t, []byte(body), &out)
	if response.StatusCode != 200 || response.Header.Get("Content-Type") != protobufType || out.RollbackToken != "abc" || out.Id != 5 {
		t.Errorf("got %d %v %q\n%s", response.StatusCode, response.Header, body, h.log)
	}
}

// An answer that is not what the configuration says is the fault of the service.
func TestProtobufBrokenAnswer(t *testing.T) {
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/json":
			{
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"a":1}`))
			}
		case "/none":
			{
				w.WriteHeader(http.StatusNoContent)
			}
		case "/gzip":
			{
				w.Header().Set("Content-Type", protobufType)
				w.Header().Set("Content-Encoding", "gzip")
				_, _ = w.Write([]byte("x"))
			}
		default:
			{
				w.Header().Set("Content-Type", protobufType)
				_, _ = w.Write([]byte{0xff})
			}
		}
	}, `
proto: `+ordersFile(t)+`
routes: [{match: /, flow: [{type: proxy, url: $APP, response: orders.v1.Reserved}]}]
`)
	h.expect(200, `{"a":1}`, "GET", "/json")
	h.expect(204, "", "GET", "/none")
	h.expect(502, "", "GET", "/gzip")
	h.expect(502, "", "GET", "/")
	if _, body := h.send("GET", "/", "", "Accept", protobufType); body != "\xff" {
		t.Errorf("got %q", body)
	}
}

func TestCustomStatus(t *testing.T) {
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/created", "/empty":
			{
				_, _ = w.Write([]byte("found"))
			}
		case "/check/401", "/check/401/renamed":
			{
				http.Error(w, "who are you", http.StatusUnauthorized)
			}
		case "/check/404":
			{
				http.Error(w, "unknown", http.StatusNotFound)
			}
		case "/check/500":
			{
				http.Error(w, "secret", http.StatusInternalServerError)
			}
		}
	}, `
routes:
  - match: /known
    flow: [{type: http, url: "$APP/check/404", succeedOn: [2xx, 404]}, {type: inject, status: 200, body: "${http.status(response)}"}]
  - match: /strict
    flow: [{type: http, url: "$APP/check/200", succeedOn: [404]}, {type: inject}]
  - match: /hidden
    flow: [{type: http, url: "$APP/check/401", mapStatus: {4xx: 403}}, {type: inject}]
  - match: /same
    flow: [{type: http, url: "$APP/check/401", mapStatus: {4xx: 403, 401: 401}}, {type: inject}]
  - match: /broken
    flow: [{type: http, url: "$APP/check/500", mapStatus: {500: 424}}, {type: inject}]
  - match: /gone
    flow: [{type: http, url: "http://127.0.0.1:1", mapStatus: {none: 424}}, {type: inject}]
  - match: /created
    flow: [{type: proxy, url: $APP, mapStatus: {2xx: 201}}]
  - match: /empty
    flow: [{type: proxy, url: $APP, mapStatus: {200: 204}}]
  - match: /renamed
    flow: [{type: proxy, url: $APP/check/401, mapStatus: {401: 403}}]
  - match: /inner
    flow: [{type: http, url: "$APP/check/404", succeedOn: [404], mapStatus: {404: 200}}, {type: inject, body: ok}]
  - match: /default
    flow: [{type: http, url: "http://127.0.0.1:1", mapStatus: {500: 424}}, {type: inject}]
`)
	h.expect(200, "404", "GET", "/known")
	h.expect(201, "found", "GET", "/created")
	h.expect(204, "", "GET", "/empty")
	h.expect(403, "who are you", "GET", "/renamed")
	h.expect(200, "ok", "GET", "/inner")
	h.expect(502, "", "GET", "/strict")
	h.expect(403, "", "GET", "/hidden")
	h.expect(401, "who are you", "GET", "/same")
	h.expect(424, "", "GET", "/broken")
	h.expect(424, "", "GET", "/gone")
	h.expect(502, "", "GET", "/default")
	if _, body := h.send("GET", "/broken", ""); strings.Contains(body, "secret") {
		t.Errorf("got %q", body)
	}
}
