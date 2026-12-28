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
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vedadiyan/kontrol/internal/testenv"
)

func TestMiddleware(t *testing.T) {
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "ALLOWALL")
		fmt.Fprint(w, r.Header.Get("X-Request-Id"), " ", len(r.Header.Get("Traceparent")))
	}, `
middleware:
  - {type: requestId}
  - {type: secureHeaders, set: {Referrer-Policy: "", X-Extra: "1"}}
routes:
  - {match: /, flow: [{type: proxy, url: $APP}]}
  - {match: /refused, flow: [{type: inspector, rule: "false"}, {type: proxy, url: $APP}]}
  - {match: /plain, skipMiddleware: true, flow: [{type: proxy, url: $APP}]}
  - {match: /trusted, skipMiddleware: true, flow: [{type: requestId, trust: true}, {type: proxy, url: $APP}]}
`)
	response, body := h.send("GET", "/", "", "X-Request-Id", "chosen", "X_Request_Id", "chosen")
	id := response.Header.Get("X-Request-Id")
	if len(id) != 26 || body != id+" 55" || !strings.Contains(h.log.String(), `"requestId":"`+id) {
		t.Errorf("got %q, %q", id, body)
	}
	header := response.Header
	if len(header["X-Frame-Options"]) != 1 || header.Get("X-Frame-Options") != "DENY" || header.Get("X-Content-Type-Options") != "nosniff" || header.Get("Referrer-Policy") != "" || header.Get("X-Extra") != "1" {
		t.Errorf("got %v", header)
	}
	if response, _ := h.send("GET", "/refused", ""); response.StatusCode != 403 || response.Header.Get("X-Frame-Options") != "DENY" || response.Header.Get("X-Request-Id") == "" {
		t.Errorf("refused: got %d %v", response.StatusCode, response.Header)
	}
	h.expect(200, "0", "GET", "/plain")
	h.expect(200, "chosen 4", "GET", "/trusted", "X-Request-Id", "chosen", "Traceparent", "mine")
	if _, body := h.send("GET", "/trusted", "", "X-Request-Id", "with space"); strings.HasPrefix(body, "with") {
		t.Errorf("got %q", body)
	}
}

func TestCORS(t *testing.T) {
	h := start(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "https://evil.example")
		w.Header().Set("Vary", "Accept")
	}, `
routes:
  - match: /
    flow: [{type: cors, origins: ["https://a.example", "https://*.b.example"], credentials: true, expose: [X-A], maxAge: 1h}, {type: inspector, rule: "header('X-Token') == 'good'"}, {type: proxy, url: $APP}]
  - match: /public
    flow: [{type: cors, origins: ["*"], headers: []}, {type: proxy, url: $APP}]
`)
	for origin, allowed := range map[string]bool{
		"https://a.example": true, "https://x.b.example": true, "https://x.y.b.example": true, "": false, "null": false,
		"https://b.example": false, "https://.b.example": false, "http://a.example": false, "https://a.example.evil.example": false, "https://evilb.example": false,
	} {
		response, _ := h.send("GET", "/", "", "Origin", origin, "X-Token", "good")
		if got := response.Header.Get("Access-Control-Allow-Origin") == origin && origin != ""; got != allowed {
			t.Errorf("%s: got %v", origin, response.Header)
		}
		if got := response.Header.Get("Access-Control-Allow-Origin"); !allowed && got != "" {
			t.Errorf("%s: header of the application: %s", origin, got)
		}
		if !strings.Contains(strings.Join(response.Header["Vary"], ","), "Origin") {
			t.Errorf("%s: Vary is missing: %v", origin, response.Header)
		}
	}
	response, _ := h.send("OPTIONS", "/", "", "Origin", "https://a.example", "Access-Control-Request-Method", "PUT")
	header := response.Header
	if response.StatusCode != 204 || !strings.Contains(header.Get("Access-Control-Allow-Methods"), "PUT") || header.Get("Access-Control-Allow-Headers") != "Authorization, Content-Type" || header.Get("Access-Control-Max-Age") != "3600" || header.Get("Access-Control-Allow-Credentials") != "true" {
		t.Errorf("preflight: got %d %v", response.StatusCode, header)
	}
	// A website must also be able to read why it was refused.
	if response, _ := h.send("GET", "/", "", "Origin", "https://a.example"); response.StatusCode != 403 || response.Header.Get("Access-Control-Allow-Origin") != "https://a.example" || response.Header.Get("Access-Control-Expose-Headers") != "X-A" {
		t.Errorf("refused: got %d %v", response.StatusCode, response.Header)
	}
	if response, _ := h.send("OPTIONS", "/public", "", "Origin", "https://x", "Access-Control-Request-Method", "PUT"); response.Header.Get("Access-Control-Allow-Origin") != "*" || response.Header.Get("Access-Control-Allow-Credentials") != "" {
		t.Errorf("public: got %v", response.Header)
	}
}

