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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/vedadiyan/exql/lang"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// Refs lists what an expression uses.
	Refs struct {
		// RequestBody is set for the body of the request.
		RequestBody bool
		// ResponseBody is set for the body of a response.
		ResponseBody bool
		// Services lists the filters whose answers are used.
		Services []string
		// Vars lists the variables.
		Vars []string
		// AllVars is set if every variable can be used.
		AllVars bool
	}

	// Value is a structure of texts, lists and maps in which every text can contain
	// expressions. A text that is a single expression keeps the type of its value, so
	// that a number stays a number in JSON.
	Value struct {
		node any
		refs Refs
	}
)

// Add adds the references of another expression.
func (r *Refs) Add(other Refs) {
	r.RequestBody = r.RequestBody || other.RequestBody
	r.ResponseBody = r.ResponseBody || other.ResponseBody
	r.Services = append(r.Services, other.Services...)
	r.Vars = append(r.Vars, other.Vars...)
	r.AllVars = r.AllVars || other.AllVars
}

// CompileValue checks the expressions in a value that was read from YAML.
func CompileValue(source any) (*Value, error) {
	out := new(Value)
	node, err := out.compile(source, nil)
	if err != nil {
		return nil, err
	}
	out.node = node
	return out, nil
}

// compile checks a part of the value. It can also use the variables in locals.
func (v *Value) compile(source any, locals []string) (any, error) {
	switch source := source.(type) {
	case nil, bool, int, int64, uint64, float64:
		{
			return source, nil
		}
	case string:
		{
			template, err := compileTemplate(source, locals)
			if err != nil {
				return nil, err
			}
			v.refs.Add(template.refs)
			if len(template.parts) == 1 {
				if rule, ok := template.parts[0].(*Rule); ok {
					return rule, nil
				}
			}
			return template, nil
		}
	case []any:
		{
			out := make([]any, len(source))
			for i := range source {
				node, err := v.compile(source[i], locals)
				if err != nil {
					return nil, fmt.Errorf("[%d]: %w", i, err)
				}
				out[i] = node
			}
			return out, nil
		}
	case map[string]any:
		{
			if _, ok := source[eachList]; ok {
				return v.compileEach(source, locals)
			}
			out := make(map[string]any, len(source))
			for name := range source {
				node, err := v.compile(source[name], locals)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", name, err)
				}
				out[name] = node
			}
			return out, nil
		}
	default:
		{
			return nil, fmt.Errorf("%v has type %T, write it in quotes", source, source)
		}
	}
}

// Refs returns what the value uses.
func (v *Value) Refs() Refs {
	return v.refs
}

// IsText returns whether the value is a text and not a structure.
func (v *Value) IsText() bool {
	switch v.node.(type) {
	case *Template, *Rule:
		{
			return true
		}
	default:
		{
			return false
		}
	}
}

// Evaluate returns the value with the results of its expressions.
func (v *Value) Evaluate(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) (lang.Value, error) {
	return evaluate(ctx, v.node, responseNode, request)
}

// evaluate returns a part of the value.
func evaluate(ctx context.Context, node any, responseNode pipeline.ResponseNode, request *http.Request) (lang.Value, error) {
	switch node := node.(type) {
	case *Rule:
		{
			out, err := node.Evaluate(ctx, responseNode, request)
			return toValue(out), err
		}
	case *Template:
		{
			out, err := node.Execute(ctx, responseNode, request)
			return lang.StringValue(out), err
		}
	case []any:
		{
			out := make(lang.ListValue, len(node))
			for i := range node {
				value, err := evaluate(ctx, node[i], responseNode, request)
				if err != nil {
					return nil, err
				}
				out[i] = value
			}
			return out, nil
		}
	case map[string]any:
		{
			out := make(lang.MapValue, len(node))
			for name := range node {
				value, err := evaluate(ctx, node[name], responseNode, request)
				if err != nil {
					return nil, err
				}
				out[name] = value
			}
			return out, nil
		}
	case *each:
		{
			return node.evaluate(ctx, responseNode, request)
		}
	default:
		{
			return node, nil
		}
	}
}

// Content returns the value as a body with its type. A text is used as it is, and
// everything else is JSON.
func (v *Value) Content(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) ([]byte, string, error) {
	value, err := v.Evaluate(ctx, responseNode, request)
	if err != nil {
		return nil, "", err
	}
	if v.IsText() {
		switch value := value.(type) {
		case lang.StringValue:
			{
				return []byte(value), "text/plain; charset=utf-8", nil
			}
		case nil:
			{
				return nil, "", fmt.Errorf("body has no value")
			}
		}
	}
	out, err := MarshalJSON(value)
	return out, "application/json", err
}

// MarshalJSON returns a value as JSON. Characters such as < are not escaped.
func MarshalJSON(value any) ([]byte, error) {
	out := new(bytes.Buffer)
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}
