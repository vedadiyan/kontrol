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
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// parser converts JSON to the values of Protolizer.
type parser struct {
	// lenient leaves out unknown fields and unknown values of enums.
	lenient bool
}

const (
	// notANumber is the text for a result that is not a number, such as 0/0.
	notANumber = "NaN"
	// infinity is the text for a number that is too large, which can have a sign.
	infinity = "Infinity"
	// maxDigits is more than the largest integer has.
	maxDigits = 40
)

// errIgnored is returned for a value that has to be left out.
var errIgnored = errors.New("value is not known")

// message returns the fields of a message.
func (p *parser) message(m *Message, value any) (map[string]any, error) {
	if m.form != nil {
		return m.form.parse(p, m, value)
	}
	return p.fields(m, value)
}

// fields returns the fields of a message without a special form.
func (p *parser) fields(m *Message, value any) (map[string]any, error) {
	in, ok := value.(map[string]any)
	if !ok {
		return nil, unexpected("an object", value)
	}
	out := make(map[string]any, len(in))
	for name, value := range in {
		f, ok := m.names[name]
		if !ok {
			if p.lenient {
				continue
			}
			return nil, fmt.Errorf("unknown field %q", name)
		}
		if value == nil && !f.acceptsNull() {
			continue
		}
		if _, ok := out[f.name]; ok {
			return nil, inField(name, errors.New("the field is set twice"))
		}
		if f.oneof != "" && isTwice(m.fields, f, out) {
			return nil, inField(name, fmt.Errorf("another field of %s is also set", f.oneof))
		}
		found, err := p.field(f, value)
		if errors.Is(err, errIgnored) {
			continue
		}
		if err != nil {
			return nil, inField(name, err)
		}
		out[f.name] = found
	}
	return out, nil
}

// acceptsNull returns whether null is a value, and not a missing field.
func (f *field) acceptsNull() bool {
	return f.key == nil && !f.isList && f.value.acceptsNull()
}

// acceptsNull returns whether null is a value.
func (e *element) acceptsNull() bool {
	return e.message != nil && e.message.name == anyValue || e.enum != nil && e.enum.name == nullValue
}

// field returns the value of a field.
func (p *parser) field(f *field, value any) (any, error) {
	switch {
	case f.key != nil:
		{
			in, ok := value.(map[string]any)
			if !ok {
				return nil, unexpected("an object", value)
			}
			out := make(map[any]any, len(in))
			for name, value := range in {
				key, err := p.key(f.key, name)
				if err != nil {
					return nil, inField(name, err)
				}
				found, err := p.element(f.value, value)
				if errors.Is(err, errIgnored) {
					continue
				}
				if err != nil {
					return nil, inField(name, err)
				}
				out[key] = found
			}
			return out, nil
		}
	case f.isList:
		{
			in, ok := value.([]any)
			if !ok {
				return nil, unexpected("a list", value)
			}
			out := make([]any, 0, len(in))
			for i := range in {
				found, err := p.element(f.value, in[i])
				if errors.Is(err, errIgnored) {
					continue
				}
				if err != nil {
					return nil, inField(strconv.Itoa(i), err)
				}
				out = append(out, found)
			}
			return out, nil
		}
	default:
		{
			return p.element(f.value, value)
		}
	}
}

// key returns the key of a map. All keys are texts in JSON.
func (p *parser) key(e *element, name string) (any, error) {
	if e.kind != boolKind {
		return p.element(e, name)
	}
	switch name {
	case "true":
		{
			return true, nil
		}
	case "false":
		{
			return false, nil
		}
	default:
		{
			return nil, unexpected("true or false", name)
		}
	}
}

// element returns a single value.
func (p *parser) element(e *element, value any) (any, error) {
	if value == nil && !e.acceptsNull() {
		return nil, unexpected("a value", value)
	}
	switch e.kind {
	case messageKind:
		{
			return p.message(e.message, value)
		}
	case enumKind:
		{
			return p.enum(e.enum, value)
		}
	case boolKind:
		{
			if out, ok := value.(bool); ok {
				return out, nil
			}
			return nil, unexpected("true or false", value)
		}
	case stringKind:
		{
			if out, ok := value.(string); ok {
				return out, nil
			}
			return nil, unexpected("a text", value)
		}
	case bytesKind:
		{
			text, ok := value.(string)
			if !ok {
				return nil, unexpected("a text", value)
			}
			return parseBytes(text)
		}
	case floatKind:
		{
			out, err := parseFloat(value, 32)
			return float32(out), err
		}
	case doubleKind:
		{
			return parseFloat(value, 64)
		}
	case uint32Kind, fixed32Kind:
		{
			return parseUnsigned(value, 32)
		}
	case uint64Kind, fixed64Kind:
		{
			return parseUnsigned(value, 64)
		}
	case int64Kind, sint64Kind, sfixed64Kind:
		{
			return parseSigned(value, 64)
		}
	default:
		{
			return parseSigned(value, 32)
		}
	}
}

