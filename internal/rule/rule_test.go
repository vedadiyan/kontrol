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

package rule

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/vedadiyan/exql"
	"github.com/vedadiyan/exql/lang"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

// newRequest returns a request that was matched by a route, with its state.
func newRequest(body string) (context.Context, pipeline.ResponseNode, *http.Request) {
	request := httptest.NewRequest("POST", "http://example.com/users/42?a=1&b=2", strings.NewReader(body))
	request.Header.Set("X-A", "v")
	request.Header.Set("X-Forwarded-For", "6.6.6.6")
	request.AddCookie(&http.Cookie{Name: "c", Value: "cookie"})
	request.Pattern = "POST /users/{id}"
	request.SetPathValue("id", "42")
	state := &pipeline.State{
		Body: pipeline.NewBody(request.Body, request.ContentLength, 20, false), BufferLimit: 20, Scheme: "https", ClientIP: "10.0.0.5",
		Client: lang.MapValue{"ip": lang.StringValue("10.0.0.5")},
	}
	state.SetVars(lang.MapValue{"sub": lang.StringValue("ann"), "roles": lang.ListValue{lang.StringValue("admin")}, "age": lang.NumberValue(20)})
	node := pipeline.DefaultResponseNode(&pipeline.Response{StatusCode: 201, Header: http.Header{"X-B": {"w"}}, Body: []byte("answer")})
	ctx := context.WithValue(pipeline.WithState(context.Background(), state), pipeline.CONTEXT_ERR, errors.New("failure"))
	return ctx, node, request
}

func TestRules(t *testing.T) {
	for _, text := range []string{
		`true`,
		`http.method(request) == 'POST' and http.path(request) == '/users/42'`,
		`http.scheme(request) == 'https' and http.host(request) == 'example.com'`,
		`http.routeValues(request).id == '42' and param('id') == '42'`,
		`header('x-a') == 'v' and header('missing') == '' and http.header(request, 'X-A') == 'v'`,
		`query('a') == '1' and query('missing') == ''`,
		`cookie('c') == 'cookie' and cookie('missing') == ''`,
		`http.ip(request) == '10.0.0.5' and client.ip == '10.0.0.5'`,
		`ip.cidrContains(client.ip, '10.0.0.0/8')`,
		`'admin' in vars.roles and vars.sub == 'ann' and vars.age >= 18`,
		`vars.missing == null`,
		`json.parse(body()).n == 5 and json.parse(http.body(request)).n == 5`,
		`http.status(response) == 201 and http.header(response, 'X-B') == 'w' and http.body(response) == 'answer'`,
		`error == 'failure'`,
		`contextKey('error') == 'failure'`,
		`(false or true) and true`,
		`true or (false and true)`,
		`not (1 == 2)`,
		`not false and true`,
		`string.match(query('a'), '^[0-9]+$')`,
		`http.query(request).a[0] == '1' and http.headers(request)['X-A'][0] == 'v'`,
		`http.cookies(request)[0].value == 'cookie'`,
		`http.url(request).path == '/users/42'`,
		`list.contains(['a', 'b)'], "b)")`,
		`"a\"b&&" == 'a"b&&'`,
		`true or false and false`,
		`not header('X') == 'a' and not vars.sub in ['a']`,
		`'admin' in vars.roles[0:1] and 'admin' in vars.roles[?]`,
		`http.cookie(request, 'c') == 'cookie' and http.cookie(request, 'missing') == null`,
		`math.max(1, 2) == 2`,
	} {
		rule, err := Compile(text)
		if err != nil {
			t.Error(err)
			continue
		}
		ctx, node, request := newRequest(`{"n":5}`)
		if ok, err := rule.Bool(ctx, node, request); err != nil || !ok {
			t.Errorf("%s: got %t, %v", text, ok, err)
		}
		if data, err := io.ReadAll(mustReader(t, ctx)); err != nil || string(data) != `{"n":5}` {
			t.Errorf("%s: the body is gone: %q, %v", text, data, err)
		}
	}
}

func mustReader(t *testing.T, ctx context.Context) io.Reader {
	t.Helper()
	reader, err := pipeline.StateFrom(ctx).Body.Reader()
	if err != nil {
		t.Fatal(err)
	}
	return reader
}

// Many of these would let every request pass if they were accepted.
func TestInvalidRules(t *testing.T) {
	for _, text := range []string{
		``,
		`true && false`,
		`true || false`,
		`true ; false`,
		`true # false`,
		`!true`,
		`true !`,
		`not ip.isBlockd(client.ip)`,
		`not isBlocked()`,
		`not nolib.fn()`,
		`missing.role != 'admin'`,
		`missing`,
		`request.method == 'GET'`,
		`response.status`,
		`request.method()`,
		`vars.roles[missing:1]`,
		`vars.roles[0:missing]`,
		`http.header(request, missing)`,
		`[missing]`,
		`vars[missing]`,
		`-missing`,
		`true and 'open`,
		`1.2.3 > 1`,
		`(true`,
		`true)`,
		`1 +`,
		`list.contains(['a'], nofunction())`,
	} {
		if rule, err := Compile(text); err == nil {
			t.Errorf("%s was accepted", rule)
		}
	}
}

