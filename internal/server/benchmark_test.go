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
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"

	"github.com/vedadiyan/kontrol/internal/config"
	"github.com/vedadiyan/kontrol/internal/filters/cache"
	"github.com/vedadiyan/kontrol/internal/server"
)

type (
	// answer is a transport that always returns the same response, so that a benchmark
	// only measures the proxy.
	answer struct{}

	// sink is a ResponseWriter that ignores the body.
	sink struct{ header http.Header }
)

func (answer) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{"Content-Type": {"text/plain"}, "Content-Length": {"5"}}, Body: io.NopCloser(strings.NewReader("hello")), ContentLength: 5, Request: r}, nil
}

func (s *sink) Header() http.Header         { return s.header }
func (s *sink) Write(p []byte) (int, error) { return len(p), nil }
func (s *sink) WriteHeader(int)             {}

func benchmark(b *testing.B, handler http.Handler) {
	b.Helper()
	b.ReportAllocs()
	for b.Loop() {
		request := httptest.NewRequest("GET", "/users/42?a=1", nil)
		request.Header["Accept"] = []string{"*/*"}
		handler.ServeHTTP(&sink{make(http.Header)}, request)
	}
}

func BenchmarkReverseProxy(b *testing.B) {
	target, _ := url.Parse("http://127.0.0.1:3000")
	benchmark(b, &httputil.ReverseProxy{Transport: answer{}, Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		r.SetXForwarded()
	}})
}

func BenchmarkKontrol(b *testing.B) {
	for name, flow := range map[string]string{
		"Proxy": `{type: proxy, url: "http://127.0.0.1:3000"}`,
		"Rule":  `{type: inspector, rule: "http.method(request) == 'GET' and header('Accept') != ''"}, {type: proxy, url: "http://127.0.0.1:3000"}`,
	} {
		b.Run(name, func(b *testing.B) {
			cfg, err := config.Parse([]byte("routes: [{match: '/users/{id}', flow: [" + flow + "]}]"))
			if err != nil {
				b.Fatal(err)
			}
			built, err := cfg.Build(&config.Resources{Cache: cache.NewMemory(1000), Logger: slog.New(slog.DiscardHandler), Transport: answer{}})
			if err != nil {
				b.Fatal(err)
			}
			handler := server.New(server.WithLogger(slog.New(slog.DiscardHandler)))
			if err := handler.Use(cfg, built); err != nil {
				b.Fatal(err)
			}
			benchmark(b, handler)
		})
	}
}
