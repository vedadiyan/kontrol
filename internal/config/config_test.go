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

package config

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vedadiyan/kontrol/internal/filters/cache"
	"github.com/vedadiyan/kontrol/internal/filters/service"
)

func resources() *Resources {
	return &Resources{Cache: cache.NewMemory(1000), Logger: slog.New(slog.DiscardHandler)}
}

func TestDefaults(t *testing.T) {
	cfg, err := Parse([]byte("routes: [{match: /, flow: [{type: inject}]}]\nlisten: {idleTimeout: 5s}"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen.Address != ":8080" || cfg.Admin.Address != ":9901" || cfg.Listen.IdleTimeout != 5*time.Second || cfg.Listen.ReadHeaderTimeout != 10*time.Second || !cfg.Log.Access || cfg.Shutdown.Delay != 5*time.Second {
		t.Errorf("got %+v", cfg)
	}
	other := *cfg
	if !cfg.SameProcess(&other) {
		t.Error("the same configuration is different")
	}
	other.Listen.MaxRequests = 1
	if cfg.SameProcess(&other) {
		t.Error("a different port is the same")
	}
}

func TestSubstitution(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte("from file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KONTROL_LEVEL", "debug")
	t.Setenv("KONTROL_TIME", "7s")
	t.Setenv("KONTROL_LIST", "a, b: [c]\n- d")
	cfg, err := Parse([]byte(`
log: {level: $(KONTROL_LEVEL)}
reload: $(KONTROL_TIME)
flows:
  "$(KONTROL_LIST)": [{type: inject}]
routes:
  - {name: "$(file:` + path + `)", match: ["/$$(x)", /b], flow: [{type: inject, body: "$(KONTROL_LEVEL) ${1} $(KONTROL_LEVEL)"}]}
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Log.Level != "debug" || cfg.Reload != 7*time.Second || cfg.Flows["a, b: [c]\n- d"] == nil || cfg.Routes[0].Name != "from file" || cfg.Routes[0].Match[0] != "/$(x)" {
		t.Errorf("got %+v", cfg)
	}
	for _, text := range []string{"$(KONTROL_MISSING)", "$(open", "$(file:/missing)"} {
		if _, err := Parse([]byte("a: 1\nb: '" + text + "'")); err == nil || !strings.Contains(err.Error(), "line 2") {
			t.Errorf("%s: got %v", text, err)
		}
	}
}

func TestInvalid(t *testing.T) {
	const route = "\nroutes: [{match: /, flow: [{type: inject}]}]"
	for text, want := range map[string]string{
		"":                                  "empty",
		"[":                                 "yaml",
		"- a":                               "cannot unmarshal",
		"lisen: {}" + route:                 "lisen",
		"listen: {adress: a}" + route:       "adress",
		"listen: {address: ''}" + route:     "listen.address",
		"admin: {address: ''}" + route:      "admin.address",
		"admin: {address: ':8080'}" + route: "must differ",
		"listen: {readHeaderTimeout: 0s}" + route:                     "readHeaderTimeout",
		"listen: {idleTimeout: -1s}" + route:                          "idleTimeout",
		"listen: {idleTimeout: soon}" + route:                         "soon",
		"listen: {maxHeaderBytes: -1}" + route:                        "maxHeaderBytes",
		"listen: {maxBodyBytes: -1}" + route:                          "maxBodyBytes",
		"listen: {maxRequests: -1}" + route:                           "maxRequests",
		"listen: {tls: {cert: a}}" + route:                            "cert and key",
		"bufferBytes: 0" + route:                                      "bufferBytes",
		"cacheBytes: 0" + route:                                       "cacheBytes",
		"shutdown: {delay: -1s}" + route:                              "shutdown.delay",
		"shutdown: {timeout: 0s}" + route:                             "shutdown.timeout",
		"rollback: {lease: 1s}" + route:                               "rollback.lease",
		"rollback: {maxAge: 0s}" + route:                              "rollback.maxAge",
		"store: {type: x}" + route:                                    "unknown type",
		"store: {}" + route:                                           "url is missing",
		"store: {url: a, prefix: a.b}" + route:                        "prefix",
		"store: {url: a, replicas: 9}" + route:                        "replicas",
		"store: {url: a, encryptionKey: a}" + route:                   "encryptionKey",
		"rollback: {attempts: 0}" + route:                             "rollback.attempts",
		"rollback: {interval: -1s}" + route:                           "rollback.interval",
		"reload: 1ms" + route:                                         "reload",
		"log: {level: loud}" + route:                                  "loud",
		"log: {format: xml}" + route:                                  "log.format",
		"trustedProxies: [a]" + route:                                 "trustedProxies",
		"log: {}":                                                     "routes is empty",
		"routes: [{match: /, flow: [inject]}]":                        "needs a type",
		"routes: [{match: /, flow: [{id: a}]}]":                       "type is missing",
		"routes: [{match: /, flow: [{type: [a]}]}]":                   "cannot unmarshal",
		"routes: [{match: /, flow: [{type: inspector, onFail: []}]}]": "onFail is empty",
		"routes: [{match: /, flow: [{type: inject, when: ''}]}]":      "when is empty",
		"routes: [{match: {a: b}, flow: [{type: inject}]}]":           "cannot unmarshal",
	} {
		if _, err := Parse([]byte(text)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", text, err, want)
		}
	}
	if _, err := Load(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("a missing file was accepted")
	}
}

func TestInvalidFlows(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	orders, err := filepath.Abs("../testenv/orders/orders.proto")
	if err != nil {
		t.Fatal(err)
	}
	const next = ", {type: inject}"
	for flow, want := range map[string]string{
		`{type: unknown}`:                                   "unknown type",
		`{type: log, message: a}`:                           "never creates a response",
		`{type: http, url: "http://a"}`:                     "never creates a response",
		`{type: cache, action: set, key: a}`:                "never creates a response",
		`{type: term}` + next:                               "nothing can follow",
		`{type: retry}` + next:                              "only be used in onFail",
		`{type: fail}` + next:                               "only be used in onFail",
		`{type: inject, onFail: [{type: term}]}`:            "cannot fail",
		`{type: inject, stats: 1}`:                          "stats",
		`{type: inject, status: 700}`:                       "700",
		`{type: inject, status: 101}`:                       "101",
		`{type: inject, body: "${missing}"}`:                "missing",
		`{type: inject, headers: {"a b": x}}`:               "invalid header",
		`{type: inject, headers: {a: "${"}}`:                "not closed",
		`{type: inspector}` + next:                          "expression is empty",
		`{type: inspector, rule: "a && b"}` + next:          "rule:",
		`{type: inspector, rule: "true", status: 1}` + next: "status 1",
		`{type: inspector, rul: "true"}` + next:             "rul",
		`{type: inspector, rule: "true", onFail: [{type: retry}, {type: inject}]}` + next: "nothing can follow",
		`{type: inspector, rule: "true", onFail: [{type: unknown}]}` + next:               "onFail: line",
		`{type: proxy}`:                                                                             "url must be",
		`{type: proxy, url: "ftp://a"}`:                                                             "url must be",
		`{type: proxy, url: ":"}`:                                                                   "missing protocol scheme",
		`{type: proxy, url: "http://a", timeout: -1s}`:                                              "timeout",
		`{type: proxy, url: "http://a", method: "A B"}`:                                             "invalid method",
		`{type: proxy, url: "http://a", failOn: [6xx]}`:                                             "6xx",
		`{type: proxy, url: "http://a", failOn: ["99"]}`:                                            "99",
		`{type: proxy, url: "http://a", x: 1}`:                                                      "x",
		`{type: proxy, url: "https://a", tls: {ca: /missing}}`:                                      "missing",
		`{type: proxy, url: "https://a", tls: {ca: ` + empty + `}}`:                                 "no certificates",
		`{type: proxy, url: "https://a", tls: {cert: ` + empty + `}}`:                               "tls:",
		`{type: inspector, rule: "true", onFail: [{type: retry, max: 0}]}` + next:                   "max must be",
		`{type: inspector, rule: "true", onFail: [{type: retry, x: 0}]}` + next:                     "x",
		`{type: cache, action: put, key: a}` + next:                                                 "unknown action",
		`{type: cache, action: get}` + next:                                                         "key is missing",
		`{type: cache, action: get, key: a, ttl: 0s}` + next:                                        "ttl",
		`{type: cache, action: get, key: "${a}"}` + next:                                            "key:",
		`{type: cache, x: 1}` + next:                                                                "x",
		`{type: log, message: "${a}"}` + next:                                                       "message:",
		`{type: log, level: a}` + next:                                                              "unknown level",
		`{type: log, x: a}` + next:                                                                  "x",
		`{type: background}` + next:                                                                 "flow is empty",
		`{type: background, x: 1}` + next:                                                           "x",
		`{type: transform, request: {headers: {set: {"": a}}}}` + next:                              "invalid header",
		`{type: transform, request: {headers: {set: {a: "${a}"}}}}` + next:                          "headers.set.a",
		`{type: transform, response: {headers: {add: {a: "${a}"}}}}` + next:                         "headers.add.a",
		`{type: transform, x: 1}` + next:                                                            "x",
		`{type: rateLimit}` + next:                                                                  "must be positive",
		`{type: rateLimit, requests: 1, key: "${a}"}` + next:                                        "key:",
		`{type: rateLimit, x: 1}` + next:                                                            "x",
		`{type: proxy, url: "http://a", body: x, sendBody: true}`:                                   "not both",
		`{type: proxy, url: "http://a", body: "${a}"}`:                                              "body:",
		`{type: proxy, url: "http://a", body: 2020-01-01}`:                                          "in quotes",
		`{type: proxy, url: "http://a", body: [{a: "${a}"}]}`:                                       "[0]: a:",
		`{type: proxy, url: "http://a", headers: {"a b": c}}`:                                       "invalid header",
		`{type: proxy, url: "http://a", headers: {a: "${a}"}}`:                                      "headers.a",
		`{type: proxy, url: "http://a", vars: {a: "${a}"}}`:                                         "vars.a",
		`{type: proxy, url: "http://a", rollbackUnknown: true}`:                                     "needs a rollback",
		`{type: proxy, url: "http://a", rollback: []}`:                                              "rollback: flow is empty",
		`{type: proxy, url: "http://a", rollback: [{type: rollback}]}`:                              "in a rollback",
		`{type: proxy, url: "http://a", rollback: [{type: http, url: "http://a", sendBody: true}]}`: "store what is needed in vars",
		`{type: proxy, url: "http://a", rollback: [{type: log, message: "${body()}"}]}`:             "store what is needed in vars",
		`{type: proxy, url: "http://a", rollback: [{type: log, mesage: a}]}`:                        `line 3: unknown field "mesage"`,
		`{type: proxy, url: "http://a", circuitBreaker: {}}`:                                        "positive failures and pause",
		`{type: rateLimit, requests: 1, shared: true}` + next:                                       "shared needs a store",
		`{type: rateLimit, requests: 1, burst: 1, shared: true}` + next:                             "no burst",
		`{type: cache, action: get, key: a, shared: true}` + next:                                   "shared needs a store",
		`{type: cors}` + next:                                                                       "origins is empty",
		`{type: cors, x: 1}` + next:                                                                 "x",
		`{type: cors, origins: ["*"], credentials: true}` + next:                                    "every website",
		`{type: cors, origins: ["a.example"]}` + next:                                               "must have the form",
		`{type: cors, origins: ["https://a.example/"]}` + next:                                      "must have the form",
		`{type: cors, origins: ["https://*a.example"]}` + next:                                      "must have the form",
		`{type: ipFilter}` + next:                                                                   "allow or deny",
		`{type: ipFilter, x: 1}` + next:                                                             "x",
		`{type: ipFilter, allow: [a]}` + next:                                                       "allow:",
		`{type: ipFilter, deny: [1.2.3.4/99]}` + next:                                               "deny:",
		`{type: requestId, x: 1}` + next:                                                            "x",
		`{type: requestId, header: "a b"}` + next:                                                   "invalid header",
		`{type: concurrency}` + next:                                                                "max must be",
		`{type: concurrency, x: 1}` + next:                                                          "x",
		`{type: timeout}` + next:                                                                    "after must be",
		`{type: timeout, x: 1}` + next:                                                              "x",
		`{type: bodyLimit}` + next:                                                                  "max is missing",
		`{type: bodyLimit, x: 1}` + next:                                                            "x",
		`{type: compress, x: 1}` + next:                                                             "x",
		`{type: secureHeaders, x: 1}` + next:                                                        "x",
		`{type: secureHeaders, set: {"a b": c}}` + next:                                             "invalid header",
		`{type: secureHeaders, set: {a: "\nb"}}` + next:                                             "invalid value",
		`{type: csrf, x: 1}` + next:                                                                 "x",
		`{type: csrf, origins: [a]}` + next:                                                         "invalid origin",
		`{type: validate}` + next:                                                                   "schema or file",
		`{type: validate, x: 1}` + next:                                                             "x",
		`{type: validate, file: /missing}` + next:                                                   "missing",
		`{type: validate, file: ` + empty + `}` + next:                                              "schema:",
		`{type: validate, schema: {type: x}}` + next:                                                "schema:",
		`{type: validate, schema: {$ref: "http://a/b"}}` + next:                                     "not supported",
		`{type: idempotency, x: 1}` + next:                                                          "x",
		`{type: idempotency, header: "a b"}` + next:                                                 "invalid header",
		`{type: idempotency, ttl: 0s}` + next:                                                       "must be positive",
		`{type: idempotency, scope: "${a}"}` + next:                                                 "scope:",
		`{type: rollback, x: 1}` + next:                                                             "x",
		`{type: vars}` + next:                                                                       "set is empty",
		`{type: vars, x: 1}` + next:                                                                 "x",
		`{type: vars, set: {a: "${a}"}}` + next:                                                     "set.a",
		`{type: vars, set: {a: 1}}, {type: inject, body: "${vars.b}"}`:                              "no filter sets vars.b",
		`{type: inject, body: "${http.status(service('auth'))}"}`:                                   "service('auth')",
		`{type: inject, body: "${http.status(service(client.ip))}"}`:                                "needs the id",
		`{type: inject, when: "a"}`:                                                                 "when:",
		`{type: parallel}` + next:                                                                   "at least two",
		`{type: parallel, x: 1}` + next:                                                             "x",
		`{type: parallel, flows: [[{type: term}], [{type: x}]]}` + next:                             "flows[1]",
		`{type: transform}` + next:                                                                  "request or response",
		`{type: transform, request: {method: "a b"}}` + next:                                        "invalid method",
		`{type: transform, request: {path: a}}` + next:                                              "start with a slash",
		`{type: transform, request: {path: "/${a}"}}` + next:                                        "path:",
		`{type: transform, request: {query: {a: "${a}"}}}` + next:                                   "query.a",
		`{type: transform, request: {body: a, fields: {}}}` + next:                                  "not both",
		`{type: transform, request: {body: "${a}"}}` + next:                                         "body:",
		`{type: transform, request: {fields: {remove: [a.]}}}` + next:                               "invalid field",
		`{type: transform, request: {fields: {set: {a: "${a}"}}}}` + next:                           "fields.set.a",
		`{type: transform, response: {status: 1}}` + next:                                           "status 1",
		`{type: transform, response: {body: "${a}"}}` + next:                                        "body:",
		`{type: nats}` + next:                                                                       "url is missing",
		`{type: nats, x: 1}` + next:                                                                 "x",
		`{type: nats, url: a}` + next:                                                               "subject is missing",
		`{type: nats, url: a, subject: "${a}"}` + next:                                              "subject:",
		`{type: nats, url: a, subject: a, mode: b}` + next:                                          "unknown mode",
		`{type: nats, url: a, subject: a, timeout: -1s}` + next:                                     "timeout",
		`{type: nats, url: a, subject: a, credentials: /missing}` + next:                            "missing",
		`{type: nats, url: a, subject: a, tls: {ca: /missing}}` + next:                              "missing",
		`{type: nats, url: a, subject: a}`:                                                          "never creates a response",
		`{type: websocket, x: 1}` + next:                                                            "x",
		`{type: websocket, url: "http://a"}` + next:                                                 "ws://",
		`{type: websocket, url: "ws://a", timeout: -1s}` + next:                                     "timeout",
		`{type: websocket, url: "ws://a", format: a}` + next:                                        "unknown format",
		`{type: websocket, url: "ws://a", subject: a}` + next:                                       "only the format vapor",
		`{type: websocket, url: "ws://a", format: vapor}` + next:                                    "subject is missing",
		`{type: websocket, url: "wss://a", tls: {ca: /missing}}` + next:                             "missing",
		`{type: grpc, x: 1}` + next:                                                                 "x",
		`{type: grpc, address: a}` + next:                                                           "host and a port",
		`{type: grpc, address: "a:1", call: a}` + next:                                              "package.Service/Method",
		`{type: grpc, address: "a:1", call: a/b, timeout: -1s}` + next:                              "timeout",
		`{type: grpc, address: "a:1", call: a/b, proto: /missing.proto}` + next:                     "missing",
		`{type: grpc, address: "a:1", call: a.B/c, proto: ` + orders + `}` + next:                   "no .proto file contains",
		`{type: grpc, address: "a:1", call: orders.v1.Order/c, proto: ` + orders + `}` + next:       "is not a service",
		`{type: grpc, address: "a:1", call: a/b, body: a, request: a.B}` + next:                     "use proto",
		`{type: grpc, address: "a:1", call: a/b, response: a.B}` + next:                             "use proto",
		`{type: http, url: "http://a", request: a.B}` + next:                                        "body or sendBody",
		`{type: http, url: "http://a", sendBody: true, request: a.B}` + next:                        "without a .proto file",
		`{type: http, url: "http://a", response: a.B}` + next:                                       "response: ",
		`{type: http, url: "http://a", failOn: [404], succeedOn: [200]}` + next:                     "not both",
		`{type: http, url: "http://a", succeedOn: [6xx]}` + next:                                    "succeedOn: unknown status",
		`{type: http, url: "http://a", mapStatus: {401: 200}}` + next:                               "add it to succeedOn",
		`{type: http, url: "http://a", mapStatus: {200: 100}}` + next:                               "between 200 and 599",
		`{type: http, url: "http://a", mapStatus: {none: 200}}` + next:                              "cannot become 200",
		`{type: http, url: "http://a", encoding: json}` + next:                                      "encoding needs",
		`{type: grpc, address: "a:1", call: orders.v1.Order/c, encoding: json}` + next:              "use proto",
		`{type: http, url: "http://a", sendBody: true, encoding: xml}` + next:                       "unknown encoding",
		`{type: http, url: "http://a", mapStatus: {any: 500}}` + next:                               "mapStatus: unknown status",
		`{type: nats, url: a, subject: a, mode: publish, response: a.B}` + next:                     "only the mode request",
		`{type: inject, message: a.B}`:                                                              "needs one",
		`{type: inject, body: {a: 1}, message: a.B}`:                                                "message: ",
		`{type: transform, request: {message: a.B}}` + next:                                         "needs one",
		`{type: transform, request: {body: {a: 1}, message: a.B}}` + next:                           "message: ",
		`{type: grpc, address: "a:1", call: a/b, tls: {ca: /missing}}` + next:                       "missing",
		`{type: term, x: 1}`:                                                                        "x",
		`{type: inspector, rule: "true", onFail: [{type: fail, x: 1}]}` + next:                      "x",
		`{type: flow, use: missing}`:                                                                "unknown flow",
		`{type: flow, x: 1}` + next:                                                                 "x",
		`{type: flow, use: empty}`:                                                                  `flow "empty" is empty`,
		`{type: flow, use: a}`:                                                                      "a -> b -> a",
		`{type: flow, use: ok, onFail: [{type: retry}]}`:                                            "cannot have onFail",
	} {
		cfg, err := Parse([]byte("store: {type: memory}\nflows: {empty: [], a: [{type: flow, use: b}], b: [{type: flow, use: a}, {type: inject}], ok: [{type: inject}]}\nroutes: [{match: /, flow: [" + flow + "]}]"))
		if err != nil {
			t.Errorf("%s: %v", flow, err)
			continue
		}
		if _, err := cfg.Build(resources()); err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "routes[0]") {
			t.Errorf("%s: got %v, want %q", flow, err, want)
		}
	}
}

func TestInvalidRoutes(t *testing.T) {
	const flow = ", flow: [{type: inject}]}"
	for routes, want := range map[string]string{
		"{name: a" + flow:      "match is missing",
		"{match: /}":           "flow is empty",
		"{match: 'GET'" + flow: "match:",
		"{match: '/a/{x}'" + flow + ", {match: '/{y}/b'" + flow:       "routes[1]: match:",
		"{match: /a" + flow + ", {match: /a" + flow:                   "routes[1]: match:",
		"{name: x, match: /a" + flow + ", {name: x, match: /b" + flow: "used twice",
	} {
		cfg, err := Parse([]byte("routes: [" + routes + "]"))
		if err != nil {
			t.Errorf("%s: %v", routes, err)
			continue
		}
		if _, err := cfg.Build(resources()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", routes, err, want)
		}
	}
}

func TestKeepBody(t *testing.T) {
	for flow, want := range map[string]bool{
		`{type: proxy, url: "http://a"}`:                                                 false,
		`{type: http, url: "http://a"}, {type: proxy, url: "http://a"}`:                  false,
		`{type: http, url: "http://a", sendBody: true}, {type: proxy, url: "http://a"}`:  true,
		`{type: proxy, url: "http://a", onFail: [{type: retry}]}`:                        true,
		`{type: inspector, rule: "body() == ''"}, {type: proxy, url: "http://a"}`:        true,
		`{type: proxy, url: "http://a"}, {type: log, message: "${http.body(response)}"}`: false,
		`{type: background, flow: [{type: http, url: "http://a"}]}, {type: inject}`:      true,
	} {
		cfg, err := Parse([]byte("routes: [{match: /, flow: [" + flow + "]}]"))
		if err != nil {
			t.Fatal(err)
		}
		built, err := cfg.Build(resources())
		if err != nil {
			t.Fatal(err)
		}
		if built.Routes[0].KeepBody != want {
			t.Errorf("%s: got %t", flow, !want)
		}
		built.Close()
	}
}

func TestSharedConnections(t *testing.T) {
	credentials := filepath.Join(t.TempDir(), "credentials")
	if err := os.WriteFile(credentials, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Parse([]byte(`routes: [{match: /, flow: [
	{type: nats, url: a, subject: a}, {type: nats, url: a, subject: b}, {type: nats, url: a, subject: a, user: u, password: p},
	{type: nats, url: a, subject: a, token: t, tls: {}}, {type: nats, url: a, subject: a, credentials: ` + credentials + `}, {type: inject}]}]`))
	if err != nil {
		t.Fatal(err)
	}
	built, err := cfg.Build(resources())
	if err != nil {
		t.Fatal(err)
	}
	defer built.Close()
	if len(built.nats) != 4 {
		t.Errorf("%d connections", len(built.nats))
	}
}

func TestExamples(t *testing.T) {
	paths, err := filepath.Glob("../../examples/*/kontrol.yaml")
	if err != nil || len(paths) == 0 {
		t.Fatal("there are no examples")
	}
	for _, path := range paths {
		cfg, err := Load(path)
		if err != nil {
			t.Error(err)
			continue
		}
		built, err := cfg.Build(resources())
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		built.Close()
	}
}

func TestStores(t *testing.T) {
	const key = ", encryptionKey: a2tra2tra2tra2tra2tra2tra2tra2tra2tra2tra2s="
	for text, want := range map[string]string{
		"{type: memory}":                              "*store.Memory",
		"{url: 'redis://a:1'}":                        "*redis.Store",
		"{url: 'rediss://a:1', tls: {serverName: b}}": "*redis.Store",
		"{url: 'nats://a:1', token: b, tls: {}}":      "*jetstream.Store",
		"{url: 'nats://a:1'" + key + "}":              "*store.Sealed",
		"{type: redis, url: x}":                       "",
		"{url: a, credentials: /missing}":             "",
		"{url: a, tls: {ca: /missing}}":               "",
	} {
		cfg, err := Parse([]byte("store: " + text + "\nroutes: [{match: /, flow: [{type: inject}]}]"))
		if err != nil {
			t.Errorf("%s: %v", text, err)
			continue
		}
		got, err := cfg.OpenStore()
		if name := fmt.Sprintf("%T", got); err == nil && name != want || (err != nil) != (want == "") {
			t.Errorf("%s: got %s, %v", text, name, err)
		}
		if err == nil {
			got.Close()
		}
	}
}

func TestRollbackStores(t *testing.T) {
	const step = "{type: http, url: 'http://a', rollback: [{type: log, message: a}]}"
	for text, want := range map[string]string{
		"routes: [{match: /, flow: [" + step + ", {type: inject}]}]":                                                                      "rollback needs a store",
		"routes: [{match: /, flow: [{type: idempotency}, {type: inject}]}]":                                                               "needs a store",
		"store: {url: a}\nroutes: [{match: /, flow: [" + step + ", " + step + ", {type: inject}]}]":                                       `have the id "http"`,
		"store: {type: memory}\nroutes: [{match: /, flow: [" + step + ", " + step + ", {type: inject}]}]":                                 "",
		"store: {url: a}\nroutes: [{match: /a, flow: [" + step + ", {type: inject}]}, {match: /b, flow: [" + step + ", {type: inject}]}]": "",
	} {
		cfg, err := Parse([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cfg.Build(resources()); (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", text, err, want)
		}
	}
}

func TestStatuses(t *testing.T) {
	fn, err := failures(callSettings{FailOn: []string{"404", "5XX"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	for status, want := range map[int]bool{200: false, 404: true, 403: false, 500: true, 599: true, 600: true, 99: true} {
		if fn.IsFailure(status) != want {
			t.Errorf("%d: got %t", status, !want)
		}
	}
}

func TestSucceedOn(t *testing.T) {
	fails, err := failures(callSettings{SucceedOn: []string{"2xx", "404"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	for status, want := range map[int]bool{200: false, 299: false, 404: false, 403: true, 302: true, 500: true, 600: true, 0: true, -1: true} {
		if fails.IsFailure(status) != want {
			t.Errorf("%d: got %t", status, !want)
		}
	}
}

func TestMapStatus(t *testing.T) {
	mapped, err := parseStatusMap(map[string]int{"none": 503, "5xx": 502, "500": 418, "401": 403, "2xx": 201, "204": 200}, service.Successful{})
	if err != nil {
		t.Fatal(err)
	}
	for status, want := range map[int]int{200: 201, 204: 200, 0: 503, 500: 418, 501: 502, 401: 403, 404: 0, -1: 0, 700: 0} {
		if got := mapped.Map(status); got != want {
			t.Errorf("%d: got %d, want %d", status, got, want)
		}
	}
}

// No input may crash the process, because a new configuration is read while it runs.
func FuzzParse(f *testing.F) {
	f.Add("routes: [{match: /, flow: [{type: inspector, rule: 'true', onFail: [{type: retry}]}, {type: inject}]}]")
	f.Add("flows: {a: [{type: flow, use: a}]}\nroutes: [{match: /, flow: [{type: flow, use: a}]}]")
	f.Fuzz(func(_ *testing.T, text string) {
		if strings.Contains(text, "$(file") {
			return
		}
		cfg, err := Parse([]byte(text))
		if err != nil {
			return
		}
		cfg.CacheBytes = 1000
		if built, err := cfg.Build(resources()); err == nil {
			built.Close()
		}
	})
}
