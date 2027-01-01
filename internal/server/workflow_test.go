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
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/vedadiyan/vapor"
	vaporgrpc "github.com/vedadiyan/vapor/grpc"
	vapornats "github.com/vedadiyan/vapor/nats"
	vaporws "github.com/vedadiyan/vapor/websocket"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/vedadiyan/kontrol/internal/filters/parallel"
	"github.com/vedadiyan/kontrol/internal/pipeline"
)

// calls collects what services have received.
type calls struct {
	mut  sync.Mutex
	list []string
}

func (c *calls) add(format string, args ...any) {
	c.mut.Lock()
	defer c.mut.Unlock()
	c.list = append(c.list, fmt.Sprintf(format, args...))
}

func (c *calls) take() []string {
	c.mut.Lock()
	defer c.mut.Unlock()
	out := c.list
	c.list = nil
	return out
}

// startNATS starts a NATS server.
func startNATS(t *testing.T) string {
	t.Helper()
	srv, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, JetStream: true, StoreDir: t.TempDir(), NoSigs: true, NoLog: true})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(10 * time.Second) {
		t.Fatal("NATS did not start")
	}
	t.Cleanup(srv.Shutdown)
	return srv.ClientURL()
}

func freeAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
}

// startVapor starts a service of vapor that checks a token.
func startVapor(t *testing.T, server vapor.Server, address string, pattern vapor.Pattern) {
	t.Helper()
	err := server.HandleFunc(pattern, func(r vapor.Request) vapor.Response {
		body, _ := io.ReadAll(r.Content())
		header := func(name string) string {
			for key, values := range r.Headers() {
				if strings.EqualFold(key, name) {
					return strings.Join(values, ",")
				}
			}
			return ""
		}
		if header("Authorization") != "good" {
			return vapor.NewResponse(http.StatusUnauthorized, vapor.WithContent([]byte("who are you")))
		}
		return vapor.NewResponse(http.StatusCreated,
			vapor.WithHeaders(vapor.KeyValue{"X-User": {"ann"}, "Content-Type": {"text/plain"}}),
			vapor.WithContent(fmt.Appendf(nil, "%s %s %s %s", r.Method(), r.Subject(), r.QueryString(), body)))
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Listen(address); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Shutdown() })
}

// An authentication service can be reached in every way. Kontrol only acts on its
// answer.
func TestAuthenticationServices(t *testing.T) {
	broker := startNATS(t)
	startVapor(t, vapornats.New(), broker, "/auth/check")
	socket, rpc := freeAddress(t), freeAddress(t)
	startVapor(t, vaporws.New(), socket, "/auth/check")
	startVapor(t, vaporgrpc.New(), rpc, "/auth.Auth/Check")

	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "app %s %s", r.Header.Get("X-User"), body)
	}, `
flows:
  app:
    - type: transform
      request: {headers: {set: {X-User: "${http.header(service('auth'), 'X-User')}"}}}
    - {type: proxy, url: $APP}
routes:
  - match: /nats
    flow: [{type: nats, id: auth, url: "`+broker+`", subject: auth.check}, {type: flow, use: app}]
  - match: /websocket
    flow: [{type: websocket, id: auth, format: vapor, url: "ws://`+socket+`", subject: /auth/check}, {type: flow, use: app}]
  - match: /grpc
    flow: [{type: grpc, id: auth, address: "`+rpc+`", call: auth.Auth/Check}, {type: flow, use: app}]
`)
	for _, path := range []string{"/nats", "/websocket", "/grpc"} {
		response, body := h.send("POST", path, "data", "Authorization", "good", "X-User", "root", "Nats-Msg-Id", "1", "Grpc-Timeout", "1n", "Sec-Websocket-Key", "x", "Origin", "http://evil")
		if response.StatusCode != 200 || body != "app ann data" {
			t.Errorf("%s: got %d %q", path, response.StatusCode, body)
		}
		if response, body := h.send("POST", path, "data", "Authorization", "bad"); response.StatusCode != 401 || strings.Contains(body, "app") {
			t.Errorf("%s: bad token: got %d %q", path, response.StatusCode, body)
		}
	}
}

