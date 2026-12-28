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
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/vedadiyan/vapor"

	"github.com/vedadiyan/kontrol/internal/config"
	"github.com/vedadiyan/kontrol/internal/filters/cache"
	"github.com/vedadiyan/kontrol/internal/server"
	"github.com/vedadiyan/kontrol/internal/store"
)

type (
	// harness runs a configuration.
	harness struct {
		t       *testing.T
		server  *server.Server
		metrics *prometheus.Registry
		url     string
		log     *buffer
		cfg     *config.Config
	}

	buffer struct {
		mut  sync.Mutex
		data bytes.Buffer
	}
)

func (b *buffer) Write(p []byte) (int, error) {
	b.mut.Lock()
	defer b.mut.Unlock()
	return b.data.Write(p)
}

func (b *buffer) String() string {
	b.mut.Lock()
	defer b.mut.Unlock()
	return b.data.String()
}

// build reads a configuration.
func build(t *testing.T, text string, logger *slog.Logger) (*config.Config, *config.Built) {
	t.Helper()
	cfg, err := config.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	storage, err := cfg.OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	if storage != nil {
		t.Cleanup(storage.Close)
	}
	built, err := cfg.Build(&config.Resources{Cache: cache.NewMemory(cfg.CacheBytes), Logger: logger, Store: storage})
	if err != nil {
		t.Fatal(err)
	}
	return cfg, built
}

// start runs a configuration, in which $APP is the address of app.
func start(t *testing.T, app http.HandlerFunc, text string) *harness {
	t.Helper()
	return startWith(t, app, text, nil)
}

