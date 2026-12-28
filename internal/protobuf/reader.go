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
	"errors"
	"fmt"
	"math"
	"strconv"
	"unicode/utf8"

	"github.com/vedadiyan/exql/lang"
)

type (
	// reader converts the values of Protolizer to the ones for rules, or for JSON.
	reader struct {
		// isJSON is set for JSON, where integers with 64 bits are texts.
		isJSON bool
		// depth is the number of messages of type Any around the current one.
		depth int
	}

	// pathError is an error in a field. The names are stored from the inside to the
	// outside, so that an error in a deep message stays cheap.
	pathError struct {
		names []string
		err   error
	}
)

// maxPath is the number of names that an error shows.
const maxPath = 10

// errText is returned for a text that other programs would not accept.
var errText = errors.New("text is not valid UTF-8")

// inField adds the name of a field to an error.
func inField(name string, err error) error {
	var out *pathError
	if !errors.As(err, &out) {
		out = &pathError{err: err}
	}
	out.names = append(out.names, name)
	return out
}

// Error returns the error with the outer names of its path.
func (e *pathError) Error() string {
	path := ""
	for i := len(e.names) - 1; i >= max(0, len(e.names)-maxPath); i-- {
		path += e.names[i] + ": "
	}
	return path + e.err.Error()
}

// Unwrap returns the error without its path.
func (e *pathError) Unwrap() error {
	return e.err
}

// message returns the fields of a message.
func (r *reader) message(m *Message, in map[string]any) (lang.Value, error) {
	if m.form != nil {
		return m.form.read(r, m, in)
	}
	return r.fields(m, in)
}

// fields returns the fields of a message without a special form.
func (r *reader) fields(m *Message, in map[string]any) (lang.MapValue, error) {
	out := make(lang.MapValue, len(m.fields))
	for i, f := range m.fields {
		value, ok := in[f.name]
		if !ok && f.presence {
			continue
		}
		if ok && f.oneof != "" && isTwice(m.fields[:i], f, in) {
			// Kontrol and the service could use different ones.
			return nil, inField(f.name, fmt.Errorf("another field of %s is also set", f.oneof))
		}
		found, err := r.field(f, value)
		if err != nil {
			return nil, inField(f.name, err)
		}
		out[f.name] = found
	}
	return out, nil
}

// isTwice returns whether one of the fields belongs to the same group as f and is
// set.
func isTwice(fields []*field, f *field, in map[string]any) bool {
	for _, other := range fields {
		if other.oneof == f.oneof {
			if _, ok := in[other.name]; ok {
				return true
			}
		}
	}
	return false
}

// field returns the value of a field. It is nil if the field is missing.
func (r *reader) field(f *field, value any) (lang.Value, error) {
	switch {
	case f.key != nil:
		{
			entries, _ := value.(map[any]any)
			out := make(lang.MapValue, len(entries))
			for key, value := range entries {
				name, err := keyName(key)
				if err != nil {
					return nil, err
				}
				if out[name], err = r.element(f.value, value); err != nil {
					return nil, inField(name, err)
				}
			}
			return out, nil
		}
	case f.isList:
		{
			items, _ := value.([]any)
			out := make(lang.ListValue, len(items))
			for i := range items {
				var err error
				if out[i], err = r.element(f.value, items[i]); err != nil {
					return nil, inField(strconv.Itoa(i), err)
				}
			}
			return out, nil
		}
	default:
		{
			return r.element(f.value, value)
		}
	}
}

// element returns a single value. The default is returned for nil.
func (r *reader) element(e *element, value any) (lang.Value, error) {
	switch e.kind {
	case messageKind:
		{
			fields, _ := value.(map[string]any)
			return r.message(e.message, fields)
		}
	case enumKind:
		{
			number, _ := value.(int64)
			if e.enum.name == nullValue {
				return nil, nil
			}
			if name, ok := e.enum.names[int32(number)]; ok {
				return lang.StringValue(name), nil
			}
			return lang.NumberValue(number), nil
		}
	case boolKind:
		{
			is, _ := value.(bool)
			return lang.BoolValue(is), nil
		}
	case stringKind:
		{
			text, _ := value.(string)
			if !utf8.ValidString(text) {
				return nil, errText
			}
			return lang.StringValue(text), nil
		}
	case bytesKind:
		{
			data, _ := value.([]byte)
			return lang.StringValue(base64.StdEncoding.EncodeToString(data)), nil
		}
	case floatKind:
		{
			number, _ := value.(float32)
			if r.isJSON {
				// The shortest text for 32 bits is shorter than the one for 64 bits.
				short, err := strconv.ParseFloat(strconv.FormatFloat(float64(number), 'g', -1, 32), 64)
				return r.float(short), err
			}
			return lang.NumberValue(number), nil
		}
	case doubleKind:
		{
			number, _ := value.(float64)
			return r.float(number), nil
		}
	case uint32Kind, fixed32Kind:
		{
			number, _ := value.(uint64)
			return lang.NumberValue(number), nil
		}
	case uint64Kind, fixed64Kind:
		{
			number, _ := value.(uint64)
			if r.isJSON || number > maxExact {
				return lang.StringValue(strconv.FormatUint(number, 10)), nil
			}
			return lang.NumberValue(number), nil
		}
	case int64Kind, sint64Kind, sfixed64Kind:
		{
			number, _ := value.(int64)
			if r.isJSON || number > maxExact || number < -maxExact {
				return lang.StringValue(strconv.FormatInt(number, 10)), nil
			}
			return lang.NumberValue(number), nil
		}
	default:
		{
			number, _ := value.(int64)
			return lang.NumberValue(number), nil
		}
	}
}

// float returns a number. JSON has no numbers for some values.
func (r *reader) float(number float64) lang.Value {
	switch {
	case !r.isJSON:
		{
			return lang.NumberValue(number)
		}
	case math.IsNaN(number):
		{
			return lang.StringValue(notANumber)
		}
	case math.IsInf(number, 1):
		{
			return lang.StringValue(infinity)
		}
	case math.IsInf(number, -1):
		{
			return lang.StringValue("-" + infinity)
		}
	default:
		{
			return lang.NumberValue(number)
		}
	}
}

// keyName returns the key of a map as a text.
func keyName(key any) (string, error) {
	switch key := key.(type) {
	case string:
		{
			if !utf8.ValidString(key) {
				return "", errText
			}
			return key, nil
		}
	case int64:
		{
			return strconv.FormatInt(key, 10), nil
		}
	case uint64:
		{
			return strconv.FormatUint(key, 10), nil
		}
	default:
		{
			return fmt.Sprint(key), nil
		}
	}
}