func TestForwardToServices(t *testing.T) {
	broker := startNATS(t)
	startVapor(t, vapornats.New(), broker, "/users/:id")
	socket, rpc := freeAddress(t), freeAddress(t)
	startVapor(t, vaporws.New(), socket, "/ws/:id")
	startVapor(t, vaporgrpc.New(), rpc, "/svc.S/Do")
	h := start(t, nil, `
routes:
  - match: /users/{id}
    flow: [{type: nats, forward: true, url: "`+broker+`"}]
  - match: /tenant/{id}
    flow: [{type: nats, forward: true, url: "`+broker+`", subject: "users.${param('id')}"}]
  - match: /ws/{id}
    flow: [{type: websocket, forward: true, format: vapor, url: "ws://`+socket+`"}]
  - match: /segment/{id}
    flow: [{type: websocket, forward: true, format: vapor, url: "ws://`+socket+`", subject: "/ws/${param('id')}"}]
  - match: /grpc
    flow: [{type: grpc, forward: true, address: "`+rpc+`", call: svc.S/Do}]
  - match: /nobody
    flow: [{type: nats, forward: true, url: "`+broker+`", subject: nobody}]
  - match: /reserved/{path...}
    flow: [{type: transform, request: {path: "/$SYS/x"}}, {type: nats, forward: true, url: "`+broker+`"}]
  - match: /down
    flow: [{type: nats, forward: true, url: "nats://127.0.0.1:1", subject: a, timeout: 1s}]
  - match: /wsdown
    flow: [{type: websocket, forward: true, url: "ws://127.0.0.1:1"}]
  - match: /grpcdown
    flow: [{type: grpc, forward: true, address: "127.0.0.1:1", call: a/b}]
`)
	for _, test := range []struct {
		path, body string
		status     int
	}{
		{"/users/42?a=1", "PUT users.42 a=1 data", 201},
		{"/tenant/42", "PUT users.42  data", 201},
		{"/ws/42?a=1", "PUT /ws/42 a=1 data", 201},
		{"/segment/42", "PUT /ws/42  data", 201},
		{"/grpc", "PUT /svc.S/Do  data", 200},
		// A value must not lead to another subject.
		{"/users/42.admin", "", 400},
		{"/users/*", "", 400},
		{"/users/%3E", "", 400},
		{"/tenant/a.b", "", 400},
		{"/reserved/x", "", 400},
		{"/nobody", "", 503},
		{"/down", "", 503},
		{"/wsdown", "", 502},
		{"/grpcdown", "", 503},
	} {
		response, body := h.send("PUT", test.path, "data", "Authorization", "good")
		if test.path == "/grpc" {
			// vapor reads the method from the metadata.
			test.body, test.status = strings.TrimPrefix(test.body, "PUT"), response.StatusCode
		}
		if response.StatusCode != test.status || test.body != "" && body != test.body {
			t.Errorf("%s: got %d %q", test.path, response.StatusCode, body)
		}
	}
}

func TestNATSModes(t *testing.T) {
	broker := startNATS(t)
	conn, err := nats.Connect(broker)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	stream, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.CreateStream(context.Background(), jetstream.StreamConfig{Name: "EVENTS", Subjects: []string{"events.>"}}); err != nil {
		t.Fatal(err)
	}
	received := make(chan *nats.Msg, 10)
	if _, err := conn.ChanSubscribe("plain", received); err != nil {
		t.Fatal(err)
	}
	reply := func(subject string, message *nats.Msg) {
		if _, err := conn.Subscribe(subject, func(m *nats.Msg) { _ = m.RespondMsg(message) }); err != nil {
			t.Fatal(err)
		}
	}
	reply("micro", &nats.Msg{Header: nats.Header{"Nats-Service-Error-Code": {"404"}, "Nats-Service-Error": {"x"}}})
	reply("strange", &nats.Msg{Header: nats.Header{"X-Status": {"abc"}}})
	reply("odd", &nats.Msg{Header: nats.Header{"Nats-Service-Error-Code": {"200"}}})
	reply("json", &nats.Msg{Data: []byte("{}")})
	reply("html", &nats.Msg{Data: []byte("<script>")})
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	route := func(name string, extra string) string {
		return "\n  - {match: /" + name + ", flow: [{type: nats, forward: true, url: '" + broker + "', subject: '" + name + "'" + extra + "}]}"
	}
	h := start(t, nil, "routes:"+route("plain", ", mode: publish, body: {id: 5}, headers: {X-A: b}")+route("events.a", ", mode: jetstream")+route("nostream", ", mode: jetstream, timeout: 1s")+
		route("micro", "")+route("strange", "")+route("odd", "")+route("json", "")+route("html", ""))
	for path, status := range map[string]int{"/plain": 202, "/events.a": 202, "/nostream": 503, "/micro": 404, "/strange": 502, "/odd": 502} {
		h.expect(status, "", "GET", path)
	}
	if message := <-received; string(message.Data) != `{"id":5}` || message.Header.Get("X-A") != "b" || message.Header.Get("X-Method") != "GET" {
		t.Errorf("got %s, %v", message.Data, message.Header)
	}
	for path, want := range map[string]string{"/json": "application/json", "/html": "application/octet-stream"} {
		if response, _ := h.send("GET", path, ""); response.Header.Get("Content-Type") != want {
			t.Errorf("%s: got %v", path, response.Header)
		}
	}
}