// startWith is like start, but stores rollbacks in a journal.
func startWith(t *testing.T, app http.HandlerFunc, text string, journal store.Journal) *harness {
	t.Helper()
	if app != nil {
		backend := httptest.NewServer(app)
		t.Cleanup(backend.Close)
		text = strings.ReplaceAll(text, "$APP", backend.URL)
	}
	out := &harness{t: t, log: new(buffer), metrics: prometheus.NewRegistry()}
	logger := slog.New(slog.NewJSONHandler(out.log, nil))
	cfg, built := build(t, text, logger)
	out.cfg = cfg
	metrics, err := server.NewMetrics(out.metrics)
	if err != nil {
		t.Fatal(err)
	}
	opts := []server.Option{server.WithLogger(logger), server.WithAccessLog(), server.WithMetrics(metrics), server.WithListen(cfg.Listen)}
	if journal != nil {
		opts = append(opts, server.WithJournal(journal))
	}
	out.server = server.New(opts...)
	if err := out.server.Use(cfg, built); err != nil {
		t.Fatal(err)
	}
	if err := out.server.Listen("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.server.Shutdown() })
	out.url = "http://" + out.server.Addr().String()
	return out
}

// send sends a request. Headers are given as pairs.
func (h *harness) send(method string, path string, body string, headers ...string) (*http.Response, string) {
	h.t.Helper()
	request, err := http.NewRequest(method, h.url+path, strings.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	for i := 0; i < len(headers); i += 2 {
		request.Header[headers[i]] = append(request.Header[headers[i]], headers[i+1])
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		h.t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		h.t.Fatal(err)
	}
	return response, string(data)
}

// expect sends a request and checks the answer.
func (h *harness) expect(status int, body string, method string, path string, headers ...string) {
	h.t.Helper()
	response, got := h.send(method, path, "", headers...)
	if response.StatusCode != status || body != "" && strings.TrimSpace(got) != body {
		h.t.Errorf("%s %s: got %d %q, want %d %q", method, path, response.StatusCode, got, status, body)
	}
}

// raw sends text over a connection and returns the first line of the answer.
func (h *harness) raw(text string) string {
	h.t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(h.url, "http://"))
	if err != nil {
		h.t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, text); err != nil {
		h.t.Fatal(err)
	}
	line, _ := bufio.NewReader(conn).ReadString('\n')
	return strings.TrimSpace(line)
}

const forwardAll = `
routes:
  - name: app
    match: /
    flow: [{type: proxy, url: "$APP/base?key=1"}]
`

func TestForward(t *testing.T) {
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Hop", "1")
		w.Header().Set("Connection", "X-Hop")
		w.Header().Add("Set-Cookie", "a=1")
		w.Header().Add("Set-Cookie", "b=2")
		w.WriteHeader(http.StatusCreated)
		header, _ := json.Marshal(r.Header)
		fmt.Fprintf(w, "%s %s %s %s\n%s", r.Method, r.RequestURI, r.Host, body, header)
	}, forwardAll)

	response, body := h.send("PATCH", "/a%20b/c%3Fd?x=%2F&y", "data", "X-A", "1", "Connection", "X-Drop", "X-Drop", "1", "X-Forwarded-For", "6.6.6.6", "X_Forwarded_For", "6.6.6.6", "X-Real-Ip", "6.6.6.6", "Forwarded", "for=6.6.6.6", "X-Forwarded-Client-Cert", "admin", "Accept-Encoding", "br")
	host := strings.TrimPrefix(h.url, "http://")
	first, header, _ := strings.Cut(body, "\n")
	if want := "PATCH /base/a%20b/c%3Fd?key=1&x=%2F&y " + host + " data"; first != want || response.StatusCode != http.StatusCreated {
		t.Errorf("got %d %q, want %q", response.StatusCode, first, want)
	}
	if len(response.Header["Set-Cookie"]) != 2 || response.Header.Get("X-Hop") != "" {
		t.Errorf("headers of the response: %v", response.Header)
	}
	var got http.Header
	if err := json.Unmarshal([]byte(header), &got); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"X-A": "1", "X-Drop": "", "Connection": "", "X-Forwarded-For": "127.0.0.1", "X-Real-Ip": "127.0.0.1", "X-Forwarded-Host": host,
		"X-Forwarded-Proto": "http", "Forwarded": "", "X-Forwarded-Client-Cert": "", "Accept-Encoding": "br",
	} {
		if value := strings.Join(got[name], "|"); value != want {
			t.Errorf("%s: got %q, want %q", name, value, want)
		}
	}
	if strings.Contains(header, "X_") {
		t.Errorf("a header with an underscore got through: %s", header)
	}
}

func TestTrustedProxies(t *testing.T) {
	config := "trustedProxies: [127.0.0.1, 10.0.0.0/8]" + `
routes:
  - match: /
    flow:
      - type: inspector
        rule: client.ip == header('X-Want') and http.ip(request) == client.ip
      - {type: proxy, url: $APP}
`
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, r.Header.Get("X-Forwarded-For"), " ", r.Header.Get("X-Forwarded-Proto"), " ", r.Header.Get("X-Forwarded-Host"), " ", r.Header.Get("X-Real-Ip"))
	}, config)
	host := strings.TrimPrefix(h.url, "http://")
	h.expect(200, "127.0.0.1 http "+host+" 127.0.0.1", "GET", "/", "X-Want", "127.0.0.1")
	h.expect(200, "1.1.1.1, 2.2.2.2, 10.0.0.9, 127.0.0.1 https a.example 2.2.2.2", "GET", "/", "X-Want", "2.2.2.2",
		"X-Forwarded-For", "1.1.1.1, 2.2.2.2, 10.0.0.9", "X-Forwarded-Proto", "https", "X-Forwarded-Host", "a.example")
	h.expect(200, "", "GET", "/", "X-Want", "10.0.0.8", "X-Forwarded-For", "10.0.0.8, 10.0.0.9")
	h.expect(200, "", "GET", "/", "X-Want", "10.0.0.9", "X-Forwarded-For", "garbage, 10.0.0.9")
	h.expect(200, "", "GET", "/", "X-Want", "2.2.2.2", "X-Forwarded-For", "1.1.1.1", "X-Forwarded-For", "::ffff:2.2.2.2")
}

