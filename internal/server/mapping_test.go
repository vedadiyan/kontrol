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
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/vedadiyan/kontrol/internal/testenv/orders"
)

// JSON of a client can have another structure than the message of the service.
func TestProtobufMapping(t *testing.T) {
	broker := startNATS(t)
	conn, err := nats.Connect(broker)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	received := make(chan *orders.Order, 1)
	if _, err := conn.Subscribe("orders", func(m *nats.Msg) {
		order := new(orders.Order)
		unmarshal(t, m.Data, order)
		received <- order
		_ = m.Respond(marshal(t, &orders.Order{OrderId: "new", State: orders.State_STATE_OPEN, Items: []orders.Item{{Sku: "abc", Quantity: 3}, {Sku: "x"}}}))
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	h := start(t, nil, `
proto: `+ordersFile(t)+`
routes:
  - match: /orders
    flow:
      - type: vars
        set:
          order: "${message(request)}"
          states: {open: STATE_OPEN}
      - type: nats
        forward: true
        url: "`+broker+`"
        subject: orders
        request: orders.v1.Order
        response: orders.v1.Order
        mapStatus: {200: 201}
        body:
          order_id: "${vars.order.reference}"
          state: "${vars.states[vars.order.status]}"
          note: "${vars.order.comment}"
          express: "${vars.order.shipping.speed == 'fast'}"
          address: {city: "${vars.order.shipping.city}"}
          items:
            $each: "${vars.order.lines}"
            $as: line
            $where: "line.amount > 0"
            $value: {sku: "${line.product.code}", quantity: "${line.amount}"}
      - type: transform
        response:
          body:
            id: "${message(response).orderId}"
            products: {$each: "${message(response).items}", $value: "${item.sku}"}
  - match: /extra
    flow: [{type: nats, forward: true, url: "`+broker+`", subject: orders, request: orders.v1.Order, response: orders.v1.Order, ignoreUnknown: true}]
`)
	response, body := h.send("POST", "/orders", `{"reference":"r1","status":"open","secret":1,"shipping":{"speed":"fast","city":"Singapore"},
		"lines":[{"product":{"code":"abc","name":"n"},"amount":3},{"product":{"code":"none"},"amount":0}]}`, "Content-Type", "application/json")
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("got %d %s\n%s", response.StatusCode, body, h.log)
	}
	sameJSON(t, body, `{"id":"new","products":["abc","x"]}`)
	got := <-received
	if got.OrderId != "r1" || got.State != orders.State_STATE_OPEN || got.Note != nil || !got.Express || got.Address.City != "Singapore" || len(got.Items) != 1 || got.Items[0].Sku != "abc" || got.Items[0].Quantity != 3 {
		t.Errorf("got %+v", got)
	}

	response, _ = h.send("POST", "/extra", `{"orderId":"r2","unknown":{"a":1}}`, "Content-Type", "application/json")
	if got := <-received; response.StatusCode != 200 || got.OrderId != "r2" {
		t.Errorf("got %d %+v", response.StatusCode, got)
	}
}

// A service can also use JSON although its clients use protobuf.
func TestProtobufClients(t *testing.T) {
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Accept") != "application/json" {
			t.Errorf("headers %v", r.Header)
		}
		var in struct {
			Items []struct {
				Sku      string
				Quantity int
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.Items) != 1 {
			t.Errorf("got %+v, %v", in, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodHead {
			return
		}
		_, _ = fmt.Fprintf(w, `{"rollbackToken":%q,"id":"3","more":true}`, in.Items[0].Sku)
	}, `
proto: `+ordersFile(t)+`
routes:
  - match: /forward
    flow: [{type: proxy, url: $APP, request: orders.v1.Reserve, response: orders.v1.Reserved, encoding: json}]
  - match: /body
    request: orders.v1.Reserve
    flow:
      - {type: http, id: a, method: POST, url: $APP, body: {items: "${message(request).items}"}, request: orders.v1.Reserve, response: orders.v1.Reserved, encoding: json}
      - {type: inject, message: orders.v1.Reserved, body: {id: "${message(service('a')).id}", rollbackToken: "${message(response).rollbackToken}"}}
  - match: /cached
    flow:
      - {type: cache, action: get, key: same, onFail: [{type: proxy, url: $APP, request: orders.v1.Reserve, response: orders.v1.Reserved, encoding: json}, {type: cache, action: set, key: same, ttl: 1m}]}
`)
	message := &orders.Reserve{Items: []orders.Item{{Sku: "abc", Quantity: 3}}}
	for _, path := range []string{"/forward", "/body", "/cached", "/cached"} {
		response, body := h.send("POST", path, string(marshal(t, message)), "Content-Type", protobufType)
		var out orders.Reserved
		unmarshal(t, []byte(body), &out)
		if response.StatusCode != 200 || response.Header.Get("Content-Type") != protobufType || out.RollbackToken != "abc" || out.Id != 3 {
			t.Errorf("%s: got %d %v %+v\n%s", path, response.StatusCode, response.Header, out, h.log)
		}
		response, body = h.send("POST", path, `{"items":[{"sku":"abc","quantity":3}]}`, "Content-Type", "application/json")
		var fields map[string]any
		if err := json.Unmarshal([]byte(body), &fields); err != nil || response.StatusCode != 200 || fields["rollbackToken"] != "abc" || fields["id"] != "3" {
			t.Errorf("%s: got %d %q", path, response.StatusCode, body)
		}
	}
	var out orders.Reserved
	if err := grpcClient(t, h).Invoke(context.Background(), "/forward", message, &out); err != nil || out.RollbackToken != "abc" || out.Id != 3 {
		t.Errorf("gRPC: got %+v, %v", out.Id, err)
	}
	if response, _ := h.send("POST", "/forward", "\xff", "Content-Type", protobufType); response.StatusCode != http.StatusBadRequest {
		t.Errorf("broken message: got %d", response.StatusCode)
	}
	if response, _ := h.send("HEAD", "/forward", string(marshal(t, message)), "Content-Type", protobufType); response.StatusCode != 200 || response.Header.Get("Content-Type") != protobufType {
		t.Errorf("HEAD: got %d %v", response.StatusCode, response.Header)
	}
}

// The step grpc also accepts clients that use protobuf.
func TestProtobufForGRPCService(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	service := health.NewServer()
	service.SetServingStatus("payments", healthpb.HealthCheckResponse_NOT_SERVING)
	server := grpc.NewServer()
	healthpb.RegisterHealthServer(server, service)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()
	file := filepath.Join(t.TempDir(), "health.proto")
	if err := os.WriteFile(file, []byte(healthProto), 0o600); err != nil {
		t.Fatal(err)
	}
	h := start(t, nil, `
routes: [{match: /, flow: [{type: grpc, forward: true, address: "`+listener.Addr().String()+`", call: grpc.health.v1.Health/Check, proto: `+file+`, mapStatus: {200: 202}}]}]
`)
	// This is service: payments, and the answer is status: NOT_SERVING.
	response, body := h.send("POST", "/", "\x0a\x08payments", "Content-Type", protobufType)
	if response.StatusCode != http.StatusAccepted || body != "\x08\x02" {
		t.Errorf("got %d %q", response.StatusCode, body)
	}
	conn, err := grpc.NewClient(strings.TrimPrefix(h.url, "http://"), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if got, err := healthpb.NewHealthClient(conn).Check(context.Background(), &healthpb.HealthCheckRequest{Service: "payments"}); err != nil || got.Status != healthpb.HealthCheckResponse_NOT_SERVING {
		t.Errorf("got %v, %v", got, err)
	}
}

// Mistakes that are only known when a request arrives are the fault of the client or
// of the service, but never look like a success.
func TestMappingErrors(t *testing.T) {
	h := start(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"text"}`))
	}, `
proto: `+ordersFile(t)+`
routes:
  - match: /list
    flow: [{type: proxy, url: $APP, request: orders.v1.Reserve, body: {items: {$each: "${message(request).items}", $value: {sku: a}}}}]
  - match: /field
    flow: [{type: proxy, url: $APP, request: orders.v1.Reserve, body: "${message(request)}"}]
  - match: /text
    flow: [{type: proxy, url: $APP, request: orders.v1.Reserve, body: "${header('X')}"}]
  - match: /answer
    flow: [{type: proxy, url: $APP, response: orders.v1.Reserved, encoding: json}]
`)
	h.expect(400, "", "POST", "/list", "Content-Type", "application/json")
	for path, test := range map[string]struct {
		body   string
		status int
	}{
		"/list":   {`{"items":1}`, 400},
		"/field":  {`{"other":1}`, 400},
		"/text":   {`{}`, 502},
		"/answer": {``, 502},
	} {
		if response, body := h.send("POST", path, test.body, "Content-Type", "application/json", "Accept", protobufType); response.StatusCode != test.status {
			t.Errorf("%s: got %d %q", path, response.StatusCode, body)
		}
	}
}