// A subject that nobody answers in time leads to the status for a timeout.
func TestServiceTimeouts(t *testing.T) {
	broker := startNATS(t)
	conn, err := nats.Connect(broker)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Subscribe("slow", func(*nats.Msg) {}); err != nil {
		t.Fatal(err)
	}
	_ = conn.Flush()
	upgrader := websocket.Upgrader{}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err == nil {
			_, _, _ = conn.ReadMessage()
			_, _, _ = conn.ReadMessage()
		}
	}))
	defer backend.Close()
	h := start(t, nil, `
routes:
  - {match: /nats, flow: [{type: nats, forward: true, url: "`+broker+`", subject: slow, timeout: 50ms}]}
  - {match: /ws, flow: [{type: websocket, forward: true, url: "ws`+strings.TrimPrefix(backend.URL, "http")+`", timeout: 50ms}]}
`)
	h.expect(504, "Gateway Timeout", "GET", "/nats")
	h.expect(504, "Gateway Timeout", "GET", "/ws")
}

func TestRawWebSocket(t *testing.T) {
	upgrader := websocket.Upgrader{}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/refuse":
			{
				w.WriteHeader(http.StatusForbidden)
				return
			}
		case "/plain":
			{
				return
			}
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		kind, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		switch r.URL.Path {
		case "/close":
			{
				return
			}
		case "/large":
			{
				data = make([]byte, 2000)
			}
		case "/other":
			{
				_ = conn.WriteMessage(kind, []byte(`{"id":"x","status":200}`))
				data = []byte(`{"id":` + strings.Split(strings.SplitAfter(string(data), `"id":`)[1], ",")[0] + `,"status":7}`)
			}
		}
		_ = conn.WriteMessage(kind, append([]byte(fmt.Sprint(kind)), data...)[map[bool]int{true: 1}[r.URL.Path == "/other"]:])
	}))
	defer backend.Close()
	address := "ws" + strings.TrimPrefix(backend.URL, "http")
	h := start(t, nil, `
bufferBytes: 1000
routes:
  - {match: "/{$}", flow: [{type: websocket, forward: true, url: "`+address+`"}]}
  - {match: /refuse, flow: [{type: websocket, forward: true, url: "`+address+`/refuse"}]}
  - {match: /plain, flow: [{type: websocket, forward: true, url: "`+address+`/plain"}]}
  - {match: /close, flow: [{type: websocket, forward: true, url: "`+address+`/close"}]}
  - {match: /large, flow: [{type: websocket, forward: true, url: "`+address+`/large"}]}
  - {match: /other, flow: [{type: websocket, forward: true, format: vapor, url: "`+address+`/other"}]}
  - {match: /text, flow: [{type: websocket, forward: true, format: vapor, url: "`+address+`/"}]}
`)
	for _, test := range []struct {
		path, send, body string
		status           int
	}{
		{"/", "text", "1text", 200}, {"/", "\xff", "2\xff", 200}, {"/refuse", "", "", 403}, {"/plain", "", "", 502},
		{"/close", "", "", 502}, {"/large", "", "", 502}, {"/other", "", "", 502}, {"/text", "", "", 502},
	} {
		response, body := h.send("POST", test.path, test.send)
		if response.StatusCode != test.status || test.body != "" && body != test.body {
			t.Errorf("%s: got %d %q", test.path, response.StatusCode, body)
		}
	}
}