// None of these may reach the application through the public route.
func TestPathBypass(t *testing.T) {
	var reached atomic.Value
	reached.Store("")
	h := start(t, func(_ http.ResponseWriter, r *http.Request) { reached.Store(r.RequestURI) }, `
routes:
  - match: /public/
    flow: [{type: proxy, url: $APP}]
  - match: /admin/
    flow: [{type: inspector, rule: "false"}, {type: proxy, url: $APP}]
`)
	for _, path := range []string{
		"/public/../admin/", "/public/%2e%2e/admin/", "/public/%2E./admin/", "/public/..%2fadmin/", "/public/..%2Fadmin", "/public//admin", "//admin/",
		"/public/./x", "/public/..", "/public/..%5cadmin", "/public/%5c..%5cadmin", "/public/a%00", "/public/a%0d%0ab", "/admin/", "/admin", "/other", "http://x/admin/",
	} {
		status := h.raw("GET " + path + " HTTP/1.1\r\nHost: a\r\nConnection: close\r\n\r\n")
		if strings.Contains(status, "200") || reached.Load() != "" {
			t.Errorf("%s: %s, reached %q", path, status, reached.Load())
			reached.Store("")
		}
	}
	h.expect(200, "", "GET", "/public/a..b/c.d")
	for _, request := range []string{
		"CONNECT a:80 HTTP/1.1\r\nHost: a:80\r\n\r\n",
		"OPTIONS * HTTP/1.1\r\nHost: a\r\n\r\n",
		"GET http://a HTTP/1.1\r\nHost: a\r\n\r\n",
	} {
		if status := h.raw(request); !strings.HasPrefix(status, "HTTP/1.1 4") && !strings.HasPrefix(status, "HTTP/1.1 200 OK") {
			t.Errorf("%q: got %q", request, status)
		}
	}
}

const authenticated = `
routes:
  - name: app
    match: /{path...}
    flow:
      - type: transform
        request: {headers: {remove: [X-User]}}
      - type: http
        id: auth
        url: $APP/auth
      - type: transform
        request: {headers: {set: {X-User: "${http.header(response, 'X-User')}"}}}
      - {type: proxy, url: $APP/app}
`

func authenticatedApp(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/auth" {
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s %v %s", r.URL.Path, r.Header["X-User"], body)
		return
	}
	body, _ := io.ReadAll(r.Body)
	if len(body) != 0 || r.ContentLength > 0 || r.Header.Get("X-Forwarded-Uri") == "" || r.Header.Get("X-Forwarded-Method") == "" {
		w.WriteHeader(http.StatusTeapot)
		return
	}
	switch r.Header.Get("Authorization") {
	case "good":
		{
			w.Header().Set("X-User", "ann")
		}
	case "broken":
		{
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, "secret details")
		}
	case "redirect":
		{
			http.Redirect(w, r, "/login", http.StatusFound)
		}
	default:
		{
			w.Header().Set("Www-Authenticate", "Basic")
			w.WriteHeader(http.StatusUnauthorized)
		}
	}
}

func TestExternalAuthentication(t *testing.T) {
	h := start(t, authenticatedApp, authenticated)
	response, body := h.send("POST", "/a", "data", "Authorization", "good", "X-User", "root", "X_User", "root", "X_USER", "root")
	if body != "/app/a [ann] data" {
		t.Errorf("got %d %q", response.StatusCode, body)
	}
	response, _ = h.send("GET", "/a", "")
	if response.StatusCode != http.StatusUnauthorized || response.Header.Get("Www-Authenticate") != "Basic" {
		t.Errorf("got %d %v", response.StatusCode, response.Header)
	}
	h.expect(502, "Bad Gateway", "GET", "/a", "Authorization", "broken")
	h.expect(502, "Bad Gateway", "GET", "/a", "Authorization", "redirect")
	if !strings.Contains(h.log.String(), `"failures":["auth: `) {
		t.Errorf("failure is not in the log: %s", h.log)
	}
}

