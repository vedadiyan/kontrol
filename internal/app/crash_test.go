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
	"github.com/vedadiyan/protolizer"

	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vedadiyan/kontrol/internal/testenv"
	"github.com/vedadiyan/kontrol/internal/testenv/orders"
)

// pod is a process of Kontrol.
type pod struct {
	command *exec.Cmd
	url     string
	log     *buffer
}

// startPod starts the real command.
func startPod(t *testing.T, binary string, config string) *pod {
	t.Helper()
	out := &pod{log: new(buffer)}
	address, admin := testenv.Address(t), testenv.Address(t)
	path := filepath.Join(t.TempDir(), "kontrol.yaml")
	text := "listen: {address: '" + address + "'}\nadmin: {address: '" + admin + "'}\nshutdown: {delay: 0s, timeout: 5s}\n" + config
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	out.url = "http://" + address
	out.command = exec.Command(binary, "-config", path)
	out.command.Stdout, out.command.Stderr = out.log, out.log
	if err := out.command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(out.kill)
	waitFor(t, "start", func() bool { return strings.HasPrefix(get("http://"+admin+"/readyz"), "ok") })
	return out
}

// kill ends the process at once.
func (p *pod) kill() {
	_ = p.command.Process.Kill()
	_ = p.command.Wait()
}

// A pod is killed after it has called two services. Another one has to undo that,
// with the tokens that only the first one has received.
func TestKilledPod(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "kontrol")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if output, err := exec.Command("go", "build", "-o", binary, "../..").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	proto, err := filepath.Abs("../testenv/orders/orders.proto")
	if err != nil {
		t.Fatal(err)
	}
	for name, start := range map[string]func(testing.TB) string{"jetstream": testenv.NATS, "redis": testenv.Redis} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var mut sync.Mutex
			var undone []string
			broken := true
			hanging := make(chan struct{}, 10)
			services := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				mut.Lock()
				defer mut.Unlock()
				switch {
				case r.Method == http.MethodDelete:
					{
						if r.URL.Path == "/stock" && broken {
							w.WriteHeader(http.StatusServiceUnavailable)
							return
						}
						if r.URL.Path == "/payment" {
							// This service only knows protobuf.
							var release orders.Release
							if err := protolizer.StaticCodec().Unmarshal(body, &release); err != nil {
								t.Error(err)
							}
							body = []byte(release.RollbackToken)
						}
						undone = append(undone, fmt.Sprintf("%s %s %s %s", r.URL.Path, body, r.Header.Get("X-User"), r.Header.Get("X-Forwarded-For")))
					}
				case r.URL.Path == "/payment":
					{
						data, err := protolizer.StaticCodec().Marshal(&orders.Reserved{RollbackToken: "token of /payment"})
						if err != nil {
							t.Error(err)
						}
						w.Header().Set("Content-Type", "application/protobuf")
						_, _ = w.Write(data)
					}
				case r.URL.Path == "/slow":
					{
						hanging <- struct{}{}
						mut.Unlock()
						<-r.Context().Done()
						mut.Lock()
					}
				default:
					{
						fmt.Fprintf(w, `{"token":"token of %s"}`, r.URL.Path)
					}
				}
			}))
			defer services.Close()
			config := strings.ReplaceAll(`
store: {url: "`+start(t)+`", encryptionKey: a2tra2tra2tra2tra2tra2tra2tra2tra2tra2tra2s=}
proto: `+proto+`
rollback: {attempts: 2, interval: 10ms, lease: 3s}
routes:
  - match: POST /orders/{id}
    flow:
      - type: http
        id: stock
        url: $APP/stock
        vars: {stock: "${json.parse(http.body(response)).token}"}
        rollback: [{type: http, method: DELETE, url: $APP/stock, body: "${vars.stock} for ${param('id')}"}]
      - type: http
        id: payment
        url: $APP/payment
        response: orders.v1.Reserved
        rollback: [{type: http, method: DELETE, url: $APP/payment, request: orders.v1.Release, body: {rollbackToken: "${message(response).rollbackToken} after ${http.status(service('stock'))}"}}]
      - {type: http, url: $APP/slow, when: "query('slow') == '1'"}
      - {type: inject, status: 201}
`, "$APP", services.URL)
			first, second := startPod(t, binary, config), startPod(t, binary, config)

			// A request that is successful must never be undone.
			response, err := http.Post(second.url+"/orders/1", "", nil)
			if err != nil || response.StatusCode != http.StatusCreated {
				t.Fatalf("got %v, %v\n%s", response, err, second.log)
			}
			_ = response.Body.Close()

			go func() {
				request, _ := http.NewRequest("POST", first.url+"/orders/42?slow=1", nil)
				request.Header.Set("X-User", "ann")
				if response, err := http.DefaultClient.Do(request); err == nil {
					_ = response.Body.Close()
				}
			}()
			<-hanging
			first.kill()

			// The payment is undone at once, but the stock service is broken for a while.
			waitForLong(t, "rollback of the payment", func() bool {
				mut.Lock()
				defer mut.Unlock()
				return len(undone) == 1
			})
			waitForLong(t, "message", func() bool { return strings.Contains(second.log.String(), "will be repeated") })
			// The second pod is killed too, and a third one has to finish the work.
			second.kill()
			mut.Lock()
			broken = false
			mut.Unlock()
			third := startPod(t, binary, config)
			waitForLong(t, "rollback of the stock", func() bool {
				mut.Lock()
				defer mut.Unlock()
				return len(undone) == 2
			})
			time.Sleep(4 * time.Second)
			mut.Lock()
			defer mut.Unlock()
			if want := []string{"/payment token of /payment after 200 ann 127.0.0.1", "/stock token of /stock for 42 ann 127.0.0.1"}; !slices.Equal(undone, want) {
				t.Errorf("got %q, want %q\n%s", undone, want, third.log)
			}
		})
	}
}

// waitForLong waits for up to a minute.
func waitForLong(t *testing.T, what string, fn func() bool) {
	t.Helper()
	for range 1200 {
		if fn() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s did not happen", what)
}
