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
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const formsProto = `syntax = "proto3";
package f;
import "google/protobuf/any.proto";
import "google/protobuf/duration.proto";
import "google/protobuf/empty.proto";
import "google/protobuf/field_mask.proto";
import "google/protobuf/struct.proto";
import "google/protobuf/timestamp.proto";
import "google/protobuf/wrappers.proto";
enum E { ZERO = 0; ONE = 1; }
message M {
  google.protobuf.Timestamp at = 1;
  google.protobuf.Duration time = 2;
  google.protobuf.Any any = 3;
  google.protobuf.Struct data = 4;
  google.protobuf.Value value = 5;
  google.protobuf.ListValue list = 6;
  google.protobuf.Int64Value wrapped = 7;
  google.protobuf.FieldMask mask = 8;
  google.protobuf.Empty empty = 9;
  google.protobuf.NullValue nothing = 10;
  repeated google.protobuf.Value values = 11;
  map<bool, E> flags = 12;
  map<uint32, float> floats = 13;
  int32 small = 14;
  uint32 unsigned = 15;
  double number = 16;
  bytes data_bytes = 17;
  oneof choice { string a = 18; int32 b = 19; }
  repeated E enums = 20;
  string text = 21;
  bool is = 22;
  uint64 big = 23;
}`

func loadForms(t testing.TB) *Message {
	t.Helper()
	path := filepath.Join(t.TempDir(), "forms.proto")
	if err := os.WriteFile(path, []byte(formsProto), 0o600); err != nil {
		t.Fatal(err)
	}
	return load(t, path, "f.M")
}

// These values must be the same after the way through protobuf and back. If want is
// empty, it is the same as in.
func TestForms(t *testing.T) {
	message := loadForms(t)
	for _, test := range []struct{ in, want string }{
		{`{"at":"2026-01-02T03:04:05Z"}`, ``},
		{`{"at":"2026-01-02T03:04:05.12+08:00"}`, `{"at":"2026-01-01T19:04:05.120Z"}`},
		{`{"at":"9999-12-31T23:59:59.999999999Z"}`, ``},
		{`{"time":"1.5s"}`, `{"time":"1.500s"}`},
		{`{"time":"-0.000001s"}`, ``},
		{`{"time":"+3s"}`, `{"time":"3s"}`},
		{`{"any":{"@type":"x/f.M","a":"b"}}`, ``},
		{`{"any":{"@type":"x/google.protobuf.Duration","value":"1s"}}`, ``},
		{`{"any":{"@type":"x/google.protobuf.Empty"}}`, ``},
		{`{"any":{"@type":"x/google.protobuf.Empty","value":{}}}`, `{"any":{"@type":"x/google.protobuf.Empty"}}`},
		{`{"any":{}}`, ``},
		{`{"data":{"a":[1,"b",null,{"c":true}],"d":{}}}`, ``},
		{`{"value":null}`, ``}, {`{"value":1.5}`, ``}, {`{"value":"a"}`, ``}, {`{"value":[]}`, ``}, {`{"value":{"a":false}}`, ``},
		{`{"values":[null,1]}`, ``},
		{`{"list":[1,[2]]}`, ``},
		{`{"wrapped":5}`, `{"wrapped":"5"}`},
		{`{"mask":"userId,order.lineItems"}`, ``}, {`{"mask":""}`, ``},
		{`{"empty":{}}`, ``},
		{`{"nothing":null}`, ``},
		{`{"flags":{"true":"ONE","false":0}}`, `{"flags":{"true":"ONE","false":"ZERO"}}`},
		{`{"floats":{"7":0.1}}`, ``},
		{`{"small":-1.5e1,"unsigned":"1e2"}`, `{"small":-15,"unsigned":100}`},
		{`{"small":0e99999}`, `{"small":0}`}, {`{"small":100e-2}`, `{"small":1}`},
		{`{"number":"NaN"}`, ``}, {`{"number":"-Infinity"}`, ``}, {`{"number":"Infinity"}`, ``}, {`{"number":"1.5"}`, `{"number":1.5}`},
		{`{"data_bytes":"_-8"}`, `{"dataBytes":"/+8="}`},
		{`{"enums":["ONE",7]}`, ``},
		{`{"text":"<é&>"}`, ``},
		{`{"big":"18446744073709551615"}`, ``},
	} {
		data, err := message.Encode([]byte(test.in), false)
		if err != nil {
			t.Errorf("%s: %v", test.in, err)
			continue
		}
		text, err := message.ToJSON(data)
		if err != nil {
			t.Errorf("%s: %v", test.in, err)
			continue
		}
		var got, want map[string]any
		if test.want == "" {
			test.want = test.in
		}
		if json.Unmarshal(text, &got) != nil || json.Unmarshal([]byte(test.want), &want) != nil {
			t.Fatalf("%s is not JSON", text)
		}
		for name := range want {
			value := got[name]
			if fields, ok := value.(map[string]any); ok && fields["a"] == "b" {
				// A message in Any also has its defaults.
				value = map[string]any{"@type": fields["@type"], "a": "b"}
			}
			if _, ok := got[name]; !ok || !reflect.DeepEqual(value, want[name]) {
				t.Errorf("%s: got %s", test.in, text)
			}
		}
	}
}