func TestIPFilter(t *testing.T) {
	h := start(t, nil, `
trustedProxies: [127.0.0.1]
routes:
  - {match: /allow, flow: [{type: ipFilter, allow: [10.0.0.0/8, "2001:db8::/32"], deny: [10.0.0.5]}, {type: inject}]}
  - {match: /deny, flow: [{type: ipFilter, deny: [10.0.0.0/8]}, {type: inject}]}
`)
	for _, test := range []struct {
		path, address string
		status        int
	}{
		{"/allow", "10.1.1.1", 200}, {"/allow", "10.0.0.5", 403}, {"/allow", "11.0.0.1", 403}, {"/allow", "::ffff:10.1.1.1", 200}, {"/allow", "2001:db8::1", 200},
		{"/deny", "10.1.1.1", 403}, {"/deny", "::ffff:10.1.1.1", 403}, {"/deny", "11.0.0.1", 200},
	} {
		h.expect(test.status, "", "GET", test.path, "X-Forwarded-For", test.address)
	}
}

func TestCSRF(t *testing.T) {
	h := start(t, nil, `
routes:
  - {match: /, flow: [{type: csrf, origins: ["https://trusted.example"]}, {type: inject}]}
`)
	h.expect(200, "", "GET", "/", "Sec-Fetch-Site", "cross-site")
	h.expect(200, "", "POST", "/", "Sec-Fetch-Site", "same-origin")
	h.expect(200, "", "POST", "/")
	h.expect(403, "", "POST", "/", "Sec-Fetch-Site", "cross-site")
	h.expect(403, "", "POST", "/", "Origin", "https://evil.example")
	h.expect(200, "", "POST", "/", "Origin", "https://trusted.example", "Sec-Fetch-Site", "cross-site")
}

func TestConcurrencyAndTimeout(t *testing.T) {
	release := make(chan struct{})
	var running atomic.Int32
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stream":
			{
				_, _ = io.WriteString(w, "a")
				_ = http.NewResponseController(w).Flush()
				time.Sleep(150 * time.Millisecond)
				_, _ = io.WriteString(w, "b")
			}
		case "/slow":
			{
				<-r.Context().Done()
			}
		default:
			{
				running.Add(1)
				<-release
			}
		}
	}, `
routes:
  - {match: /one, flow: [{type: concurrency, max: 1}, {type: proxy, url: $APP}]}
  - {match: /wait, flow: [{type: concurrency, max: 1, wait: 5s}, {type: proxy, url: $APP}]}
  - {match: /short, flow: [{type: concurrency, max: 1, wait: 20ms}, {type: proxy, url: $APP}]}
  - {match: /slow, flow: [{type: timeout, after: 50ms}, {type: http, url: $APP/slow, onFail: [{type: retry, max: 100, interval: 1ms}]}, {type: inject}]}
  - {match: /stream, flow: [{type: timeout, after: 50ms}, {type: proxy, url: $APP}]}
`)
	var group sync.WaitGroup
	for _, path := range []string{"/one", "/wait", "/short"} {
		group.Go(func() { h.send("GET", path, "") })
	}
	waitFor(t, func() bool { return running.Load() == 3 })
	h.expect(503, "", "GET", "/one")
	h.expect(503, "", "GET", "/short")
	group.Go(func() { h.expect(200, "", "GET", "/wait") })
	time.Sleep(30 * time.Millisecond)
	close(release)
	group.Wait()
	h.expect(200, "", "GET", "/one")

	begin := time.Now()
	h.expect(504, "Gateway Timeout", "GET", "/slow")
	if time.Since(begin) > 2*time.Second {
		t.Error("timeout took too long")
	}
	h.expect(200, "ab", "GET", "/stream")
}

