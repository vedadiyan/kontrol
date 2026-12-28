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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/vedadiyan/kontrol/internal/app"
	"github.com/vedadiyan/kontrol/internal/config"
	"github.com/vedadiyan/kontrol/internal/store"
	"github.com/vedadiyan/kontrol/internal/testenv"
)

// faulty is a journal that can fail in several ways.
type faulty struct {
	store.Journal
	createErr atomic.Bool
	updateErr atomic.Bool
	removeErr atomic.Bool
	// lostAnswer stores a change, but returns an error.
	lostAnswer atomic.Bool
	// stolen lets another pod take over before the next change.
	stolen atomic.Bool
}

var errStore = errors.New("store is down")

func (f *faulty) Create(ctx context.Context, id string, data []byte) (uint64, error) {
	if f.createErr.Load() {
		return 0, errStore
	}
	return f.Journal.Create(ctx, id, data)
}

func (f *faulty) Update(ctx context.Context, id string, data []byte, revision uint64) (uint64, error) {
	if f.updateErr.Load() {
		return 0, errStore
	}
	if f.stolen.Swap(false) {
		if _, err := f.Journal.Update(ctx, id, []byte(`{"version":1,"owner":"other"}`), revision); err != nil {
			return 0, err
		}
	}
	out, err := f.Journal.Update(ctx, id, data, revision)
	if err == nil && f.lostAnswer.Swap(false) {
		return 0, errStore
	}
	return out, err
}

func (f *faulty) Remove(ctx context.Context, id string, revision uint64) error {
	if f.removeErr.Swap(false) {
		return errStore
	}
	if f.stolen.Swap(false) {
		if _, err := f.Journal.Update(ctx, id, []byte(`{"version":1,"owner":"other"}`), revision); err != nil {
			return err
		}
	}
	return f.Journal.Remove(ctx, id, revision)
}

const durable = `
store: {type: redis, url: "redis://unused:1"}
rollback: {attempts: 1, interval: 1ms, lease: 3s, maxAge: 1h}
routes:
  - name: orders
    match: /
    flow:
      - {type: http, id: a, url: $APP/a, vars: {a: "${json.parse(http.body(response)).token}"}, rollback: [{type: http, method: DELETE, url: $APP/a, body: "${vars.a}"}]}
      - {type: http, id: b, url: $APP/b, rollback: [{type: http, method: DELETE, url: $APP/b}]}
      - {type: http, id: c, url: $APP/c}
      - {type: inject, status: 201}
`

// durableApp is a set of services that remember what they have done.
type durableApp struct {
	calls
	fail   atomic.Bool
	refuse atomic.Bool
}

func (a *durableApp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if r.Method == http.MethodDelete {
		if a.refuse.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		a.add("undo %s %s", r.URL.Path, body)
		return
	}
	a.add("do %s", r.URL.Path)
	if r.URL.Path == "/c" && a.fail.Load() {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	fmt.Fprint(w, `{"token":"t"}`)
}

func TestStoreFailures(t *testing.T) {
	services := new(durableApp)
	memory := store.NewMemory(3 * time.Second)
	journal := &faulty{Journal: memory.Journal()}
	h := startWith(t, services.ServeHTTP, durable, journal)
	all := []string{"do /a", "do /b", "do /c"}
	undo := []string{"undo /b ", "undo /a t"}
	empty := func() bool {
		ids, _ := memory.Journal().Unleased(context.Background())
		return len(ids) == 0
	}
	for _, test := range []struct {
		name   string
		set    func()
		status int
		want   []string
	}{
		{"success", func() {}, 201, all},
		{"failure", func() { services.fail.Store(true) }, 502, slices.Concat(all, undo)},
		// Nothing may be done that could not be undone.
		{"no record", func() { journal.createErr.Store(true) }, 503, nil},
		{"no update", func() { journal.updateErr.Store(true) }, 503, []string{"do /a", "undo /a t"}},
		{"lost answer to an update", func() { journal.lostAnswer.Store(true) }, 503, []string{"do /a", "undo /a t"}},
		// The client must not get a success that could be undone later.
		{"no commit", func() { journal.removeErr.Store(true) }, 503, slices.Concat(all, undo)},
		// The other pod undoes what is in the record. This one only does the rest.
		{"taken over", func() { journal.stolen.Store(true) }, 503, []string{"do /a", "undo /a t"}},
	} {
		services.take()
		services.fail.Store(false)
		journal.createErr.Store(false)
		journal.updateErr.Store(false)
		test.set()
		h.expect(test.status, "", "GET", "/")
		var got []string
		waitFor(t, func() bool { got = append(got, services.take()...); return len(got) >= len(test.want) })
		time.Sleep(30 * time.Millisecond)
		if got = append(got, services.take()...); !slices.Equal(got, test.want) {
			t.Errorf("%s: got %q, want %q", test.name, got, test.want)
		}
		if test.name != "taken over" && test.name != "no update" && !empty() {
			t.Errorf("%s: a record is left", test.name)
		}
	}
}

// If another pod has taken over at the end, it also undoes everything.
func TestTakenOverAtTheEnd(t *testing.T) {
	services := new(durableApp)
	journal := &faulty{Journal: store.NewMemory(3 * time.Second).Journal()}
	// The last change of the record is its removal.
	h := startWith(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/steal" {
			journal.stolen.Store(true)
		}
		services.ServeHTTP(w, r)
	}, strings.ReplaceAll(durable, "/c}", "/steal}"), journal)
	h.expect(503, "", "GET", "/")
	time.Sleep(50 * time.Millisecond)
	if got := services.take(); !slices.Equal(got, []string{"do /a", "do /b", "do /steal"}) {
		t.Errorf("got %q", got)
	}
}