func TestInvalidJSON(t *testing.T) {
	message := loadForms(t)
	for in, want := range map[string]string{
		`1`:                   "expected an object but got a number",
		"{\"text\":\"\xff\"}": "UTF-8",
		`{"x":1}`:             `unknown field "x"`,
		`{"at":1}`:            "at: expected a time", `{"at":"today"}`: "is not a time", `{"at":"0000-01-01T00:00:00Z"}`: "is not supported",
		`{"at":"2026-01-02T03:04:05,5Z"}`: "is not supported", `{"at":"2026-01-02T03:04:05.1234567891Z"}`: "is not supported",
		`{"time":1}`: "expected a duration", `{"time":"1"}`: "is not a duration", `{"time":"-+1s"}`: "is not a duration", `{"time":"315576000001s"}`: "is not a duration",
		`{"time":"99999999999999999999s"}`: "is not a duration",
		`{"any":1}`:                        "expected an object", `{"any":{"a":1}}`: "@type is missing", `{"any":{"@type":"x/none"}}`: "does not contain the type",
		`{"any":{"@type":"f.M","x":1}}`: "unknown field", `{"any":{"@type":"google.protobuf.Duration"}}`: "needs the field value",
		`{"data":[]}`: "expected an object but got a list", `{"list":{}}`: "expected a list but got an object",
		`{"mask":1}`: "names of fields", `{"mask":"a_b"}`: "is not the name", `{"mask":"a,,b"}`: "is not the name", `{"mask":"1a"}`: "is not the name", `{"mask":"a b"}`: "is not the name",
		`{"flags":{"yes":0}}`: "expected true or false", `{"flags":{"true":"TWO"}}`: `flags: true: f.E has no value "TWO"`, `{"flags":{"true":null}}`: "got null",
		`{"floats":{"-1":1}}`: "does not fit", `{"floats":{"1":1e39}}`: "does not fit in 32 bits", `{"floats":[]}`: "expected an object",
		`{"small":2147483648}`: "does not fit in 32 bits", `{"small":1.5}`: "is not an integer", `{"small":1e99999}`: "is not an integer", `{"small":true}`: "got a boolean",
		`{"small":" 1"}`: "expected a number", `{"small":"+1"}`: "expected a number", `{"small":"01"}`: "expected a number", `{"small":"[1]"}`: "expected a number",
		`{"unsigned":-1}`: "without a sign", `{"unsigned":[]}`: "expected a number",
		`{"number":"a"}`: "expected a number", `{"number":1e999}`: "does not fit in 64 bits",
		`{"dataBytes":1}`: "expected a text", `{"dataBytes":"*"}`: "illegal base64",
		`{"a":"x","b":1}`:                          "another field of choice is also set",
		`{"dataBytes":"YQ==","data_bytes":"YQ=="}`: "set twice",
		`{"enums":[null]}`:                         "enums: 0: expected a value but got null", `{"enums":[1.5]}`: "is not an integer",
		`{"text":1}`: "expected a text but got a number", `{"is":"true"}`: "expected true or false but got a text",
		`{"big":-1}`: "does not fit in 64 bits",
	} {
		if data, err := message.Encode([]byte(in), false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %x, %v, want %q", in, data, err, want)
		}
	}
	// Unknown names are left out if that is wanted.
	data, err := message.Encode([]byte(`{"x":1,"flags":{"true":"TWO"},"enums":["TWO","ONE"],"any":{"x":1},"small":5}`), true)
	if err != nil || string(data) != "\x1a\x00\x70\x05\xa2\x01\x01\x01" {
		t.Errorf("got %x, %v", data, err)
	}
}