// A flow for a failure that forgets to answer must not turn a refusal into a success.
func TestHandledFailures(t *testing.T) {
	h := start(t, authenticatedApp, `
flows:
  note: [{type: log, message: "refused: ${error}"}]
routes:
  - match: /log
    flow: [{type: http, url: $APP/auth, onFail: [{type: flow, use: note}]}, {type: proxy, url: $APP}]
  - match: /rule
    flow: [{type: http, url: $APP/app}, {type: inspector, rule: "false", status: 451, onFail: [{type: http, url: $APP/app}, {type: log, message: x}]}, {type: proxy, url: $APP}]
  - match: /body
    flow: [{type: inspector, rule: "false", onFail: [{type: inject, body: denied}]}, {type: proxy, url: $APP}]
  - match: /chosen
    flow: [{type: inspector, rule: "false", onFail: [{type: inject, status: 200, body: "chosen ${error == null}"}]}, {type: proxy, url: $APP}]
  - match: /fallback
    flow: [{type: http, url: $APP/auth, onFail: [{type: proxy, url: $APP/fallback}, {type: inject, headers: {X-Fallback: "1"}}]}, {type: proxy, url: $APP}]
  - match: /accept
    flow: [{type: proxy, url: $APP}, {type: inspector, rule: "false", onFail: [{type: term}]}]
  - match: /after
    flow: [{type: proxy, url: $APP}, {type: inspector, rule: "false"}]
  - match: /fail
    flow: [{type: inspector, rule: "false", onFail: [{type: fail}]}, {type: proxy, url: $APP}]
`)
	h.expect(401, "", "GET", "/log")
	h.expect(451, "Unavailable For Legal Reasons", "GET", "/rule")
	h.expect(403, "denied", "GET", "/body")
	h.expect(200, "chosen false", "GET", "/chosen")
	h.expect(200, "/fallback/fallback []", "GET", "/fallback")
	h.expect(200, "/accept []", "GET", "/accept")
	h.expect(403, "Forbidden", "GET", "/after")
	h.expect(403, "Forbidden", "GET", "/fail")
	if !strings.Contains(h.log.String(), "refused: ") {
		t.Error("the flow for the failure did not run")
	}
}

func TestRetry(t *testing.T) {
	var calls atomic.Int32
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if calls.Add(1)%3 != 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintf(w, "%s %s", r.Method, body)
	}, `
routes:
  - match: /two
    flow: [{type: proxy, url: $APP, onFail: [{type: retry, max: 2, interval: 1ms}]}]
  - match: /one
    flow: [{type: proxy, url: $APP, onFail: [{type: retry, max: 1, interval: 1ms}]}]
  - match: /handled
    flow: [{type: proxy, url: $APP, onFail: [{type: retry, max: 1, interval: 1ms, onFail: [{type: inject, status: 500, body: "sorry"}]}]}]
  - match: /post
    flow: [{type: proxy, url: $APP, onFail: [{type: retry, max: 2, interval: 1ms, methods: [post]}]}]
`)
	for _, test := range []struct {
		method, path, want string
		status, calls      int
	}{
		{"PUT", "/two", "PUT data", 200, 3},
		{"PUT", "/one", "", 503, 2},
		{"GET", "/handled", "sorry", 500, 2},
		{"POST", "/two", "", 503, 1},
		{"POST", "/post", "POST data", 200, 3},
	} {
		calls.Store(0)
		response, body := h.send(test.method, test.path, "data")
		if response.StatusCode != test.status || body != test.want || int(calls.Load()) != test.calls {
			t.Errorf("%s %s: got %d %q after %d calls", test.method, test.path, response.StatusCode, body, calls.Load())
		}
	}
}