// healthProto is a part of the file of the health service.
const healthProto = `syntax = "proto3";
package grpc.health.v1;
message HealthCheckRequest { string service = 1; }
message HealthCheckResponse {
  enum ServingStatus { UNKNOWN = 0; SERVING = 1; NOT_SERVING = 2; SERVICE_UNKNOWN = 3; }
  ServingStatus status = 1;
}
service Health {
  rpc Check(HealthCheckRequest) returns (HealthCheckResponse);
  rpc Watch(HealthCheckRequest) returns (stream HealthCheckResponse);
}`

func TestGRPC(t *testing.T) {
	file := filepath.Join(t.TempDir(), "health.proto")
	if err := os.WriteFile(file, []byte(healthProto), 0o600); err != nil {
		t.Fatal(err)
	}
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

	h := start(t, nil, `
routes:
  - match: /
    flow: [{type: grpc, forward: true, address: "`+listener.Addr().String()+`", call: grpc.health.v1.Health/Check, proto: `+file+`}]
  - match: /check
    flow:
      - {type: grpc, id: health, address: "`+listener.Addr().String()+`", call: grpc.health.v1.Health/Check, proto: `+file+`, body: {service: "${query('s')}"}}
      - {type: inspector, rule: "json.parse(http.body(service('health'))).status == 'SERVING'", status: 503}
      - {type: inject, body: healthy}
`)
	for _, test := range []struct {
		body, want string
		status     int
	}{
		{"", `{"status":"SERVING"}`, 200},
		{`{"service":"payments"}`, `{"status":"NOT_SERVING"}`, 200},
		{`{"service":"x"}`, `{"code":"NotFound","message":"unknown service"}`, 404},
		{`{"unknown":1}`, "Bad Request", 400},
		{`{`, "Bad Request", 400},
	} {
		response, body := h.send("POST", "/", test.body)
		if response.StatusCode != test.status || strings.ReplaceAll(strings.TrimSpace(body), " ", "") != strings.ReplaceAll(test.want, " ", "") {
			t.Errorf("%s: got %d %q", test.body, response.StatusCode, body)
		}
	}
	h.expect(200, "healthy", "GET", "/check?s=")
	h.expect(503, "", "GET", "/check?s=payments")
	h.expect(404, "", "GET", "/check?s=x")
}