func TestInvalidProtobuf(t *testing.T) {
	message := loadForms(t)
	nested := ""
	for range maxAny + 1 {
		// Each level is an Any in a message, whose lengths need up to 3 bytes.
		value := "\x0a\x05x/f.M\x12" + length(len(nested)) + nested
		nested = "\x1a" + length(len(value)) + value
	}
	for data, want := range map[string]string{
		"\xaa\x01\x01\xff":          "text: text is not valid UTF-8",
		"\x92\x01\x01a\x98\x01\x01": "another field of choice is also set",
		"\x0a\x02\x10\x01\x0a\x0b\x10\xff\xff\xff\xff\xff\xff\xff\xff\xff\x01": "are not a valid time",
		"\x12\x0d\x08\x01\x10\xff\xff\xff\xff\xff\xff\xff\xff\xff\x01":         "are not a valid duration",
		"\x1a\x03\x12\x01a":                            "an Any has no type",
		"\x1a\x03\x0a\x01a":                            "does not contain the type",
		"\x1a\x0a\x0a\x05x/f.M\x12\x01\xff":            "is not a f.M",
		"\x2a\x04\x08\x00\x20\x01":                     "more than one value",
		"\x2a\x09\x11\x00\x00\x00\x00\x00\x00\xf8\x7f": "infinite or NaN",
		"\x42\x05\x0a\x03aB_":                          "cannot be used in JSON",
		"\xf0\x01":                                     "is not a f.M",
		nested:                                         "too many messages of type Any",
	} {
		if out, err := message.ToJSON([]byte(data)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%x: got %s, %v, want %q", data, out, err, want)
		}
		if out, err := message.Decode(ContentType, []byte(data)); err == nil && !strings.Contains(want, "NaN") {
			t.Errorf("%x: got %v", data, out)
		}
	}
	// A path is short, also for a deep message.
	if _, err := message.ToJSON([]byte(nested)); err == nil || strings.Count(err.Error(), "any: ") != maxPath {
		t.Errorf("got %v", err)
	}
}

// length returns a number as a varint.
func length(n int) string {
	out := ""
	for ; n >= 0x80; n >>= 7 {
		out += string([]byte{byte(n) | 0x80})
	}
	return out + string([]byte{byte(n)})
}

func TestGroups(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.proto")
	if err := os.WriteFile(path, []byte(`syntax = "proto2"; package a; message A { optional group G = 1 { optional string x = 1; } } message B { optional A a = 1; required string y = 2; }`), 0o600); err != nil {
		t.Fatal(err)
	}
	registry := NewRegistry()
	if err := registry.Load(path); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.A", "a.B"} {
		if _, err := registry.Message(name); err == nil || !strings.Contains(err.Error(), "groups are not supported") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}
