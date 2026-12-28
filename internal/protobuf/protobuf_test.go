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

package protobuf

import (
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vedadiyan/exql/lang"
	"github.com/vedadiyan/protolizer"

	"github.com/vedadiyan/kontrol/internal/testenv/orders"
	"github.com/vedadiyan/kontrol/internal/testenv/orders/common"
)

func load(t testing.TB, path string, name string) *Message {
	t.Helper()
	registry := NewRegistry()
	if err := registry.Load(path); err != nil {
		t.Fatal(err)
	}
	out, err := registry.Message(name)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Messages of protov and protolizer must have the same meaning here.
func TestProtolizer(t *testing.T) {
	message := load(t, "../testenv/orders/orders.proto", "orders.v1.Order")
	note := "n"
	in := &orders.Order{
		OrderId: "a", Items: []orders.Item{{Sku: "s", Quantity: -2}, {}}, State: orders.State_STATE_OPEN, Number: 1 << 53, Big: math.MaxUint64,
		Express: true, Price: 1.5, Data: []byte{0, 255}, Counts: map[string]int64{"x": 1, "y": math.MinInt64}, Note: &note,
		Gift: &orders.Item{Sku: "g"}, Codes: []int{1, -2, 3}, Balance: -7, Checksum: 9, Address: &common.Address{City: "Singapore"},
	}
	data, err := protolizer.StaticCodec().Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	got, err := message.Decode(ContentType, data)
	if err != nil {
		t.Fatal(err)
	}
	item := func(sku string, quantity float64) lang.MapValue {
		return lang.MapValue{"sku": lang.StringValue(sku), "quantity": lang.NumberValue(quantity)}
	}
	want := lang.MapValue{
		"orderId": lang.StringValue("a"), "items": lang.ListValue{item("s", -2), item("", 0)}, "state": lang.StringValue("STATE_OPEN"),
		"number": lang.NumberValue(1 << 53), "big": lang.StringValue("18446744073709551615"), "express": lang.BoolValue(true), "price": lang.NumberValue(1.5),
		"data": lang.StringValue("AP8="), "counts": lang.MapValue{"x": lang.NumberValue(1), "y": lang.StringValue("-9223372036854775808")},
		"note": lang.StringValue("n"), "gift": item("g", 0), "codes": lang.ListValue{lang.NumberValue(1), lang.NumberValue(-2), lang.NumberValue(3)},
		"balance": lang.NumberValue(-7), "checksum": lang.NumberValue(9), "address": lang.MapValue{"city": lang.StringValue("Singapore")},
	}
	if !reflect.DeepEqual(got, lang.Value(want)) {
		t.Errorf("got  %v\nwant %v", got, want)
	}

	// The way through JSON and back must not lose anything.
	text, err := message.ToJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	if fromJSON, err := message.Decode("application/json", text); err != nil || !reflect.DeepEqual(fromJSON, got) {
		t.Errorf("got %v, %v", fromJSON, err)
	}
	back, err := message.Encode(text, false)
	if err != nil {
		t.Fatal(err)
	}
	var out orders.Order
	if err := protolizer.StaticCodec().Unmarshal(back, &out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(&out, in) {
		t.Errorf("got  %+v\nwant %+v", &out, in)
	}

	// Absent messages and optional fields are missing, others have their default.
	got, err = message.Decode("application/octet-stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	fields := got.(lang.MapValue)
	for _, name := range []string{"note", "gift", "address"} {
		if _, ok := fields[name]; ok {
			t.Errorf("%s exists", name)
		}
	}
	if fields["state"] != lang.StringValue("STATE_UNKNOWN") || fields["number"] != lang.NumberValue(0) || len(fields) != 12 {
		t.Errorf("got %v", fields)
	}
}

func TestSpecialMessages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.proto")
	text := `syntax = "proto3"; package a; import "google/protobuf/timestamp.proto"; import "google/protobuf/any.proto"; import "google/protobuf/struct.proto"; import "google/protobuf/wrappers.proto";
enum E { ZERO = 0; }
message A { google.protobuf.Timestamp at = 1; google.protobuf.Any any = 2; google.protobuf.Struct data = 3; E e = 4; oneof choice { string x = 5; float y = 6; } A child = 7; google.protobuf.StringValue s = 8; map<int32, A> m = 9; }
service S { rpc One(A) returns (A); rpc Many(stream A) returns (A); }`
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	message := load(t, path, "a.A")
	if message.Name() != "a.A" {
		t.Errorf("got %s", message.Name())
	}
	data, err := message.Encode([]byte(`{"at":"2026-01-02T03:04:05Z","any":{"@type":"type.googleapis.com/a.A","x":"in"},"data":{"k":[1,null,true]},"e":7,"y":0,"child":{"x":""},"s":"w","m":{"1":{"e":"ZERO"}}}`), false)
	if err != nil {
		t.Fatal(err)
	}
	got, err := message.Decode(ContentType, data)
	if err != nil {
		t.Fatal(err)
	}
	empty := lang.MapValue{"e": lang.StringValue("ZERO"), "m": lang.MapValue{}}
	want := lang.MapValue{
		"at": lang.StringValue("2026-01-02T03:04:05Z"), "any": lang.MapValue{"@type": lang.StringValue("type.googleapis.com/a.A"), "x": lang.StringValue("in"), "e": lang.StringValue("ZERO"), "m": lang.MapValue{}},
		"data": lang.MapValue{"k": lang.ListValue{lang.NumberValue(1), nil, lang.BoolValue(true)}}, "e": lang.NumberValue(7), "y": lang.NumberValue(0),
		"child": lang.MapValue{"e": lang.StringValue("ZERO"), "m": lang.MapValue{}, "x": lang.StringValue("")}, "s": lang.StringValue("w"), "m": lang.MapValue{"1": empty},
	}
	if !reflect.DeepEqual(got, lang.Value(want)) {
		t.Errorf("got  %v\nwant %v", got, want)
	}

	registry := NewRegistry()
	if err := registry.Load(path); err != nil {
		t.Fatal(err)
	}
	if in, out, err := registry.Method("a.S", "One"); err != nil || in.Name() != "a.A" || out.Name() != "a.A" {
		t.Errorf("got %v, %v, %v", in, out, err)
	}
	for _, test := range [][3]string{{"a.S", "Many", "uses streams"}, {"a.S", "None", "no method"}, {"a.A", "One", "not a service"}, {"b.S", "One", "no .proto file contains"}} {
		if _, _, err := registry.Method(test[0], test[1]); err == nil || !strings.Contains(err.Error(), test[2]) {
			t.Errorf("%v: got %v", test, err)
		}
	}
	for name, want := range map[string]string{"a.S": "not a message", "a.B": "no .proto file contains"} {
		if _, err := registry.Message(name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if _, err := NewRegistry().Message("a.A"); err == nil {
		t.Error("an empty registry has a message")
	}
}

func TestFrames(t *testing.T) {
	message := load(t, "../testenv/orders/orders.proto", "orders.v1.Item")
	data, err := message.Encode([]byte(`{"sku":"a"}`), false)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := message.Decode("application/grpc+proto", Frame(data)); err != nil || got.(lang.MapValue)["sku"] != lang.StringValue("a") {
		t.Errorf("got %v, %v", got, err)
	}
	compressed := Frame(data)
	compressed[0] = 1
	for name, body := range map[string][]byte{"has no message": nil, "is compressed": compressed, "not a single message": append(Frame(data), Frame(data)...)} {
		if _, err := message.Decode(GRPCContentType, body); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestErrors(t *testing.T) {
	message := load(t, "../testenv/orders/orders.proto", "orders.v1.Item")
	if _, err := message.Decode(ContentType, []byte{0xff}); err == nil {
		t.Error("broken protobuf was accepted")
	}
	if _, err := message.Decode("application/json", []byte("{")); err == nil {
		t.Error("broken JSON was accepted")
	}
	if _, err := message.ToJSON([]byte{0xff}); err == nil {
		t.Error("broken protobuf was converted")
	}
	if _, err := message.Encode([]byte(`{"a":1}`), false); err == nil {
		t.Error("an unknown field was accepted")
	}
	for _, text := range []string{"", "{", "1 2", "{}}", "[]]", "1e999"} {
		if out, err := DecodeJSON([]byte(text)); err == nil {
			t.Errorf("%q: got %v", text, out)
		}
	}
}

func TestDecodeJSON(t *testing.T) {
	got, err := DecodeJSON([]byte(`{"a":[1,"b",true,null,{"c":-1.5}],"id":9007199254740993,"huge":123456789012345678901234567890}`))
	want := lang.MapValue{
		"a":  lang.ListValue{lang.NumberValue(1), lang.StringValue("b"), lang.BoolValue(true), nil, lang.MapValue{"c": lang.NumberValue(-1.5)}},
		"id": lang.StringValue("9007199254740993"), "huge": lang.StringValue("123456789012345678901234567890"),
	}
	if err != nil || !reflect.DeepEqual(got, lang.Value(want)) {
		t.Errorf("got %v, %v", got, err)
	}
}

// The rules for imports are the ones of protov.
func TestImports(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{
		"api/.root":           "",
		"api/orders/a.proto":  `syntax = "proto3"; package a; import "common/b.proto"; message A { b.B b = 1; }`,
		"api/common/b.proto":  `syntax = "proto3"; package b; message B { string x = 1; }`,
		"flat/a.proto":        `syntax = "proto3"; package a; import "missing.proto"; message A {}`,
		"flat/broken.proto":   `message`,
		"flat/conflict.proto": `syntax = "proto3"; package a; message A { string other = 1; }`,
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	registry := NewRegistry()
	path := filepath.Join(root, "api", "orders", "a.proto")
	for range 2 {
		if err := registry.Load(path); err != nil {
			t.Fatal(err)
		}
	}
	if got := registry.Paths(); !slices.Contains(got, path) || !slices.Contains(got, filepath.Join(root, "api", "common", "b.proto")) {
		t.Errorf("got %q", got)
	}
	if _, err := registry.Message("b.B"); err != nil {
		t.Error(err)
	}
	// Two files can use the same names, and the first one is used.
	if err := registry.Load(filepath.Join(root, "flat", "conflict.proto")); err != nil {
		t.Error(err)
	}
	for _, name := range []string{"a.proto", "broken.proto", "none.proto"} {
		if err := registry.Load(filepath.Join(root, "flat", name)); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	// A file that is missing can be created later.
	if got := strings.Join(registry.Paths(), " "); !strings.Contains(got, "missing.proto") {
		t.Errorf("got %s", got)
	}
}

// No body may crash the process.
func FuzzDecode(f *testing.F) {
	message := load(f, "../testenv/orders/orders.proto", "orders.v1.Order")
	f.Add("application/protobuf", []byte("\x0a\x01o"))
	f.Add("application/grpc", Frame([]byte("\x0a\x01o")))
	f.Add("application/json", []byte(`{"orderId":"o","counts":{"a":"1"}}`))
	f.Fuzz(func(_ *testing.T, contentType string, data []byte) {
		_, _ = message.Decode(contentType, data)
		_, _ = message.Encode(data, false)
		_, _ = message.ToJSON(data)
	})
}

func BenchmarkDecode(b *testing.B) {
	message := load(b, "../testenv/orders/orders.proto", "orders.v1.Order")
	data, err := message.Encode([]byte(`{"orderId":"o","items":[{"sku":"a","quantity":1},{"sku":"b"}],"number":"7"}`), false)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := message.Decode(ContentType, data); err != nil {
			b.Fatal(err)
		}
	}
}

func TestCheck(t *testing.T) {
	message := load(t, "../testenv/orders/orders.proto", "orders.v1.Order")
	item := func(source any) (any, bool) {
		fields, _ := source.(map[string]any)
		value, ok := fields["$value"]
		return value, ok
	}
	sku := map[string]any{"sku": "a"}
	for _, source := range []any{
		nil, "${vars.a}",
		map[string]any{"order_id": "a", "orderId": nil, "items": []any{sku, "${vars.a}"}, "state": "STATE_OPEN", "gift": sku, "counts": map[string]any{"a": 1}, "number": "1", "codes": "${vars.a}"},
		map[string]any{"items": map[string]any{"$value": sku}, "state": 1},
	} {
		if err := message.Check(source, item); err != nil {
			t.Errorf("%v: %v", source, err)
		}
	}
	for want, source := range map[string]any{
		"needs fields":                       "text",
		"has no field \"id\"":                map[string]any{"id": 1},
		"items: needs a list":                map[string]any{"items": sku},
		"items: [0]: orders.v1.Item has no":  map[string]any{"items": []any{map[string]any{"a": 1}}},
		"items: orders.v1.Item has no field": map[string]any{"items": map[string]any{"$value": map[string]any{"a": 1}}},
		"gift: orders.v1.Item needs fields":  map[string]any{"gift": map[string]any{"$value": sku}},
		"has no value \"OPEN\"":              map[string]any{"state": "OPEN"},
		"counts: needs a map":                map[string]any{"counts": []any{}},
		"counts: a: needs a single value":    map[string]any{"counts": map[string]any{"a": []any{}}},
		"price: needs a single value":        map[string]any{"price": sku},
	} {
		if err := message.Check(source, item); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: got %v, want %q", source, err, want)
		}
	}
}
