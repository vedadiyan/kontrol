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

package pipeline

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vedadiyan/exql/lang"
)

type testFilter struct {
	FilterWrapper
	ChainerWrapper
	FailerWrapper
	status int
	err    error
}

// previousFilter remembers what led to it.
type previousFilter struct {
	FilterWrapper
	previous Filter
	err      error
}

func (f *testFilter) Do(ctx context.Context, node ResponseNode, request *http.Request) error {
	if f.err != nil {
		return f.HandleError(ctx, node, request, f.err)
	}
	return f.HandleNext(ctx, node.Set(&Response{StatusCode: f.status}), request)
}

func (f *previousFilter) Do(ctx context.Context, _ ResponseNode, _ *http.Request) error {
	f.previous, f.err = f.PreviousFilter(ctx), f.PreviousError(ctx)
	return nil
}

// newFilter returns a filter that adds a response with a status, or fails with err.
func newFilter(id string, status int, err error) *testFilter {
	out := new(testFilter)
	out.FilterId = id
	out.ChainerWrapper.Filter = out
	out.FailerWrapper.Filter = out
	out.status, out.err = status, err
	return out
}

func TestFlow(t *testing.T) {
	failure := errors.New("failure")
	request := httptest.NewRequest("GET", "/", nil)

	first := newFilter("first", 200, nil)
	if got := first.OnNext(newFilter("second", 201, nil)); got != Filter(first) {
		t.Fatal("OnNext does not return the filter")
	}
	root := DefaultResponseNode(nil)
	if err := first.Do(context.Background(), root, request); err != nil {
		t.Fatal(err)
	}
	last := Last(root)
	if last.Current().StatusCode != 201 || last.Prev().Current().StatusCode != 200 || last.Prev().Prev() != root || root.Current().StatusCode != 0 {
		t.Fatalf("chain is wrong, last = %+v", last.Current())
	}

	state := &State{}
	ctx := WithState(context.Background(), state)
	failing := newFilter("failing", 0, failure)
	if err := failing.Do(ctx, root, request); !errors.Is(err, failure) {
		t.Fatalf("not handled: %v", err)
	}
	handler := new(previousFilter)
	failing.OnFail(handler)
	if err := failing.Do(ctx, root, request); err != nil {
		t.Fatalf("handled: %v", err)
	}
	if handler.previous != Filter(failing) || handler.err != failure || failing.Fail() != Filter(handler) || first.Next().Id() != "second" {
		t.Fatalf("previous = %v, %v", handler.previous, handler.err)
	}
	if got := state.Failures(); len(got) != 2 || got[0].Filter != "failing" || got[0].Err != failure {
		t.Fatalf("failures = %v", got)
	}
	if handler.PreviousFilter(context.Background()) != nil || handler.PreviousError(context.Background()) != nil {
		t.Fatal("there is no previous filter")
	}
}

func TestResponseBuffer(t *testing.T) {
	newResponse := func(body string, length int64) *Response {
		return ToResponse(&http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: length})
	}
	response := newResponse("hello", -1)
	for range 2 {
		if data, err := response.Buffer(5); err != nil || string(data) != "hello" {
			t.Fatalf("got %q, %v", data, err)
		}
	}
	for _, length := range []int64{-1, 5} {
		response = newResponse("hello", length)
		if _, err := response.Buffer(4); !errors.Is(err, ErrBodyTooLarge) {
			t.Fatalf("got %v", err)
		}
		if data, err := io.ReadAll(response.Stream); err != nil || string(data) != "hello" {
			t.Fatalf("body is damaged: %q, %v", data, err)
		}
	}
	response = newResponse("", -1)
	response.StatusCode = http.StatusSwitchingProtocols
	if _, err := response.Buffer(4); err == nil {
		t.Fatal("a connection was read to memory")
	}

	failure := errors.New("failure")
	response = newResponse("", -1)
	response.Stream = io.NopCloser(io.MultiReader(strings.NewReader("he"), errorReader{failure}))
	if _, err := response.Buffer(10); !errors.Is(err, failure) {
		t.Fatalf("got %v", err)
	}
	if data, err := io.ReadAll(response.Stream); string(data) != "he" || !errors.Is(err, failure) {
		t.Fatalf("got %q, %v", data, err)
	}
}

func TestResponseClone(t *testing.T) {
	response := &Response{StatusCode: 200, Body: []byte("a"), Header: http.Header{"Etag": {"1"}, "X-A": {"1"}}}
	copied := DefaultResponseNode(response).Clone().Current()
	copied.SetBody([]byte("new"))
	copied.Header.Set("X-A", "2")
	if string(response.Body) != "a" || response.Header.Get("X-A") != "1" || response.Header.Get("Etag") != "1" {
		t.Fatalf("original was changed: %+v", response)
	}
	if string(copied.Body) != "new" || copied.Header.Get("Etag") != "" {
		t.Fatalf("got %+v", copied)
	}
	response.Stream = io.NopCloser(strings.NewReader("stream"))
	if copied := response.Clone(); copied.Stream != nil || copied.Body != nil {
		t.Fatal("a body that is being received was shared")
	}
}