func TestBodyLimit(t *testing.T) {
	h := start(t, func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) }, `
routes:
  - {match: /, flow: [{type: bodyLimit, max: 5}, {type: proxy, url: $APP}]}
`)
	for _, test := range []struct {
		body   io.Reader
		status int
	}{{strings.NewReader("12345"), 200}, {strings.NewReader("123456"), 413}, {io.MultiReader(strings.NewReader("12345")), 200}, {io.MultiReader(strings.NewReader("123456")), 413}} {
		response, err := http.Post(h.url, "", test.body)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != test.status {
			t.Errorf("got %d, want %d", response.StatusCode, test.status)
		}
	}
}

func TestValidate(t *testing.T) {
	h := start(t, nil, `
routes:
  - match: /
    flow:
      - type: validate
        schema: {type: object, required: [id], additionalProperties: false, properties: {id: {type: integer, minimum: 1}}}
      - {type: inject}
`)
	for body, status := range map[string]int{`{"id":1}`: 200, `{"id":0}`: 400, `{"id":"1"}`: 400, `{"id":1,"x":2}`: 400, `{}`: 400, ``: 400, `x`: 400, `{"id":1} {"id":2}`: 400, `[]`: 400} {
		if response, got := h.send("POST", "/", body); response.StatusCode != status {
			t.Errorf("%s: got %d %q", body, response.StatusCode, got)
		}
	}
	if response, _ := h.send("POST", "/", `{"id":1}`, "Content-Encoding", "gzip"); response.StatusCode != 415 {
		t.Errorf("compressed: got %d", response.StatusCode)
	}
}

func TestCompress(t *testing.T) {
	large := strings.Repeat("text ", 1000)
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", r.URL.Query().Get("type"))
		w.Header().Set("Etag", `"1"`)
		switch r.URL.Query().Get("mode") {
		case "stream":
			{
				_, _ = io.WriteString(w, large)
				_ = http.NewResponseController(w).Flush()
			}
		case "small":
			{
				_, _ = io.WriteString(w, "small")
				return
			}
		case "encoded":
			{
				w.Header().Set("Content-Encoding", "br")
			}
		case "fixed":
			{
				w.Header().Set("Cache-Control", "no-transform")
			}
		}
		_, _ = io.WriteString(w, large)
	}, `
routes:
  - {match: /, flow: [{type: compress}, {type: proxy, url: $APP}]}
  - {match: /memory, flow: [{type: compress}, {type: proxy, url: $APP}, {type: transform, response: {headers: {set: {X-Size: "${http.body(response) == ''}"}}}}]}
`)
	for _, test := range []struct {
		path, accept string
		compressed   bool
	}{
		{"/?type=text/html", "gzip", true}, {"/?type=application/json&mode=stream", "br, gzip;q=0.5", true}, {"/memory?type=text/css%3Bcharset=utf-8", "gzip", true},
		{"/?type=application/problem%2Bjson", "GZIP", true}, {"/?type=text/html", "", false}, {"/?type=text/html", "gzip;q=0", false}, {"/?type=text/html", "br", false},
		{"/?type=image/png", "gzip", false}, {"/?type=text/html&mode=small", "gzip", false}, {"/?type=text/html&mode=encoded", "gzip", false},
		{"/?type=text/html&mode=fixed", "gzip", false}, {"/?type=text/event-stream", "gzip", false},
	} {
		response, body := h.send("GET", test.path, "", "Accept-Encoding", test.accept)
		if got := response.Header.Get("Content-Encoding") == "gzip"; got != test.compressed {
			t.Errorf("%s, %q: got %v", test.path, test.accept, response.Header)
			continue
		}
		if !test.compressed {
			continue
		}
		reader, err := gzip.NewReader(strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(reader)
		if err != nil || !strings.HasPrefix(string(data), large) || response.Header.Get("Vary") != "Accept-Encoding" || response.Header.Get("Etag") != `W/"1"` || response.Header.Get("Content-Length") != "" && len(body) > 1000 {
			t.Errorf("%s: %d bytes, %v, %v", test.path, len(data), err, response.Header)
		}
	}
	h.expect(200, "", "HEAD", "/?type=text/html", "Accept-Encoding", "gzip")
}