func TestTransform(t *testing.T) {
	var encoding atomic.Value
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		encoding.Store(r.Header.Get("Accept-Encoding"))
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/gzip" {
			w.Header().Set("Content-Encoding", "gzip")
		}
		w.Header().Set("X-Seen", fmt.Sprintf("%s %s %s %d", r.Method, r.RequestURI, r.Header.Get("Content-Type"), r.ContentLength))
		w.Header().Set("Etag", "old")
		if len(body) == 0 {
			body = []byte(`{"password":"p","user":{"name":"ann","secret":1},"list":[{"secret":1,"a":2}],"id":12345678901234567890}`)
		}
		_, _ = w.Write(body)
	}, `
routes:
  - match: /body/{id}
    flow:
      - type: transform
        request:
          method: put
          path: /v2/${param('id')}
          query: {a: "", b: "x&y ${query('a')}"}
          body: {id: "${json.parse(body()).id}", text: "id ${param('id')}", list: [1, true, null, "${query('a') == '1'}"]}
      - {type: proxy, url: $APP}
  - match: /fields
    flow:
      - type: transform
        request: {fields: {rename: {old: new.name, none: x}, remove: [password, a.b], set: {user.id: "${1 + 1}", text: "a\"b<"}}}
      - {type: proxy, url: $APP}
  - match: /response
    flow:
      - {type: proxy, url: $APP}
      - type: transform
        response:
          status: 202
          headers: {set: {X-New: "${http.status(response)}"}}
          fields: {remove: [password, user.secret, list.secret], set: {ok: true}}
  - match: /replaced
    flow: [{type: proxy, url: $APP}, {type: transform, response: {body: {name: "${json.parse(http.body(response)).user.name}"}}}]
  - match: /gzip
    flow: [{type: proxy, url: $APP}, {type: transform, response: {fields: {remove: [a]}}}]
  - match: /early
    flow: [{type: transform, response: {status: 200}}, {type: proxy, url: $APP}]
  - match: /through
    flow: [{type: proxy, url: $APP}]
  - match: /inspect
    flow: [{type: inspector, rule: "not string.contains(body(), 'evil')"}, {type: proxy, url: $APP}]
`)
	response, body := h.send("POST", "/body/a%20b?a=1&c=3", `{"id": 7}`)
	if want := `{"id":7,"list":[1,true,null,true],"text":"id a b"}`; body != want {
		t.Errorf("got %s, want %s", body, want)
	}
	if got, want := response.Header.Get("X-Seen"), fmt.Sprintf("PUT /v2/a%%20b?b=x%%26y+1&c=3 application/json %d", len(body)); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	for _, path := range []string{"/body/..", "/body/a%2Fb", "/body/a?x"} {
		if response, _ := h.send("POST", path, "{"); response.StatusCode < 400 {
			t.Errorf("%s: got %d", path, response.StatusCode)
		}
	}

	_, body = h.send("POST", "/fields", `{"old":12345678901234567890,"password":"p","a":{"b":1,"c":2},"user":{"name":"ann"}}`)
	if want := `{"a":{"c":2},"new":{"name":12345678901234567890},"text":"a\"b<","user":{"id":2,"name":"ann"}}`; body != want {
		t.Errorf("got %s, want %s", body, want)
	}
	for _, text := range []string{"", "[]", "null", "x", "{} {}", `{"user":1}`} {
		if response, _ := h.send("POST", "/fields", text); response.StatusCode < 400 {
			t.Errorf("%s: got %d", text, response.StatusCode)
		}
	}

	response, body = h.send("GET", "/response", "", "Accept-Encoding", "gzip")
	if want := `{"id":12345678901234567890,"list":[{"a":2}],"ok":true,"user":{"name":"ann"}}`; body != want || response.StatusCode != 202 || response.Header.Get("X-New") != "200" || response.Header.Get("Etag") != "" {
		t.Errorf("got %d %s %v", response.StatusCode, body, response.Header)
	}
	if encoding.Load() != "" {
		t.Errorf("a compressed answer was requested: %v", encoding.Load())
	}
	h.expect(200, `{"name":"ann"}`, "GET", "/replaced")
	h.expect(502, "", "GET", "/gzip")
	h.expect(500, "", "GET", "/early")
	if h.expect(200, "", "GET", "/through", "Accept-Encoding", "gzip"); encoding.Load() != "gzip" {
		t.Error("compression was turned off without a reason")
	}

	// Compression must not hide a body from a rule.
	compressed := new(strings.Builder)
	writer := gzip.NewWriter(compressed)
	_, _ = writer.Write([]byte("evil"))
	_ = writer.Close()
	if response, _ := h.send("POST", "/inspect", compressed.String(), "Content-Encoding", "gzip"); response.StatusCode < 400 {
		t.Errorf("compressed body: got %d", response.StatusCode)
	}
}

func TestConditions(t *testing.T) {
	h := start(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, r.URL.Path, r.Header.Get("X-A")) }, `
flows:
  mark: [{type: transform, request: {headers: {add: {X-A: a}}}}, {type: transform, request: {headers: {set: {X-A: "${header('X-A')}b"}}}}]
routes:
  - match: /{version}
    flow:
      - {type: flow, use: mark, when: "query('mark') == '1'"}
      - {type: proxy, url: $APP/one, when: "param('version') == '1'"}
      - {type: proxy, url: $APP/two, when: "param('version') == '2'"}
      - {type: term, when: "param('version') == '2'"}
      - {type: transform, when: "param('version') == '1'", response: {headers: {set: {X-End: "1"}}}}
  - match: /broken
    flow: [{type: inspector, rule: "false", when: "header(1, 2)"}, {type: proxy, url: $APP}]
  - match: /failure
    flow:
      - {type: inspector, rule: "false", onFail: [{type: inject, status: 418, when: "query('a') == '1'"}, {type: fail, when: "query('a') == '2'"}]}
      - {type: proxy, url: $APP}
`)
	h.expect(200, "/one/1", "GET", "/1")
	h.expect(200, "/two/2ab", "GET", "/2?mark=1")
	h.expect(500, "", "GET", "/3")
	h.expect(500, "", "GET", "/broken")
	h.expect(418, "", "GET", "/failure?a=1")
	h.expect(403, "", "GET", "/failure?a=2")
	h.expect(403, "", "GET", "/failure")
}

