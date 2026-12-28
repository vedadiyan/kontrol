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
	"fmt"
	"net/http"
	"slices"

	"github.com/vedadiyan/exql/lang"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// each creates a list from another one, item by item.
	each struct {
		list any
		name string
		// where selects the items. It can be nil.
		where *Rule
		value any
	}

	// local is a variable that only exists for the items of a list.
	local struct {
		name  string
		value lang.Value
		// outer is the variable of the list around this one, or nil.
		outer *local
	}

	// localKey is the key of the variables in a context.
	localKey struct{}
)

const (
	// eachList is the field with the list whose items are used.
	eachList = "$each"
	// eachName is the field with the name of the variable for an item.
	eachName = "$as"
	// eachWhere is the field with the rule that selects items.
	eachWhere = "$where"
	// eachValue is the field with the structure for an item.
	eachValue = "$value"
	// defaultName is the variable if there is no other name.
	defaultName = "item"
)

// EachValue returns the structure for the items if source creates a list from another
// one.
func EachValue(source any) (any, bool) {
	fields, ok := source.(map[string]any)
	if !ok {
		return nil, false
	}
	if _, ok := fields[eachList]; !ok {
		return nil, false
	}
	return fields[eachValue], true
}

// compileEach checks a list that is created from another one.
func (v *Value) compileEach(source map[string]any, locals []string) (any, error) {
	for name := range source {
		if !slices.Contains([]string{eachList, eachName, eachWhere, eachValue}, name) {
			return nil, fmt.Errorf("%s cannot be used with $each", name)
		}
	}
	if _, ok := source[eachValue]; !ok {
		return nil, errors.New("$each needs a $value for the items")
	}
	out := &each{name: defaultName}
	if name, ok := source[eachName]; ok {
		if out.name, ok = name.(string); !ok || !isName(out.name) {
			return nil, fmt.Errorf("$as: %v is not a name", name)
		}
	}
	if slices.Contains(variables, out.name) || slices.Contains(locals, out.name) || libraries[out.name] != nil || slices.Contains(keywords, out.name) {
		return nil, fmt.Errorf("$as: the name %q is already used", out.name)
	}
	var err error
	if out.list, err = v.compile(source[eachList], locals); err != nil {
		return nil, fmt.Errorf("$each: %w", err)
	}
	locals = append(slices.Clip(locals), out.name)
	if where, ok := source[eachWhere]; ok {
		text, ok := where.(string)
		if !ok {
			return nil, errors.New("$where is not a rule")
		}
		if out.where, err = compile(text, locals); err != nil {
			return nil, fmt.Errorf("$where: %w", err)
		}
		v.refs.Add(out.where.refs)
	}
	if out.value, err = v.compile(source[eachValue], locals); err != nil {
		return nil, fmt.Errorf("$value: %w", err)
	}
	return out, nil
}

// evaluate returns the list. It is empty if there is nothing to create it from.
func (e *each) evaluate(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) (lang.Value, error) {
	source, err := evaluate(ctx, e.list, responseNode, request)
	if err != nil {
		return nil, err
	}
	if source == nil {
		return lang.ListValue{}, nil
	}
	list, ok := source.(lang.ListValue)
	if !ok {
		return nil, pipeline.NewStatusError(http.StatusBadRequest, "$each: expected list but got %T", source)
	}
	out := make(lang.ListValue, 0, len(list))
	outer, _ := ctx.Value(localKey{}).(*local)
	for _, item := range list {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		inner := context.WithValue(ctx, localKey{}, &local{name: e.name, value: item, outer: outer})
		if e.where != nil {
			ok, err := e.where.Bool(inner, responseNode, request)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
		}
		value, err := evaluate(inner, e.value, responseNode, request)
		if err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, nil
}

// local returns the value of a variable for the items of a list.
func (s *scope) local(name string) lang.Value {
	current, _ := s.ctx.Value(localKey{}).(*local)
	for ; current != nil; current = current.outer {
		if current.name == name {
			return current.value
		}
	}
	return nil
}

// isName returns whether a text can be the name of a variable.
func isName(text string) bool {
	if text == "" || isDigit(text[0]) {
		return false
	}
	for i := range len(text) {
		if !isLetter(text[i]) && !isDigit(text[i]) {
			return false
		}
	}
	return true
}

// isDigit returns whether c is a digit.
func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

// isLetter returns whether c can be part of a name.
func isLetter(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
