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

package app

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vedadiyan/kontrol/internal/config"
)

type buffer struct {
	mut  sync.Mutex
	data bytes.Buffer
}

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

// freeAddress returns an address that nobody uses.
func freeAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
}

func get(url string) string {
	response, err := http.Get(url)
	if err != nil {
		return err.Error()
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(response.Body)
	return string(data)
}

func waitFor(t *testing.T, what string, fn func() bool) {
	t.Helper()
	for range 500 {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s did not happen", what)
}

func TestRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kontrol.yaml")
	address, admin := freeAddress(t), freeAddress(t)
	write := func(body string, extra string) {
		text := "listen: {address: '" + address + "'}\nadmin: {address: '" + admin + "'}\nshutdown: {delay: 0s}\nreload: 1s\n" + extra + "routes: [{match: /, flow: [{type: inject, body: '" + body + "'}]}]\n"
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("first", "")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	log := new(buffer)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error)
	go func() { done <- Run(ctx, path, cfg, log) }()

	waitFor(t, "start", func() bool { return get("http://"+address) == "first" })
	waitFor(t, "readiness", func() bool { return strings.HasPrefix(get("http://"+admin+"/readyz"), "ok") })
	write("second", "log: {format: text}\n")
	waitFor(t, "reload", func() bool { return get("http://"+address) == "second" })
	waitFor(t, "hint", func() bool { return strings.Contains(log.String(), "need a restart") })
	write("third", "typo: 1\n")
	waitFor(t, "error", func() bool { return strings.Contains(log.String(), "new configuration is invalid") })
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if body := get("http://" + address); body != "second" {
		t.Errorf("after an invalid configuration: got %q", body)
	}
	metrics := get("http://" + admin + "/metrics")
	for _, want := range []string{`kontrol_config_reloads_total{result="success"} 1`, `kontrol_config_reloads_total{result="failure"} 1`, "go_goroutines"} {
		if !strings.Contains(metrics, want) {
			t.Errorf("metrics do not contain %s", want)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("shutdown: %v", err)
	}
}

// A change of a .proto file is a change of the configuration.
func TestProtoReload(t *testing.T) {
	dir := t.TempDir()
	path, proto := filepath.Join(dir, "kontrol.yaml"), filepath.Join(dir, "a.proto")
	address, admin := freeAddress(t), freeAddress(t)
	write := func(path string, text string) {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const message = "syntax = \"proto3\"; package a; message A { "
	write(proto, message+"string x = 1; }")
	write(path, "listen: {address: '"+address+"'}\nadmin: {address: '"+admin+"'}\nshutdown: {delay: 0s}\nreload: 1s\nproto: "+proto+`
routes: [{match: /, flow: [{type: inject, message: a.A, body: {x: v}}, {type: inject, body: "${keys}"}]}]
`)
	text, _ := os.ReadFile(path)
	write(path, strings.Replace(string(text), "${keys}", "x ${message(response).x == null} y ${message(response).y == null}", 1))
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	log := new(buffer)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error)
	go func() { done <- Run(ctx, path, cfg, log) }()
	waitFor(t, "start", func() bool { return get("http://"+address) == "x false y true" })
	write(proto, "broken")
	waitFor(t, "error", func() bool { return strings.Contains(log.String(), "new configuration is invalid") })
	if body := get("http://" + address); body != "x false y true" {
		t.Errorf("got %q", body)
	}
	write(proto, message+"string x = 1; string y = 2; }")
	waitFor(t, "reload", func() bool { return get("http://"+address) == "x false y false" })
	cancel()
	if err := <-done; err != nil {
		t.Errorf("shutdown: %v", err)
	}
}

func TestRunErrors(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	for name, change := range map[string]func(*config.Config){
		"level":   func(c *config.Config) { c.Log.Level = "x" },
		"flow":    func(c *config.Config) { c.Routes[0].Flow[0].Type = "x" },
		"network": func(c *config.Config) { c.TrustedProxies = []string{"x"} },
		"port":    func(c *config.Config) { c.Listen.Address = listener.Addr().String() },
	} {
		cfg, err := config.Parse([]byte("routes: [{match: /, flow: [{type: inject}]}]\nlog: {format: text}\nshutdown: {delay: 0s}\nadmin: {address: '127.0.0.1:0'}"))
		if err != nil {
			t.Fatal(err)
		}
		change(cfg)
		if err := Run(context.Background(), "", cfg, io.Discard); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}