func TestParallel(t *testing.T) {
	var running, most atomic.Int32
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		if n := running.Add(1); n > most.Load() {
			most.Store(n)
		}
		time.Sleep(30 * time.Millisecond)
		defer running.Add(-1)
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/bad" {
			w.WriteHeader(http.StatusConflict)
			return
		}
		fmt.Fprintf(w, `{"path":%q,"a":%q,"body":%q}`, r.URL.Path, r.Header.Get("X-A"), body)
	}, `
routes:
  - match: /ok
    flow:
      - type: parallel
        flows:
          - [{type: transform, request: {headers: {set: {X-A: "1"}}}}, {type: http, id: user, url: $APP/user, sendBody: true, vars: {user: "${json.parse(http.body(response)).path}"}}]
          - [{type: transform, request: {headers: {set: {X-A: "2"}}}}, {type: http, id: stock, url: $APP/stock, sendBody: true}]
      - type: inject
        body: {user: "${vars.user}", first: "${json.parse(http.body(service('user')))}", second: "${json.parse(http.body(service('stock')))}", a: "${header('X-A')}"}
  - match: /bad
    flow: [{type: parallel, flows: [[{type: http, url: $APP/user}], [{type: http, url: $APP/bad}]]}, {type: inject}]
`)
	response, body := h.send("POST", "/ok", "data")
	if want := `{"a":"","first":{"a":"1","body":"data","path":"/user"},"second":{"a":"2","body":"data","path":"/stock"},"user":"/user"}`; body != want || response.StatusCode != 200 {
		t.Errorf("got %d %s", response.StatusCode, body)
	}
	if most.Load() != 2 {
		t.Errorf("%d calls ran at the same time", most.Load())
	}
	h.expect(409, "", "GET", "/bad")
}

// The answer of an internal service must never reach the client by accident.
func TestInternalAnswer(t *testing.T) {
	h := start(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, r.URL.Path) }, `
routes:
  - match: /none
    flow: [{type: http, url: $APP/secret}, {type: proxy, url: $APP/app, when: "false"}]
  - match: /after
    flow: [{type: proxy, url: $APP/app}, {type: http, url: $APP/secret}]
`)
	h.expect(500, "Internal Server Error", "GET", "/none")
	h.expect(200, "/app/after", "GET", "/after")
}

const saga = `
store: {type: memory}
rollback: {attempts: 3, interval: 1ms}
routes:
  - match: POST /orders
    flow:
      - type: vars
        set: {order: "${json.parse(body()).id}", key: "${uuid()}"}
      - type: http
        id: stock
        url: $APP/stock
        body: {order: "${vars.order}"}
        vars: {stock: "${json.parse(http.body(response)).token}"}
        rollback:
          - {type: http, method: DELETE, url: $APP/stock, body: {token: "${vars.stock}", order: "${vars.order}"}}
      - type: http
        id: payment
        url: $APP/payment
        rollbackUnknown: true
        timeout: 200ms
        vars: {payment: "${json.parse(http.body(response)).token}"}
        rollback:
          - {type: http, method: DELETE, url: $APP/payment, body: {token: "${vars.payment}", status: "${http.status(response)}"}}
      - type: http
        id: shipping
        url: $APP/shipping
        onFail:
          - {type: inject, status: 409, body: {error: "no shipping"}, when: "query('handled') == '1'"}
          - {type: inject, status: 200, body: accepted, when: "query('handled') == '2'"}
          - {type: rollback, when: "query('handled') == '3'"}
          - {type: inject, status: 200, body: undone, when: "query('handled') == '3'"}
      - {type: inject, status: 201, body: {order: "${vars.order}"}, when: "query('handled') != '2' and query('handled') != '3'"}
`