func TestCache(t *testing.T) {
	var calls atomic.Int32
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/test")
		if r.URL.Query().Has("private") {
			w.Header().Set("Cache-Control", "Private")
		}
		if r.URL.Query().Has("cookie") {
			w.Header().Set("Set-Cookie", "a=b")
		}
		fmt.Fprint(w, "answer ", r.URL.RawQuery)
	}, `
flows:
  load: [{type: proxy, url: $APP}, {type: cache, action: set, key: "${http.path(request)} ${query('a')}", ttl: 1m}]
routes:
  - match: GET /
    flow: [{type: cache, action: get, key: "${http.path(request)} ${query('a')}", onFail: [{type: flow, use: load}]}]
`)
	for _, test := range []struct {
		path, body string
		calls      int32
	}{
		{"/x?a=1", "answer a=1", 1}, {"/x?a=1", "answer a=1", 1}, {"/x?a=2", "answer a=2", 2},
		{"/p?private", "answer private", 3}, {"/p?private", "answer private", 4}, {"/c?cookie", "answer cookie", 5}, {"/c?cookie", "answer cookie", 6},
	} {
		response, body := h.send("GET", test.path, "")
		if body != test.body || calls.Load() != test.calls || response.Header.Get("Content-Type") != "text/test" {
			t.Errorf("%s: got %q after %d calls, %v", test.path, body, calls.Load(), response.Header)
		}
	}
}

func TestBackground(t *testing.T) {
	type call struct{ path, body string }
	received, release := make(chan call, 10), make(chan struct{})
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.HasPrefix(r.URL.Path, "/audit") {
			<-release
			received <- call{r.URL.Path, string(body)}
			return
		}
		fmt.Fprint(w, "app ", string(body))
	}, `
routes:
  - match: /
    flow:
      - {type: background, flow: [{type: http, url: $APP/audit, sendBody: true}, {type: inspector, rule: "false"}]}
      - {type: proxy, url: $APP}
`)
	if _, body := h.send("POST", "/", "data"); body != "app data" {
		t.Fatalf("got %q", body)
	}
	done := make(chan error)
	go func() { done <- h.server.Shutdown() }()
	select {
	case <-done:
		{
			t.Fatal("shutdown did not wait for the background flow")
		}
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := <-received; got != (call{"/audit", "data"}) {
		t.Errorf("got %+v", got)
	}
	if !strings.Contains(h.log.String(), "background flow failed") {
		t.Error("failure is not in the log")
	}
}

func TestStreaming(t *testing.T) {
	next := make(chan struct{})
	h := start(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 3 {
			fmt.Fprintf(w, "data: %d\n", i)
			_ = http.NewResponseController(w).Flush()
			<-next
		}
	}, forwardAll)
	response, err := http.Get(h.url)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	for i := range 3 {
		line, err := reader.ReadString('\n')
		if err != nil || line != fmt.Sprintf("data: %d\n", i) {
			t.Fatalf("got %q, %v", line, err)
		}
		next <- struct{}{}
	}
}

// A client must be able to see that a response is not complete.
func TestBrokenResponse(t *testing.T) {
	h := start(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "part")
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}, forwardAll)
	response, err := http.Get(h.url)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if data, err := io.ReadAll(response.Body); err == nil {
		t.Errorf("got %q without an error", data)
	}
	waitFor(t, func() bool { return strings.Contains(h.log.String(), "service: ") })
}

func TestCancelledRequest(t *testing.T) {
	started, ended := make(chan struct{}), make(chan struct{})
	h := start(t, func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(ended)
	}, forwardAll)
	ctx, cancel := context.WithCancel(context.Background())
	request, _ := http.NewRequestWithContext(ctx, "GET", h.url, nil)
	go func() {
		<-started
		cancel()
	}()
	if _, err := http.DefaultClient.Do(request); err == nil {
		t.Fatal("request was not cancelled")
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		{
			t.Fatal("application was not told")
		}
	}
}

