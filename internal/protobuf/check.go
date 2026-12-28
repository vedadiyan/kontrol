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
	"fmt"
	"strings"
)

// Check returns an error if a structure from the configuration cannot become this
// message, for example because a field does not exist. Texts with an expression are
// only known later. The function item returns the structure for the items of a list if
// its argument creates one.
func (m *Message) Check(source any, item func(any) (any, bool)) error {
	return checkMessage(m, source, item)
}

// checkMessage checks the structure for a message.
func checkMessage(m *Message, source any, item func(any) (any, bool)) error {
	if source == nil || isExpression(source) || m.form != nil {
		// Types such as Timestamp have their own form in JSON.
		return nil
	}
	fields, ok := source.(map[string]any)
	if _, isList := item(source); !ok || isList {
		return fmt.Errorf("%s needs fields", m.name)
	}
	for name, value := range fields {
		field, ok := m.names[name]
		if !ok {
			return fmt.Errorf("%s has no field %q", m.name, name)
		}
		if err := checkField(field, value, item); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

// checkField checks the value for a field.
func checkField(field *field, value any, item func(any) (any, bool)) error {
	if value == nil || isExpression(value) {
		return nil
	}
	created, isEach := item(value)
	switch {
	case field.key != nil:
		{
			entries, ok := value.(map[string]any)
			if !ok || isEach {
				return fmt.Errorf("needs a map")
			}
			for name, entry := range entries {
				if err := checkSingle(field.value, entry, item); err != nil {
					return fmt.Errorf("%s: %w", name, err)
				}
			}
			return nil
		}
	case field.isList:
		{
			if isEach {
				return checkSingle(field.value, created, item)
			}
			list, ok := value.([]any)
			if !ok {
				return fmt.Errorf("needs a list")
			}
			for i := range list {
				if err := checkSingle(field.value, list[i], item); err != nil {
					return fmt.Errorf("[%d]: %w", i, err)
				}
			}
			return nil
		}
	default:
		{
			return checkSingle(field.value, value, item)
		}
	}
}

// checkSingle checks a value that is not a list or a map.
func checkSingle(e *element, value any, item func(any) (any, bool)) error {
	if e.message != nil {
		return checkMessage(e.message, value, item)
	}
	if value == nil || isExpression(value) {
		return nil
	}
	switch value := value.(type) {
	case map[string]any, []any:
		{
			return fmt.Errorf("needs a single value of type %s", e.kind)
		}
	case string:
		{
			if e.enum == nil || e.enum.name == nullValue {
				return nil
			}
			if _, ok := e.enum.numbers[value]; !ok {
				return fmt.Errorf("%s has no value %q", e.enum.name, value)
			}
		}
	}
	return nil
}

// isExpression returns whether a value is a text whose content is only known later.
func isExpression(value any) bool {
	text, ok := value.(string)
	return ok && strings.Contains(text, "${")
}