func TestGivenUp(t *testing.T) {
	url := testenv.Redis(t)
	services := new(durableApp)
	services.fail.Store(true)
	services.refuse.Store(true)
	text := strings.ReplaceAll(strings.ReplaceAll(durable, "redis://unused:1", url), "maxAge: 1h", "maxAge: 1ms")
	cfg, err := config.Parse([]byte(strings.ReplaceAll(text, "$APP", "http://127.0.0.1:1")))
	if err != nil {
		t.Fatal(err)
	}
	storage, err := cfg.OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	h := startWith(t, services.ServeHTTP, text, storage.Journal())
	h.expect(502, "", "GET", "/")
	ctx := context.Background()
	out := new(bytes.Buffer)
	waitFor(t, func() bool {
		out.Reset()
		if err := app.ListRollbacks(ctx, cfg, out); err != nil {
			t.Fatal(err)
		}
		return out.Len() != 0
	})
	if text := out.String(); !strings.Contains(text, `"route":"orders"`) || !strings.Contains(text, `"filters":["a","b"]`) || strings.Contains(text, `"t"`) {
		t.Errorf("got %s", text)
	}
	if got := testutil.CollectAndCount(h.metrics, "kontrol_rollbacks_total"); got != 2 {
		t.Errorf("%d metrics", got)
	}

	services.refuse.Store(false)
	services.take()
	if err := app.RetryRollbacks(ctx, cfg, "missing", out); err == nil {
		t.Error("an unknown id was accepted")
	}
	if err := app.RetryRollbacks(ctx, cfg, "all", out); err != nil || !strings.Contains(out.String(), "tried again") {
		t.Fatalf("got %v, %s", err, out)
	}
	var got []string
	for range 200 {
		if got = append(got, services.take()...); len(got) >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !slices.Equal(got, []string{"undo /b ", "undo /a t"}) {
		t.Errorf("got %q", got)
	}
	none := &config.Config{}
	if app.ListRollbacks(ctx, none, out) == nil || app.RetryRollbacks(ctx, none, "all", out) == nil {
		t.Error("commands without a store succeeded")
	}
}

// A record that cannot be used must be reported, and must not stop the others.
func TestDamagedRecords(t *testing.T) {
	services := new(durableApp)
	memory := store.NewMemory(3 * time.Second)
	journal := memory.Journal()
	ctx := context.Background()
	step := func(key string, url string) string {
		return `{"key":"` + key + `","id":"a","response":{"status":200},"request":{"method":"GET","url":"` + url + `"}}`
	}
	now := time.Now().Format(time.RFC3339)
	for id, data := range map[string]string{
		"garbage": "x",
		"version": `{"version":9}`,
		"unknown": `{"version":1,"created":"` + now + `","steps":[` + step("orders/missing", "/") + `]}`,
		"old":     `{"version":1,"created":"2001-01-01T00:00:00Z","steps":[` + step("orders/missing", "/") + `]}`,
		"url":     `{"version":1,"created":"` + now + `","steps":[` + step("orders/a", ":") + `]}`,
		"later":   `{"version":1,"created":"` + now + `","next":"2999-01-01T00:00:00Z","steps":[` + step("orders/a", "/") + `]}`,
		"empty":   `{"version":1,"created":"` + now + `"}`,
		"good":    `{"version":1,"created":"` + now + `","vars":{"a":"token","l":[1,true,null,{"b":"c"}]},"steps":[` + step("orders/a", "/") + `]}`,
	} {
		if _, err := journal.Create(ctx, id, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	h := startWith(t, services.ServeHTTP, durable, journal)
	var got []string
	waitFor(t, func() bool {
		got = append(got, services.take()...)
		return slices.Equal(got, []string{"undo /a token"})
	})
	waitFor(t, func() bool {
		ids, _ := journal.Unleased(ctx)
		return !slices.Contains(ids, "empty") && !slices.Contains(ids, "old")
	})
	log := h.log.String()
	for _, want := range []string{"record garbage", "unknown version 9", `rollback \"orders/missing\"`, "record url"} {
		if !strings.Contains(log, want) {
			t.Errorf("log does not contain %s", want)
		}
	}
	if found, _ := journal.Buried(ctx); len(found) == 0 || found["old"] == nil {
		t.Errorf("buried: %v", found)
	}
	ids, _ := journal.Unleased(ctx)
	if !slices.Contains(ids, "later") {
		t.Errorf("left: %q", ids)
	}
}

// The example must undo everything that can have happened, also if the last service
// has not answered.
func TestSagaExample(t *testing.T) {
	text, err := os.ReadFile("../../examples/saga/kontrol.yaml")
	if err != nil {
		t.Fatal(err)
	}
	broker := testenv.NATS(t)
	conn, err := nats.Connect(broker)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	log := new(calls)
	var mode atomic.Value
	keys := make(chan string, 10)
	for _, subject := range []string{"stock.reserve", "stock.release"} {
		if _, err := conn.Subscribe(subject, func(m *nats.Msg) {
			log.add("%s", m.Subject)
			_ = m.Respond([]byte(`{"token":"s"}`))
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	config := strings.NewReplacer("nats://nats:4222", broker, "replicas: 3", "replicas: 1", "http://auth", "$APP", "http://payment", "$APP", "http://shipping", "$APP",
		"id: shipping\n", "id: shipping\n        timeout: 200ms\n").Replace(string(text))
	h := start(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/check" {
			return
		}
		var body struct{ Key string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		keys <- body.Key
		log.add("%s", r.URL.Path)
		if r.URL.Path == "/shipments" {
			switch mode.Load() {
			case "slow":
				{
					<-r.Context().Done()
					return
				}
			case "refused":
				{
					w.WriteHeader(http.StatusUnprocessableEntity)
					return
				}
			}
		}
		_, _ = w.Write([]byte(`{"id":"i"}`))
	}, config)

	done := []string{"stock.reserve", "/charge", "/shipments"}
	for _, test := range []struct {
		mode   string
		status int
		undone []string
	}{
		{"", 201, nil},
		{"slow", 409, []string{"/shipments/cancel", "/refund", "stock.release"}},
		{"refused", 409, []string{"/refund", "stock.release"}},
	} {
		mode.Store(test.mode)
		response, body := h.send("POST", "/orders", `{"items":[1],"card":"c","address":"a"}`)
		if response.StatusCode != test.status {
			t.Fatalf("%q: got %d %s\n%s", test.mode, response.StatusCode, body, h.log)
		}
		want := append(slices.Clone(done), test.undone...)
		var got []string
		waitFor(t, func() bool {
			got = append(got, log.take()...)
			return len(got) >= len(want)
		})
		time.Sleep(100 * time.Millisecond)
		if got = append(got, log.take()...); !slices.Equal(got, want) {
			t.Errorf("%q: got %q, want %q", test.mode, got, want)
		}
		first := <-keys
		for len(keys) != 0 {
			if key := <-keys; key != first || key == "" {
				t.Errorf("%q: got the keys %q and %q", test.mode, first, key)
			}
		}
	}
}