func TestBody(t *testing.T) {
	read := func(b *Body) (string, error) {
		reader, err := b.Reader()
		if err != nil || reader == nil {
			return "", err
		}
		defer reader.Close()
		data, err := io.ReadAll(reader)
		return string(data), err
	}
	newBody := func(text string, limit int64, keep bool) *Body {
		return NewBody(io.NopCloser(strings.NewReader(text)), -1, limit, keep)
	}

	t.Run("empty", func(t *testing.T) {
		body := NewBody(nil, 0, 10, false)
		if text, err := read(body); err != nil || text != "" || body.Length() != 0 {
			t.Fatalf("got %q, %v", text, err)
		}
	})
	t.Run("once", func(t *testing.T) {
		body := newBody("hello", 2, false)
		if text, err := read(body); err != nil || text != "hello" {
			t.Fatalf("got %q, %v", text, err)
		}
		if _, err := read(body); !errors.Is(err, ErrBodyConsumed) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("kept", func(t *testing.T) {
		body := newBody("hello", 5, true)
		for range 3 {
			if text, err := read(body); err != nil || text != "hello" {
				t.Fatalf("got %q, %v", text, err)
			}
		}
		if body.Length() != 5 {
			t.Fatalf("length = %d", body.Length())
		}
	})
	t.Run("kept but too large", func(t *testing.T) {
		body := newBody("hello", 4, true)
		if text, err := read(body); err != nil || text != "hello" {
			t.Fatalf("got %q, %v", text, err)
		}
		if _, err := read(body); !errors.Is(err, ErrBodyConsumed) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("partly sent", func(t *testing.T) {
		body := newBody("hello", 10, true)
		first, err := body.Reader()
		if err != nil {
			t.Fatal(err)
		}
		part := make([]byte, 2)
		if _, err := io.ReadFull(first, part); err != nil {
			t.Fatal(err)
		}
		if text, err := read(body); err != nil || text != "hello" {
			t.Fatalf("got %q, %v", text, err)
		}
		if _, err := first.Read(part); !errors.Is(err, ErrBodyConsumed) {
			t.Fatalf("late read: %v", err)
		}
	})
	t.Run("read to memory", func(t *testing.T) {
		body := newBody("hello", 5, false)
		for range 2 {
			if data, err := body.Buffer(); err != nil || string(data) != "hello" {
				t.Fatalf("got %q, %v", data, err)
			}
		}
		if text, err := read(body); err != nil || text != "hello" {
			t.Fatalf("got %q, %v", text, err)
		}
	})
	t.Run("too large for memory", func(t *testing.T) {
		for _, length := range []int64{-1, 5} {
			body := NewBody(io.NopCloser(strings.NewReader("hello")), length, 4, false)
			if _, err := body.Buffer(); !errors.Is(err, ErrBodyTooLarge) {
				t.Fatalf("got %v", err)
			}
		}
	})
	t.Run("broken", func(t *testing.T) {
		failure := errors.New("failure")
		body := NewBody(io.NopCloser(errorReader{failure}), -1, 4, true)
		if _, err := body.Buffer(); !errors.Is(err, failure) {
			t.Fatalf("got %v", err)
		}
		if _, err := read(body); err == nil {
			t.Fatal("expected an error")
		}
	})
}

func TestState(t *testing.T) {
	state := &State{Body: NewBody(io.NopCloser(strings.NewReader("hello")), 5, 10, false), Route: "r", ClientIP: "1.2.3.4"}
	state.SetVars(lang.MapValue{"sub": lang.StringValue("ann")})
	detached, err := state.Detach(true)
	if err != nil || detached.Route != "r" || detached.Vars()["sub"] != lang.StringValue("ann") {
		t.Fatalf("got %+v, %v", detached, err)
	}
	for _, body := range []*Body{detached.Body, state.Body} {
		if data, err := body.Buffer(); err != nil || string(data) != "hello" {
			t.Fatalf("got %q, %v", data, err)
		}
	}
	if StateFrom(context.Background()).Body == nil {
		t.Fatal("there is no empty state")
	}

	cause := errors.New("cause")
	tests := map[int]error{403: NewStatusError(403, "a: %w", cause), 413: ErrBodyTooLarge, 500: cause}
	for want, err := range tests {
		if got, _ := StatusOf(err); got != want {
			t.Errorf("StatusOf(%v) = %d, want %d", err, got, want)
		}
	}
	if err := tests[403]; !errors.Is(err, cause) || err.Error() != "a: cause" {
		t.Errorf("got %v", err)
	}
}