func TestRuleErrors(t *testing.T) {
	for _, text := range []string{
		`'text'`,
		`1`,
		`null`,
		`header()`,
		`header('a', 'b')`,
		`header(vars)`,
		`body('a') == ''`,
		`http.ip() == ''`,
		`http.ip('a') == ''`,
		`json.parse('{')`,
		`vars.roles[7] == 'a'`,
		`header('missing') < 5`,
		`vars.missing > 5`,
	} {
		rule, err := Compile(text)
		if err != nil {
			t.Error(err)
			continue
		}
		ctx, node, request := newRequest("")
		if ok, err := rule.Bool(ctx, node, request); err == nil || ok {
			t.Errorf("%s: got %t without an error", text, ok)
		}
	}
}

// A body that is too large must not look like an empty one.
func TestLargeBody(t *testing.T) {
	for _, text := range []string{`body() == ''`, `http.body(request) == ''`, `http.body(response) == ''`} {
		rule, err := Compile(text)
		if err != nil {
			t.Fatal(err)
		}
		if want := !strings.Contains(text, "response"); rule.Refs().RequestBody != want {
			t.Errorf("%s: RequestBody = %t", text, !want)
		}
		ctx, node, request := newRequest(strings.Repeat("a", 21))
		node.Current().Stream = io.NopCloser(strings.NewReader(strings.Repeat("a", 21)))
		if _, err := rule.Bool(ctx, node, request); !errors.Is(err, pipeline.ErrBodyTooLarge) {
			t.Errorf("%s: got %v", text, err)
		}
	}
}

// Functions of ExQL can panic, which must not count as true.
func TestPanic(t *testing.T) {
	libraries["test"] = exql.NewDefaultContext(exql.WithFunctions(map[string]lang.Function{
		"panic": func([]lang.Value) (lang.Value, error) { panic("test") },
	}))
	defer delete(libraries, "test")
	rule, err := Compile(`test.panic() or true`)
	if err != nil {
		t.Fatal(err)
	}
	ctx, node, request := newRequest("")
	if ok, err := rule.Bool(ctx, node, request); err == nil || ok {
		t.Fatalf("got %t, %v", ok, err)
	}
}

func TestTemplates(t *testing.T) {
	for text, want := range map[string]string{
		``:                                     ``,
		`text`:                                 `text`,
		`${vars.sub}`:                          `ann`,
		`a ${vars.sub} b ${query('a')}c`:       `a ann b 1c`,
		`$${vars.sub} ${vars.age}`:             `${vars.sub} 20`,
		`${'}'}${string.contains("\"}", '}')}`: `}true`,
		`${vars.roles}`:                        `admin`,
		`${vars.missing}`:                      ``,
		`$ { }`:                                `$ { }`,
	} {
		template, err := CompileTemplate(text)
		if err != nil {
			t.Error(err)
			continue
		}
		ctx, node, request := newRequest("")
		if got, err := template.Execute(ctx, node, request); err != nil || got != want {
			t.Errorf("%s: got %q, %v, want %q", text, got, err, want)
		}
	}
	for _, text := range []string{`${`, `${vars.sub`, `${}`, `${missing}`, `${'}`} {
		if _, err := CompileTemplate(text); err == nil {
			t.Errorf("%s was accepted", text)
		}
	}
	for _, text := range []string{`${vars}`, `a ${header()}`, `${[vars]}`} {
		template, err := CompileTemplate(text)
		if err != nil {
			t.Error(err)
			continue
		}
		ctx, node, request := newRequest("")
		if got, err := template.Execute(ctx, node, request); err == nil {
			t.Errorf("%s: got %q without an error", text, got)
		}
	}
	if template, err := CompileTemplate(`a ${body()}`); err != nil || !template.Refs().RequestBody {
		t.Errorf("RequestBody is wrong, %v", err)
	}
}

func TestConcurrentRules(t *testing.T) {
	rule, err := Compile(`header('X-A') == 'v' and string.startswith(http.path(request), '/users') and 'admin' in vars.roles`)
	if err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			for range 200 {
				ctx, node, request := newRequest("")
				if ok, err := rule.Bool(ctx, node, request); err != nil || !ok {
					t.Errorf("got %t, %v", ok, err)
					return
				}
			}
		})
	}
	group.Wait()
}

func TestConcurrentCompile(t *testing.T) {
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			for range 50 {
				if _, err := Compile("header('a') == 'b'"); err != nil {
					t.Error(err)
				}
			}
		})
	}
	group.Wait()
}

// No input may crash the check, and what it accepts must be read completely by ExQL.
func FuzzCompile(f *testing.F) {
	for _, text := range []string{`true and false`, `not (a)`, `header('a') == "b"`, `[1, 2][0] + 3.5`, `a && b`, `'`} {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		rule, err := Compile(text)
		if err != nil {
			return
		}
		ctx, node, request := newRequest("")
		_, _ = rule.Evaluate(ctx, node, request)
		if _, err := Compile(text + " ;"); err == nil {
			t.Errorf("%q: the end was ignored", text)
		}
	})
}

func BenchmarkRule(b *testing.B) {
	rule, err := Compile(`http.method(request) == 'POST' and 'admin' in vars.roles`)
	if err != nil {
		b.Fatal(err)
	}
	ctx, node, request := newRequest("")
	b.ReportAllocs()
	for b.Loop() {
		if ok, err := rule.Bool(ctx, node, request); err != nil || !ok {
			b.Fatal(err)
		}
	}
}