func TestLimits(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			started <- struct{}{}
			<-release
		}
		_, _ = io.Copy(io.Discard, r.Body)
	}, `
listen: {maxBodyBytes: 100, maxRequests: 1}
bufferBytes: 50
routes:
  - match: /
    flow: [{type: proxy, url: $APP}]
  - match: /timeout
    flow: [{type: proxy, url: $APP/slow, timeout: 20ms}]
  - match: /inspect
    flow: [{type: inspector, rule: "not (body() == '')"}, {type: proxy, url: $APP}]
`)
	for _, test := range []struct {
		path   string
		size   int
		length bool
		status int
	}{{"/", 100, true, 200}, {"/", 101, true, 413}, {"/", 101, false, 413}, {"/inspect", 50, true, 200}, {"/inspect", 51, true, 413}, {"/inspect", 101, false, 413}} {
		var body io.Reader = strings.NewReader(strings.Repeat("a", test.size))
		if !test.length {
			body = io.MultiReader(body)
		}
		response, err := http.Post(h.url+test.path, "", body)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != test.status {
			t.Errorf("%s with %d bytes: got %d, want %d", test.path, test.size, response.StatusCode, test.status)
		}
	}

	go func() {
		response, err := http.Get(h.url + "/slow")
		if err == nil {
			_ = response.Body.Close()
		}
	}()
	<-started
	h.expect(503, "Service Unavailable", "GET", "/")
	close(release)
	waitFor(t, func() bool { response, _ := h.send("GET", "/", ""); return response.StatusCode == 200 })
}

func TestTimeoutAndUnreachable(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	h := start(t, func(http.ResponseWriter, *http.Request) { <-release }, `
routes:
  - match: /timeout
    flow: [{type: proxy, url: $APP, timeout: 20ms}]
  - match: /unreachable
    flow: [{type: proxy, url: "http://127.0.0.1:1"}]
`)
	h.expect(504, "Gateway Timeout", "GET", "/timeout")
	h.expect(502, "Bad Gateway", "GET", "/unreachable")
}

func TestWebSocket(t *testing.T) {
	upgrader := websocket.Upgrader{}
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") == "" {
			fmt.Fprint(w, "no upgrade")
			return
		}
		conn, err := upgrader.Upgrade(w, r, http.Header{"X-User": r.Header["X-User"]})
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			kind, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			_ = conn.WriteMessage(kind, append([]byte("echo "), data...))
		}
	}, `
routes:
  - match: /
    flow:
      - {type: inspector, rule: "query('token') == 'good'"}
      - {type: transform, request: {headers: {set: {X-User: ann}}}}
      - {type: proxy, url: $APP}
`)
	address := "ws" + strings.TrimPrefix(h.url, "http")
	if _, response, err := websocket.DefaultDialer.Dial(address, nil); err == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("connection without a token: %v", err)
	}
	conn, response, err := websocket.DefaultDialer.Dial(address+"?token=good", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if response.Header.Get("X-User") != "ann" {
		t.Errorf("headers: %v", response.Header)
	}
	for _, text := range []string{"a", strings.Repeat("b", 100_000)} {
		if err := conn.WriteMessage(websocket.TextMessage, []byte(text)); err != nil {
			t.Fatal(err)
		}
		if _, data, err := conn.ReadMessage(); err != nil || string(data) != "echo "+text {
			t.Fatalf("got %d bytes, %v", len(data), err)
		}
	}
	// A client must not be able to switch to another protocol, such as h2c.
	h.expect(200, "no upgrade", "GET", "/?token=good", "Connection", "Upgrade, HTTP2-Settings", "Upgrade", "h2c", "HTTP2-Settings", "AAMAAABkAARAAAAAAAIAAAAA")

	if err := h.server.Shutdown(); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("connection is still open after shutdown")
	}
}

