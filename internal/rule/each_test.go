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
	"strings"
	"testing"

	"github.com/vedadiyan/exql/lang"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

func TestEach(t *testing.T) {
	ctx, node, request := newRequest("")
	pair := func(name string, list lang.Value) lang.Value {
		return lang.MapValue{"name": lang.StringValue(name), "list": list}
	}
	pipeline.StateFrom(ctx).SetVars(lang.MapValue{"rows": lang.ListValue{
		pair("a", lang.ListValue{lang.NumberValue(1), lang.NumberValue(2)}), pair("b", nil),
	}})
	for _, test := range []struct {
		source any
		want   string
	}{
		{map[string]any{"$each": "${vars.rows}", "$value": "${item.name}"}, `["a","b"]`},
		{map[string]any{"$each": "${vars.rows}", "$value": "${param('id')}-${item.name}"}, `["42-a","42-b"]`},
		{map[string]any{"$each": "${vars.rows}", "$as": "row", "$where": "row.name == 'b'", "$value": map[string]any{"n": "${row.name}", "fixed": 1}}, `[{"fixed":1,"n":"b"}]`},
		{map[string]any{"$each": "${vars.rows}", "$as": "row", "$value": map[string]any{"$each": "${row.list}", "$value": []any{"${row.name}", "${item}"}}}, `[[["a",1],["a",2]],[]]`},
		{map[string]any{"$each": []any{1, "${vars.rows[0].name}"}, "$value": "${item}"}, `[1,"a"]`},
		{map[string]any{"$each": "${vars.missing}", "$value": 1}, `[]`},
	} {
		value, err := CompileValue(test.source)
		if err != nil {
			t.Errorf("%v: %v", test.source, err)
			continue
		}
		got, _, err := value.Content(ctx, node, request)
		if err != nil || string(got) != test.want {
			t.Errorf("%v: got %s, %v, want %s", test.source, got, err, test.want)
		}
	}
	for _, source := range []map[string]any{
		{"$each": "${vars.rows[0].name}", "$value": 1},
		{"$each": "${vars.rows}", "$where": "item.name", "$value": 1},
		{"$each": "${vars.rows}", "$value": "${string.upper()}"},
		{"$each": "${string.upper()}", "$value": 1},
	} {
		value, err := CompileValue(source)
		if err != nil {
			t.Errorf("%v: %v", source, err)
			continue
		}
		if got, err := value.Evaluate(ctx, node, request); err == nil {
			t.Errorf("%v: got %v", source, got)
		}
	}
}

func TestInvalidEach(t *testing.T) {
	for want, source := range map[string]map[string]any{
		"needs a $value":              {"$each": "${vars.a}"},
		"cannot be used with":         {"$each": "${vars.a}", "$value": 1, "a": 1},
		"a b is not a name":           {"$each": "${vars.a}", "$value": 1, "$as": "a b"},
		"1 is not a name":             {"$each": "${vars.a}", "$value": 1, "$as": 1},
		"2a is not a name":            {"$each": "${vars.a}", "$value": 1, "$as": "2a"},
		"name \"http\" is already":    {"$each": "${vars.a}", "$value": 1, "$as": "http"},
		"name \"request\" is already": {"$each": "${vars.a}", "$value": 1, "$as": "request"},
		"name \"in\" is already":      {"$each": "${vars.a}", "$value": 1, "$as": "in"},
		"name \"item\" is already":    {"$each": "${vars.a}", "$value": map[string]any{"$each": "${item}", "$value": 1}},
		"$where is not a rule":        {"$each": "${vars.a}", "$value": 1, "$where": 1},
		"$where: expression":          {"$each": "${vars.a}", "$value": 1, "$where": "x"},
		"$each: expression":           {"$each": "${item}", "$value": 1},
		"$value: expression":          {"$each": "${vars.a}", "$value": "${x}"},
	} {
		if _, err := CompileValue(source); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: got %v, want %q", source, err, want)
		}
	}
	if _, err := Compile("item"); err == nil {
		t.Error("item exists without a list")
	}
	if _, ok := EachValue("a"); ok {
		t.Error("a text is a list")
	}
}