func TestSaga(t *testing.T) {
	log := new(calls)
	var broken, deletes sync.Map
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		name := strings.TrimPrefix(r.URL.Path, "/")
		if r.Method == http.MethodDelete {
			if left, ok := deletes.Load(name); ok && left.(int) > 0 {
				deletes.Store(name, left.(int)-1)
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			log.add("undo %s %s", name, body)
			return
		}
		log.add("do %s", name)
		if status, ok := broken.Load(name); ok {
			switch status := status.(type) {
			case int:
				{
					w.WriteHeader(status)
				}
			case string:
				{
					_, _ = io.WriteString(w, status)
				}
			default:
				{
					select {
					case <-r.Context().Done():
					case <-time.After(time.Second):
					}
				}
			}
			return
		}
		fmt.Fprintf(w, `{"token":"t-%s"}`, name)
	}, saga)

	undoStock := `undo stock {"order":7,"token":"t-stock"}`
	undoPayment := `undo payment {"status":200,"token":"t-payment"}`
	all := []string{"do stock", "do payment", "do shipping"}
	for name, test := range map[string]struct {
		query   string
		service string
		problem any
		status  int
		want    []string
	}{
		"success":          {"", "", nil, 201, all},
		"last one fails":   {"", "shipping", 500, 502, append(slices.Clone(all), undoPayment, undoStock)},
		"refused":          {"", "shipping", 422, 422, append(slices.Clone(all), undoPayment, undoStock)},
		"handled":          {"?handled=1", "shipping", 500, 409, append(slices.Clone(all), undoPayment, undoStock)},
		"recovered":        {"?handled=2", "shipping", 500, 200, all},
		"undone on demand": {"?handled=3", "shipping", 500, 200, append(slices.Clone(all), undoPayment, undoStock)},
		"first one fails":  {"", "stock", 500, 502, []string{"do stock"}},
		"middle one fails": {"", "payment", 500, 502, []string{"do stock", "do payment", undoStock}},
		"no answer":        {"", "payment", struct{}{}, 504, []string{"do stock", "do payment", undoStock}},
		"no token":         {"", "payment", `{}`, 502, []string{"do stock", "do payment", undoStock}},
	} {
		broken.Clear()
		if test.service != "" {
			broken.Store(test.service, test.problem)
		}
		response, body := h.send("POST", "/orders"+test.query, `{"id":7}`)
		if response.StatusCode != test.status {
			t.Errorf("%s: got %d %q", name, response.StatusCode, body)
		}
		var got []string
		waitFor(t, func() bool { got = append(got, log.take()...); return len(got) >= len(test.want) })
		time.Sleep(20 * time.Millisecond)
		if got = append(got, log.take()...); name == "no answer" || name == "no token" {
			// The payment is undone too, but without a token.
			got = slices.DeleteFunc(got, func(text string) bool { return strings.HasPrefix(text, "undo payment") })
		}
		if !slices.Equal(got, test.want) {
			t.Errorf("%s:\n got %q\nwant %q", name, got, test.want)
		}
	}

	// A rollback is repeated, and a failed one does not stop the others.
	broken.Clear()
	broken.Store("shipping", 500)
	deletes.Store("payment", 2)
	h.send("POST", "/orders", `{"id":7}`)
	waitFor(t, func() bool { return strings.Contains(strings.Join(log.take(), " "), undoPayment) })
	deletes.Store("payment", 100)
	h.send("POST", "/orders", `{"id":7}`)
	waitFor(t, func() bool { return strings.Contains(h.log.String(), "failed after 3 attempts") })
	waitFor(t, func() bool { return strings.Contains(strings.Join(log.take(), " "), undoStock) })
}

// The client can be gone when the rollbacks start, and Kontrol can be shutting down.
func TestSagaWithoutClient(t *testing.T) {
	log := new(calls)
	reached := make(chan struct{})
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete:
			{
				time.Sleep(50 * time.Millisecond)
				body, _ := io.ReadAll(r.Body)
				log.add("undo %s", body)
			}
		case r.URL.Path == "/first":
			{
				fmt.Fprint(w, `{"token":"a"}`)
			}
		default:
			{
				close(reached)
				<-r.Context().Done()
			}
		}
	}, `
store: {type: memory}
routes:
  - match: /
    flow:
      - type: http
        url: $APP/first
        rollback: [{type: http, method: DELETE, url: $APP/first, body: "${json.parse(http.body(response)).token}"}]
      - {type: proxy, url: $APP/second}
`)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-reached
		cancel()
	}()
	request, _ := http.NewRequestWithContext(ctx, "GET", h.url, nil)
	if _, err := http.DefaultClient.Do(request); err == nil {
		t.Fatal("request was not cancelled")
	}
	if err := h.server.Shutdown(); err != nil {
		t.Fatal(err)
	}
	if got := log.take(); !slices.Equal(got, []string{"undo a"}) {
		t.Errorf("got %q", got)
	}
}

