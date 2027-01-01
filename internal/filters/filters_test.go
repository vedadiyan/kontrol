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

// Package filters_test tests what cannot be seen from outside the server.
package filters_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/vedadiyan/kontrol/internal/filters/background"
	"github.com/vedadiyan/kontrol/internal/filters/cache"
	"github.com/vedadiyan/kontrol/internal/filters/fail"
	_http "github.com/vedadiyan/kontrol/internal/filters/http"
	"github.com/vedadiyan/kontrol/internal/filters/inspector"
	"github.com/vedadiyan/kontrol/internal/filters/log"
	"github.com/vedadiyan/kontrol/internal/filters/ratelimit"
	"github.com/vedadiyan/kontrol/internal/filters/retry"
	"github.com/vedadiyan/kontrol/internal/filters/service"
	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/rule"
)

type brokenCache struct{ err error }

func (b brokenCache) Get(string) (*pipeline.Response, error) { return nil, b.err }

func (b brokenCache) Set(string, *pipeline.Response, time.Duration) error { return b.err }

func template(t *testing.T, text string) *rule.Template {
	t.Helper()
	out, err := rule.CompileTemplate(text)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

type (
	// clock tells the time in a variable.
	clock struct{ now *time.Time }

	// noFailure accepts every status.
	noFailure struct{}

	// filterFunc is a filter that runs a function.
	filterFunc func() error
)

func (c clock) Now() time.Time { return *c.now }

func (noFailure) IsFailure(int) bool { return false }

func (f filterFunc) Do(context.Context, pipeline.ResponseNode, *http.Request) error { return f() }
func (f filterFunc) Id() string                                                     { return "test" }

// do runs a filter with a new request.
func do(filter pipeline.Filter, headers ...string) (*pipeline.State, *http.Request, error) {
	request := httptest.NewRequest("GET", "/path?a=1", nil)
	for i := 0; i < len(headers); i += 2 {
		request.Header.Add(headers[i], headers[i+1])
	}
	state := &pipeline.State{Body: pipeline.NewBody(nil, 0, 0, false)}
	return state, request, filter.Do(pipeline.WithState(context.Background(), state), pipeline.DefaultResponseNode(nil), request)
}

func TestRateLimit(t *testing.T) {
	now := time.Unix(0, 0)
	filter := ratelimit.New("rate", template(t, "${header('X-User')}"), 2, time.Second, ratelimit.WithBurst(3), ratelimit.WithMaxKeys(2), ratelimit.WithClock(clock{&now}))
	accepted := func(user string, n int) int {
		out := 0
		for range n {
			_, _, err := do(filter, "X-User", user)
			if err == nil {
				out++
				continue
			}
			if status, header := pipeline.StatusOf(err); status != http.StatusTooManyRequests || header.Get("Retry-After") != "1" {
				t.Errorf("got %v, %v", err, header)
			}
		}
		return out
	}
	if a, b := accepted("a", 5), accepted("b", 1); a != 3 || b != 1 {
		t.Errorf("accepted %d and %d", a, b)
	}
	now = now.Add(time.Second)
	if a := accepted("a", 5); a != 2 {
		t.Errorf("after a second: accepted %d", a)
	}
	now = now.Add(time.Hour)
	if a := accepted("a", 5); a != 3 {
		t.Errorf("after an hour: accepted %d", a)
	}
	for i := range 10 {
		if got := accepted(fmt.Sprint(i), 1); got != 1 {
			t.Errorf("key %d: accepted %d", i, got)
		}
	}
	if _, _, err := do(ratelimit.New("rate", template(t, "a${header()}"), 1, time.Second)); err == nil {
		t.Error("a request without a key was accepted")
	}
}

func TestMemory(t *testing.T) {
	memory := cache.NewMemory(1000)
	set := func(key string, size int, ttl time.Duration) {
		if err := memory.Set(key, &pipeline.Response{StatusCode: 200, Header: http.Header{"A": {"b"}}, Body: make([]byte, size)}, ttl); err != nil {
			t.Fatal(err)
		}
	}
	has := func(key string) bool {
		_, err := memory.Get(key)
		return err == nil
	}
	set("a", 200, time.Minute)
	set("b", 200, time.Minute)
	if !has("a") || !has("b") || has("c") {
		t.Fatal("responses are missing")
	}
	_ = has("a")
	set("c", 200, time.Minute)
	if !has("a") || has("b") || !has("c") {
		t.Error("the wrong response was removed")
	}
	set("a", 2000, time.Minute)
	if has("a") || !has("c") {
		t.Error("a response that is too large must only remove the old one")
	}
	set("d", 1, -time.Second)
	if has("d") {
		t.Error("an old response was returned")
	}
}

func TestCacheErrors(t *testing.T) {
	broken := errors.New("broken")
	key, noKey := template(t, "a"), template(t, "${header()}")
	run := func(kind cache.CacheType, key *rule.Template, store cache.Cache, response *pipeline.Response) error {
		ctx := pipeline.WithState(context.Background(), &pipeline.State{BufferLimit: 3})
		return cache.New("cache", kind, key, store).Do(ctx, pipeline.DefaultResponseNode(response), httptest.NewRequest("GET", "/", nil))
	}
	response := func(body io.Reader) *pipeline.Response {
		return &pipeline.Response{StatusCode: 200, Stream: io.NopCloser(body), ContentLength: -1}
	}
	if err := run(cache.CACHE_GET, key, cache.NewMemory(1000), nil); !errors.Is(err, cache.ErrNotFound) {
		t.Errorf("got %v", err)
	}
	for _, kind := range []cache.CacheType{cache.CACHE_GET, cache.CACHE_SET} {
		if err := run(kind, noKey, cache.NewMemory(1000), response(strings.NewReader("a"))); err == nil {
			t.Error("a key that cannot be computed was used")
		}
		if err := run(kind, key, brokenCache{broken}, response(strings.NewReader("a"))); !errors.Is(err, broken) {
			t.Errorf("got %v", err)
		}
	}
	if err := run(cache.CACHE_SET, key, cache.NewMemory(1000), response(io.MultiReader(brokenReader{broken}))); !errors.Is(err, broken) {
		t.Errorf("got %v", err)
	}
	large := response(strings.NewReader("large"))
	if err := run(cache.CACHE_SET, key, brokenCache{broken}, large); err != nil {
		t.Errorf("large response: %v", err)
	}
	if data, _ := io.ReadAll(large.Stream); string(data) != "large" {
		t.Errorf("large response was damaged: %q", data)
	}
	defer func() {
		if recover() == nil {
			t.Error("an unknown type was accepted")
		}
	}()
	cache.New("cache", 7, key, nil)
}

type brokenReader struct{ err error }

func (b brokenReader) Read([]byte) (int, error) { return 0, b.err }

func TestRetryErrors(t *testing.T) {
	if _, _, err := do(retry.New("retry", time.Millisecond, 1)); err == nil {
		t.Error("retry without a failed filter succeeded")
	}
	failing, err := inspector.New("rule", "false")
	if err != nil {
		t.Fatal(err)
	}
	failing.OnFail(retry.New("retry", time.Hour, 1))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := failing.Do(ctx, pipeline.DefaultResponseNode(nil), httptest.NewRequest("GET", "/", nil)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
}

func TestInspectorErrors(t *testing.T) {
	if _, err := inspector.New("rule", "a ||"); err == nil {
		t.Error("an invalid rule was accepted")
	}
	filter, err := inspector.New("rule", "header('A')")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := do(filter, "A", "true"); err == nil {
		t.Error("a text was accepted as true")
	}
}

func TestLog(t *testing.T) {
	out := new(strings.Builder)
	logger := slog.New(slog.NewTextHandler(out, nil))
	for _, filter := range []pipeline.Filter{
		log.New("a", template(t, "seen ${header('A')}"), log.WithLogger(logger)),
		log.New("b", template(t, "hidden"), log.WithLogger(logger), log.WithLevel(slog.LevelDebug)),
		log.New("c", template(t, "${header()}"), log.WithLogger(logger)),
	} {
		if _, _, err := do(filter, "A", "b\nc"); err != nil {
			t.Error(err)
		}
	}
	if got := out.String(); !strings.Contains(got, `msg="seen b\nc"`) || strings.Contains(got, "hidden") || !strings.Contains(got, "log message failed") {
		t.Errorf("got %s", got)
	}
}

func TestBackgroundPanic(t *testing.T) {
	done := make(chan struct{})
	filter := filterFunc(func() error {
		defer close(done)
		panic("test")
	})
	if _, _, err := do(background.New("bg", filter, background.WithLogger(slog.New(slog.DiscardHandler)))); err != nil {
		t.Error(err)
	}
	<-done

	// The flow still runs if the body does not fit in memory.
	seen := make(chan struct{})
	filter = filterFunc(func() error {
		close(seen)
		return nil
	})
	state := &pipeline.State{Body: pipeline.NewBody(io.NopCloser(strings.NewReader("large")), 5, 1, true)}
	run := background.New("bg", filter, background.WithLogger(slog.New(slog.DiscardHandler)))
	if err := run.Do(pipeline.WithState(context.Background(), state), pipeline.DefaultResponseNode(nil), httptest.NewRequest("GET", "/", nil)); err != nil {
		t.Error(err)
	}
	<-seen
}

func TestFail(t *testing.T) {
	if _, _, err := do(fail.New()); !errors.Is(err, fail.ErrNoFailure) {
		t.Errorf("got %v", err)
	}
}

func TestHTTPOptions(t *testing.T) {
	var got *http.Request
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.WriteHeader(http.StatusNotFound)
	}))
	defer backend.Close()
	target, _ := url.Parse(backend.URL + "/check?b=2")
	if _, _, err := do(_http.New("http", target, _http.WithOptions(service.Options{Method: "POST", FailOn: noFailure{}, Timeout: time.Minute}), _http.WithPreserveHost())); err != nil {
		t.Fatal(err)
	}
	if got.Method != "POST" || got.Host != "example.com" || got.RequestURI != "/check?b=2" || got.Header.Get("X-Forwarded-Uri") != "/path?a=1" || got.UserAgent() != "" {
		t.Errorf("got %s %s %s %v", got.Method, got.Host, got.RequestURI, got.Header)
	}
}