func TestUnexpectedProtocolSwitch(t *testing.T) {
	h := start(t, func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: other\r\n\r\n")
			_ = conn.Close()
		}
	}, forwardAll)
	h.expect(502, "Bad Gateway", "GET", "/")
	h.expect(502, "Bad Gateway", "GET", "/", "Connection", "Upgrade", "Upgrade", "websocket")
}

// gRPC needs HTTP/2 without TLS in both directions, and trailers.
func TestHTTP2(t *testing.T) {
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	backend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Trailer", "Grpc-Status")
		fmt.Fprintf(w, "%d %s %s", r.ProtoMajor, r.Header.Get("Te"), body)
		w.Header().Set("Grpc-Status", "0")
		w.Header().Set(http.TrailerPrefix+"Late", "1")
	}))
	backend.Config.Protocols = protocols
	backend.Start()
	defer backend.Close()
	h := start(t, nil, `
routes:
  - match: /
    flow: [{type: proxy, url: `+backend.URL+`, http2: true}]
`)
	client := &http.Client{Transport: &http.Transport{Protocols: protocols}}
	request, _ := http.NewRequest("POST", h.url+"/svc/Method", io.MultiReader(strings.NewReader("data")))
	request.Header.Set("Te", "trailers")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil || string(data) != "2 trailers data" || response.ProtoMajor != 2 {
		t.Errorf("got %q, %v", data, err)
	}
	if response.Trailer.Get("Grpc-Status") != "0" || response.Trailer.Get("Late") != "1" {
		t.Errorf("trailers: %v", response.Trailer)
	}
}

func TestInjectedTrailers(t *testing.T) {
	h := start(t, nil, `
routes:
  - match: /
    flow: [{type: inject, status: 202, body: "hello ${query('a')}", headers: {X-A: "${http.method(request)}"}, trailers: {X-End: "1"}}]
  - match: /empty
    flow: [{type: inject, status: 204}]
`)
	response, body := h.send("GET", "/?a=b", "")
	if response.StatusCode != 202 || body != "hello b" || response.Header.Get("X-A") != "GET" || response.Trailer.Get("X-End") != "1" {
		t.Errorf("got %d %q %v %v", response.StatusCode, body, response.Header, response.Trailer)
	}
	h.expect(204, "", "GET", "/empty")
	h.expect(202, "", "HEAD", "/")
}

func TestResponseHeaders(t *testing.T) {
	h := start(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Server", "app/1.0")
		w.Header().Set("X-Internal-A", "1")
		w.Header().Set("Etag", "1")
		fmt.Fprint(w, "body")
	}, `
routes:
  - match: /
    flow:
      - {type: proxy, url: $APP}
      - type: transform
        response:
          headers:
            remove: [Server, X-Internal-*]
            set: {X-Frame-Options: DENY}
            add: {Vary: Origin, X-None: ""}
  - match: /split
    flow: [{type: transform, request: {headers: {set: {X-A: "${query('a')}"}}}}, {type: proxy, url: $APP}]
`)
	response, body := h.send("GET", "/", "")
	header := response.Header
	if body != "body" || header.Get("Server") != "" || header.Get("X-Internal-A") != "" || header.Get("X-Frame-Options") != "DENY" || header.Get("Vary") != "Origin" || header.Get("Etag") != "1" || header.Values("X-None") != nil {
		t.Errorf("got %q %v", body, header)
	}
	h.expect(500, "", "GET", "/split?a=1%0d%0aX-Admin:1")
}

func TestReload(t *testing.T) {
	h := start(t, nil, "routes: [{match: /, flow: [{type: inject, body: old}]}]")
	h.expect(200, "old", "GET", "/")
	cfg, built := build(t, "routes: [{match: /, flow: [{type: inject, body: new}]}]", slog.Default())
	if err := h.server.Use(cfg, built); err != nil {
		t.Fatal(err)
	}
	h.expect(200, "new", "GET", "/")
	if err := h.server.Use(&config.Config{TrustedProxies: []string{"x"}}, built); err == nil {
		t.Error("invalid networks were accepted")
	}
}