// Requests that are running continue with the connections of the old configuration.
func TestReloadWithServices(t *testing.T) {
	broker := startNATS(t)
	conn, err := nats.Connect(broker)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	started := make(chan struct{})
	if _, err := conn.Subscribe("slow", func(m *nats.Msg) {
		close(started)
		time.Sleep(300 * time.Millisecond)
		_ = m.Respond([]byte("done"))
	}); err != nil {
		t.Fatal(err)
	}
	_ = conn.Flush()
	h := start(t, nil, `routes: [{match: /, flow: [{type: nats, forward: true, url: "`+broker+`", subject: slow}]}]`)
	result := make(chan string)
	go func() {
		_, body := h.send("GET", "/", "")
		result <- body
	}()
	<-started
	cfg, built := build(t, "routes: [{match: /, flow: [{type: inject, body: new}]}]", slog.Default())
	if err := h.server.Use(cfg, built); err != nil {
		t.Fatal(err)
	}
	h.expect(200, "new", "GET", "/")
	if body := <-result; body != "done" {
		t.Errorf("running request: got %q", body)
	}
}

func TestRollbackFlow(t *testing.T) {
	var left atomic.Int32
	left.Store(2)
	log := new(calls)
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/undo" && left.Add(-1) >= 0 || r.URL.Path == "/fail" || r.URL.Path == "/dead" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		log.add("%s", r.URL.Path)
	}, `
store: {type: memory}
rollback: {attempts: 1}
flows:
  undo: [{type: http, url: $APP/undo, onFail: [{type: retry, max: 2, interval: 1ms}]}]
  dead: [{type: http, url: $APP/dead, onFail: [{type: retry, max: 1, interval: 1ms, methods: [POST], onFail: [{type: http, url: $APP/letter}, {type: term}]}]}]
routes:
  - match: "POST /{$}"
    flow:
      - {type: http, url: $APP/a, rollback: [{type: flow, use: undo}]}
      - {type: http, url: $APP/b, rollback: [{type: flow, use: dead}]}
      - {type: http, url: $APP/fail}
      - {type: inject}
  - match: /background
    flow: [{type: background, flow: [{type: http, url: $APP/a, rollback: [{type: http, url: $APP/letter}]}, {type: http, url: $APP/fail}]}, {type: inject}]
`)
	h.expect(502, "", "POST", "/")
	waitFor(t, func() bool { return strings.Count(h.log.String(), `"rolled back"`) == 2 })
	if got := log.take(); !slices.Equal(got, []string{"/a", "/b", "/letter", "/undo"}) {
		t.Errorf("got %q", got)
	}
	h.expect(200, "", "GET", "/background")
	waitFor(t, func() bool { return strings.Count(h.log.String(), `"rolled back"`) == 3 })
}

// panicFilter is a filter that panics.
type panicFilter struct{}

func (panicFilter) Do(context.Context, pipeline.ResponseNode, *http.Request) error { panic("test") }
func (panicFilter) Id() string                                                     { return "broken" }

// A panic must not end the process, and it is a failure like every other one.
func TestPanic(t *testing.T) {
	h := start(t, func(http.ResponseWriter, *http.Request) {}, `
store: {type: memory}
routes:
  - match: /
    flow: [{type: http, url: $APP, rollback: [{type: log, message: undone}]}, {type: inject}]
`)
	broken := panicFilter{}
	cfg, built := build(t, `store: {type: memory}
routes: [{match: /, flow: [{type: http, url: "`+h.url+`", rollback: [{type: log, message: undone}]}, {type: inject}]}]`, slog.New(slog.NewJSONHandler(h.log, nil)))
	built.Routes[0].Filter.(interface {
		OnNext(pipeline.Filter) pipeline.Filter
	}).OnNext(parallel.New("p", false, broken))
	cfg2, built2 := build(t, "routes: [{match: /, flow: [{type: inject}]}]", slog.Default())
	built2.Routes[0].Filter = broken
	backend := start(t, nil, "routes: [{match: /, flow: [{type: inject}]}]")
	if err := backend.server.Use(cfg2, built2); err != nil {
		t.Fatal(err)
	}
	backend.expect(500, "Internal Server Error", "GET", "/")
	if !strings.Contains(backend.log.String(), "request panicked") {
		t.Error("panic is not in the log")
	}

	other := start(t, nil, "routes: [{match: /, flow: [{type: inject}]}]")
	if err := other.server.Use(cfg, built); err != nil {
		t.Fatal(err)
	}
	other.expect(500, "", "GET", "/")
	waitFor(t, func() bool { return strings.Contains(other.log.String(), "rolled back") })
}