func TestCircuitBreaker(t *testing.T) {
	var calls atomic.Int32
	var broken atomic.Bool
	broken.Store(true)
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/missing" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if broken.Load() {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}, `
routes:
  - match: /
    flow: [{type: proxy, url: $APP, circuitBreaker: {failures: 3, pause: 200ms}, onFail: [{type: fail}]}]
  - match: /down
    flow: [{type: proxy, url: "http://127.0.0.1:1", circuitBreaker: {failures: 1, pause: 1m}}]
`)
	for range 5 {
		h.expect(404, "", "GET", "/missing")
	}
	for range 3 {
		h.expect(500, "", "GET", "/")
	}
	response, _ := h.send("GET", "/", "")
	if response.StatusCode != 503 || response.Header.Get("Retry-After") != "1" || calls.Load() != 8 {
		t.Errorf("open: got %d after %d calls, %v", response.StatusCode, calls.Load(), response.Header)
	}
	time.Sleep(220 * time.Millisecond)
	h.expect(500, "", "GET", "/")
	h.expect(503, "", "GET", "/")
	broken.Store(false)
	time.Sleep(220 * time.Millisecond)
	for range 3 {
		h.expect(200, "", "GET", "/")
	}
	h.expect(502, "", "GET", "/down")
	h.expect(503, "", "GET", "/down")
}

// shared are the stores that several pods can use.
var shared = map[string]func(testing.TB) string{"jetstream": testenv.NATS, "redis": testenv.Redis}

func TestSharedState(t *testing.T) {
	for name, storage := range shared {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			app := func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-A", "b")
				fmt.Fprint(w, calls.Add(1))
			}
			text := `
store: {url: "` + storage(t) + `"}
flows:
  load: [{type: proxy, url: $APP}, {type: cache, action: set, shared: true, key: "${http.path(request)}"}]
routes:
  - {match: /cache, flow: [{type: cache, action: get, shared: true, key: "${http.path(request)}", onFail: [{type: flow, use: load}]}]}
  - {match: /rate, flow: [{type: rateLimit, id: all, shared: true, requests: 3, per: 1h}, {type: inject}]}
`
			first, second := start(t, app, text), start(t, app, text)
			first.expect(200, "1", "GET", "/cache")
			second.expect(200, "1", "GET", "/cache")
			if response, _ := second.send("GET", "/cache", ""); response.Header.Get("X-A") != "b" {
				t.Errorf("got %v", response.Header)
			}
			first.expect(200, "", "GET", "/rate")
			second.expect(200, "", "GET", "/rate")
			first.expect(200, "", "GET", "/rate")
			second.expect(429, "", "GET", "/rate")
			first.expect(429, "", "GET", "/rate")
		})
	}
}

// If the store is not available, the application still works, only without sharing.
func TestSharedStateWithoutStore(t *testing.T) {
	h := start(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "app") }, `
store: {url: "redis://127.0.0.1:1"}
flows:
  load: [{type: proxy, url: $APP}, {type: cache, action: set, shared: true, key: a}]
routes:
  - {match: /cache, flow: [{type: cache, action: get, shared: true, key: a, onFail: [{type: flow, use: load}]}]}
  - {match: /rate, flow: [{type: rateLimit, shared: true, requests: 1, per: 1h}, {type: inject}]}
  - {match: /once, flow: [{type: idempotency}, {type: inject}]}
`)
	h.expect(200, "app", "GET", "/cache")
	h.expect(200, "", "GET", "/rate")
	h.expect(429, "", "GET", "/rate")
	h.expect(503, "", "GET", "/once", "Idempotency-Key", "a")
	h.expect(200, "", "GET", "/once")
}

func TestIdempotency(t *testing.T) {
	storages := map[string]string{"memory": "{type: memory}"}
	for name, storage := range shared {
		storages[name] = `{url: "` + storage(t) + `"}`
	}
	for name, storage := range storages {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			started, release := make(chan struct{}, 1), make(chan struct{})
			h := start(t, func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				n := calls.Add(1)
				switch r.URL.Path {
				case "/slow":
					{
						started <- struct{}{}
						<-release
					}
				case "/fail":
					{
						w.WriteHeader(http.StatusInternalServerError)
					}
				case "/large":
					{
						_, _ = io.WriteString(w, strings.Repeat("a", 2000))
					}
				}
				w.Header().Set("X-A", "b")
				fmt.Fprintf(w, "%d %s", n, body)
			}, `
bufferBytes: 1000
store: `+storage+`
routes:
  - {name: x, match: /, flow: [{type: idempotency}, {type: proxy, url: $APP}]}
  - {match: /required, flow: [{type: idempotency, required: true}, {type: proxy, url: $APP}]}
`)
			once := func(status int, want string, path string, body string, headers ...string) *http.Response {
				t.Helper()
				response, got := h.send("POST", path, body, headers...)
				if response.StatusCode != status || want != "" && got != want {
					t.Errorf("%s: got %d %.50q, want %d %q", path, response.StatusCode, got, status, want)
				}
				return response
			}
			once(200, "1 a", "/", "a", "Idempotency-Key", "k")
			response := once(200, "1 a", "/", "a", "Idempotency-Key", "k")
			if response.Header.Get("Idempotent-Replayed") != "true" || response.Header.Get("X-A") != "b" {
				t.Errorf("got %v", response.Header)
			}
			once(422, "", "/", "other", "Idempotency-Key", "k")
			// Another user can choose the same key.
			once(200, "2 a", "/", "a", "Idempotency-Key", "k", "Authorization", "other")
			once(200, "3 a", "/", "a")
			once(400, "", "/required", "a")
			once(400, "", "/", "a", "Idempotency-Key", strings.Repeat("k", 300))
			once(400, "", "/", "a", "Idempotency-Key", "k", "Idempotency-Key", "l")

			// A failure can be tried again.
			once(500, "4 a", "/fail", "a", "Idempotency-Key", "f")
			once(500, "5 a", "/fail", "a", "Idempotency-Key", "f")

			// A large response is not kept, but the request is still not repeated.
			once(200, "", "/large", "a", "Idempotency-Key", "g")
			if response := once(200, "", "/large", "a", "Idempotency-Key", "g"); response.Header.Get("Idempotent-Body") != "omitted" {
				t.Errorf("got %v", response.Header)
			}

			done := make(chan struct{})
			go func() {
				defer close(done)
				h.send("POST", "/slow", "a", "Idempotency-Key", "s")
			}()
			<-started
			once(409, "", "/slow", "a", "Idempotency-Key", "s")
			close(release)
			<-done
			once(200, "7 a", "/slow", "a", "Idempotency-Key", "s")
			if calls.Load() != 7 {
				t.Errorf("%d calls", calls.Load())
			}
		})
	}
}