// enum returns the number of a value, which can be a name or a number.
func (p *parser) enum(e *enum, value any) (any, error) {
	name, ok := value.(string)
	switch {
	case ok:
		{
			if number, ok := e.numbers[name]; ok {
				return int64(number), nil
			}
			if p.lenient {
				return nil, errIgnored
			}
			return nil, fmt.Errorf("%s has no value %q", e.name, name)
		}
	case value == nil:
		{
			return int64(0), nil
		}
	default:
		{
			return parseSigned(value, 32)
		}
	}
}

// parseBytes decodes a text in base64. The characters for addresses are accepted
// too, and the end can be missing.
func parseBytes(text string) ([]byte, error) {
	encoding := base64.StdEncoding
	if strings.ContainsAny(text, "-_") {
		encoding = base64.URLEncoding
	}
	if len(text)%4 != 0 {
		encoding = encoding.WithPadding(base64.NoPadding)
	}
	return encoding.DecodeString(text)
}

// parseFloat returns a number, which can also be a text.
func parseFloat(value any, bits int) (float64, error) {
	switch value {
	case notANumber:
		{
			return math.NaN(), nil
		}
	case infinity:
		{
			return math.Inf(1), nil
		}
	case "-" + infinity:
		{
			return math.Inf(-1), nil
		}
	}
	text, err := numberText(value)
	if err != nil {
		return 0, err
	}
	out, err := strconv.ParseFloat(text, bits)
	if err != nil {
		return 0, fmt.Errorf("%s does not fit in %d bits", shorten(text), bits)
	}
	return out, nil
}

// parseSigned returns an integer, which can also be a text.
func parseSigned(value any, bits int) (int64, error) {
	text, err := integerText(value)
	if err != nil {
		return 0, err
	}
	out, err := strconv.ParseInt(text, 10, bits)
	if err != nil {
		return 0, fmt.Errorf("%s does not fit in %d bits", shorten(text), bits)
	}
	return out, nil
}

// parseUnsigned returns an integer without a sign, which can also be a text.
func parseUnsigned(value any, bits int) (uint64, error) {
	text, err := integerText(value)
	if err != nil {
		return 0, err
	}
	out, err := strconv.ParseUint(text, 10, bits)
	if err != nil {
		return 0, fmt.Errorf("%s does not fit in %d bits without a sign", shorten(text), bits)
	}
	return out, nil
}

// numberText returns the text of a number.
func numberText(value any) (string, error) {
	switch value := value.(type) {
	case json.Number:
		{
			return string(value), nil
		}
	case string:
		{
			if value != "" && (value[0] == '-' || isDigit(value[0])) && isDigit(value[len(value)-1]) && json.Valid([]byte(value)) {
				return value, nil
			}
		}
	}
	return "", unexpected("a number", value)
}

// integerText returns the text of an integer without an exponent, so 1.5e3 becomes
// 1500.
func integerText(value any) (string, error) {
	text, err := numberText(value)
	if err != nil {
		return "", err
	}
	if !strings.ContainsAny(text, ".eE-") {
		return text, nil
	}
	number, isNegative := strings.CutPrefix(text, "-")
	exponent := 0
	if i := strings.IndexAny(number, "eE"); i >= 0 {
		// An exponent that is too large is an error below, unless the number is zero.
		if exponent, err = strconv.Atoi(number[i+1:]); err != nil || exponent > maxDigits || exponent < -len(number)-maxDigits {
			exponent = maxDigits + 1
		}
		number = number[:i]
	}
	whole, part, _ := strings.Cut(number, ".")
	digits := whole + part
	if strings.Trim(digits, "0") == "" {
		return "0", nil
	}
	end := len(whole) + exponent
	if exponent > maxDigits || end <= 0 || end < len(digits) && strings.Trim(digits[end:], "0") != "" {
		return "", fmt.Errorf("%s is not an integer that fits", shorten(text))
	}
	if end > len(digits) {
		digits += strings.Repeat("0", end-len(digits))
	}
	digits = digits[:end]
	if isNegative {
		return "-" + digits, nil
	}
	return digits, nil
}

// isDigit returns whether c is a decimal digit.
func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

// shorten returns the start of a text for an error.
func shorten(text string) string {
	if len(text) > maxDigits {
		return text[:maxDigits] + "..."
	}
	return text
}

// unexpected returns the error for a value of the wrong type.
func unexpected(want string, value any) error {
	name := "null"
	switch value.(type) {
	case map[string]any:
		{
			name = "an object"
		}
	case []any:
		{
			name = "a list"
		}
	case string:
		{
			name = "a text"
		}
	case json.Number:
		{
			name = "a number"
		}
	case bool:
		{
			name = "a boolean"
		}
	}
	return fmt.Errorf("expected %s but got %s", want, name)
}