func TestMetrics(t *testing.T) {
	h := start(t, func(http.ResponseWriter, *http.Request) {}, `
routes:
  - {name: a, match: /a, flow: [{type: proxy, url: $APP}]}
  - {name: b, match: /b, flow: [{type: inspector, id: check, rule: "false"}, {type: proxy, url: $APP}]}
`)
	h.expect(200, "", "GET", "/a")
	h.expect(200, "", "INVENTED", "/a")
	h.expect(403, "", "GET", "/b")
	h.expect(404, "", "GET", "/c")
	want := `
# HELP kontrol_filter_failures_total Failures of filters, also those that were handled.
# TYPE kontrol_filter_failures_total counter
kontrol_filter_failures_total{filter="check",route="b"} 1
# HELP kontrol_requests_total Requests by route, method and status.
# TYPE kontrol_requests_total counter
kontrol_requests_total{method="GET",route="a",status="200"} 1
kontrol_requests_total{method="GET",route="b",status="403"} 1
kontrol_requests_total{method="GET",route="none",status="404"} 1
kontrol_requests_total{method="OTHER",route="a",status="200"} 1
`
	waitFor(t, func() bool {
		return testutil.GatherAndCompare(h.metrics, strings.NewReader(want), "kontrol_filter_failures_total", "kontrol_requests_total") == nil
	})
	if _, err := server.NewMetrics(h.metrics); err == nil {
		t.Error("metrics were registered twice")
	}
}

func TestLifecycle(t *testing.T) {
	var _ vapor.Server = (*server.Server)(nil)
	unused := server.New()
	if err := unused.Shutdown(); err != nil || unused.Wait() != nil || unused.Addr() != nil {
		t.Errorf("got %v", err)
	}
	if unused.HandleFunc("/", nil) != server.ErrNotSupported {
		t.Error("HandleFunc is supported")
	}
	recorder := httptest.NewRecorder()
	unused.ServeHTTP(recorder, httptest.NewRequest("GET", "/", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Errorf("without routes: got %d", recorder.Code)
	}

	release, started := make(chan struct{}), make(chan struct{})
	h := start(t, func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		fmt.Fprint(w, "done")
	}, forwardAll)
	if err := h.server.Listen("127.0.0.1:0"); err == nil {
		t.Error("server was started twice")
	}
	if err := server.New().Listen(h.server.Addr().String()); err == nil {
		t.Error("address was used twice")
	}
	result := make(chan string)
	go func() {
		_, body := h.send("GET", "/", "")
		result <- body
	}()
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	stopped := make(chan error)
	go func() { stopped <- h.server.Shutdown() }()
	time.Sleep(20 * time.Millisecond)
	close(release)
	if body := <-result; body != "done" {
		t.Errorf("running request: got %q", body)
	}
	if err := <-stopped; err != nil || h.server.Wait() != nil {
		t.Errorf("got %v", err)
	}
	if err := h.server.ShutdownContext(ctx); err != nil {
		t.Errorf("second shutdown: %v", err)
	}
}

func TestShutdownTimeout(t *testing.T) {
	release, started := make(chan struct{}), make(chan struct{})
	defer close(release)
	h := start(t, func(http.ResponseWriter, *http.Request) {
		close(started)
		<-release
	}, `
routes:
  - match: /
    flow: [{type: background, flow: [{type: http, url: $APP}]}, {type: inject}]
`)
	h.expect(200, "", "GET", "/")
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := h.server.ShutdownContext(ctx); err == nil {
		t.Error("expected an error")
	}
}

// waitFor waits until fn returns true.
func waitFor(t *testing.T, fn func() bool) {
	t.Helper()
	for range 500 {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition was not met")
}
