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
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/vedadiyan/exql/lang"
)

// form is the form in JSON of a message that is not an object with its fields.
type form struct {
	read  func(r *reader, m *Message, in map[string]any) (lang.Value, error)
	parse func(p *parser, m *Message, value any) (map[string]any, error)
}

const (
	// anyValue is the message that can have every value of JSON.
	anyValue = "google.protobuf.Value"
	// nullValue is the enum that stands for null.
	nullValue = "google.protobuf.NullValue"
	// emptyMessage has no value in an Any, unlike the other special forms.
	emptyMessage = "google.protobuf.Empty"
	// typeName is the field with the type of an Any in JSON.
	typeName = "@type"

	// maxAny is the number of messages of type Any that can be inside each other. Each
	// of them is decoded on its own, so Protolizer cannot count them.
	maxAny = 100

	// firstSecond and lastSecond limit a Timestamp to the years 1 to 9999.
	firstSecond = -62135596800
	lastSecond  = 253402300799
	// maxDuration is the number of seconds in about 10,000 years.
	maxDuration = 315576000000
)

// forms has the special forms that protobuf defines for JSON.
var forms map[string]*form

// init sets the forms. They use each other, so they cannot be set directly.
func init() {
	wrapper := &form{read: readWrapper, parse: parseWrapper}
	forms = map[string]*form{
		"google.protobuf.Any":         {read: readAny, parse: parseAny},
		"google.protobuf.Timestamp":   {read: readTimestamp, parse: parseTimestamp},
		"google.protobuf.Duration":    {read: readDuration, parse: parseDuration},
		"google.protobuf.FieldMask":   {read: readFieldMask, parse: parseFieldMask},
		emptyMessage:                  {read: readEmpty, parse: (*parser).fields},
		"google.protobuf.Struct":      {read: readOnly("fields"), parse: parseOnly("fields")},
		"google.protobuf.ListValue":   {read: readOnly("values"), parse: parseOnly("values")},
		anyValue:                      {read: readValue, parse: parseValue},
		"google.protobuf.DoubleValue": wrapper,
		"google.protobuf.FloatValue":  wrapper,
		"google.protobuf.Int64Value":  wrapper,
		"google.protobuf.UInt64Value": wrapper,
		"google.protobuf.Int32Value":  wrapper,
		"google.protobuf.UInt32Value": wrapper,
		"google.protobuf.BoolValue":   wrapper,
		"google.protobuf.StringValue": wrapper,
		"google.protobuf.BytesValue":  wrapper,
	}
}

// readOnly returns a message as the value of its only field.
func readOnly(name string) func(*reader, *Message, map[string]any) (lang.Value, error) {
	return func(r *reader, m *Message, in map[string]any) (lang.Value, error) {
		return r.field(m.names[name], in[name])
	}
}

// parseOnly returns a message whose only field has the value.
func parseOnly(name string) func(*parser, *Message, any) (map[string]any, error) {
	return func(p *parser, m *Message, value any) (map[string]any, error) {
		out, err := p.field(m.names[name], value)
		if err != nil {
			return nil, err
		}
		return map[string]any{name: out}, nil
	}
}

// readWrapper returns the value in a wrapper such as StringValue.
func readWrapper(r *reader, m *Message, in map[string]any) (lang.Value, error) {
	return readOnly("value")(r, m, in)
}

// parseWrapper returns a wrapper with the value.
func parseWrapper(p *parser, m *Message, value any) (map[string]any, error) {
	return parseOnly("value")(p, m, value)
}

// readEmpty returns an object without fields.
func readEmpty(*reader, *Message, map[string]any) (lang.Value, error) {
	return lang.MapValue{}, nil
}

// readTimestamp returns a time such as 2026-01-02T03:04:05Z.
func readTimestamp(_ *reader, _ *Message, in map[string]any) (lang.Value, error) {
	seconds, _ := in["seconds"].(int64)
	nanos, _ := in["nanos"].(int64)
	if seconds < firstSecond || seconds > lastSecond || nanos < 0 || nanos >= int64(time.Second) {
		return nil, fmt.Errorf("%d seconds and %d nanoseconds are not a valid time", seconds, nanos)
	}
	return lang.StringValue(time.Unix(seconds, 0).UTC().Format("2006-01-02T15:04:05") + fraction(nanos) + "Z"), nil
}

// parseTimestamp returns a time.
func parseTimestamp(_ *parser, _ *Message, value any) (map[string]any, error) {
	text, ok := value.(string)
	if !ok {
		return nil, unexpected("a time", value)
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return nil, fmt.Errorf("%q is not a time such as 2026-01-02T03:04:05Z", shorten(text))
	}
	_, part, _ := strings.Cut(text, ".")
	if at.Unix() < firstSecond || at.Unix() > lastSecond || strings.Contains(text, ",") || len(part) > 9 && isDigit(part[9]) {
		return nil, fmt.Errorf("the time %q is not supported", shorten(text))
	}
	return newSeconds(at.Unix(), int64(at.Nanosecond())), nil
}

// readDuration returns a number of seconds such as 1.5s.
func readDuration(_ *reader, _ *Message, in map[string]any) (lang.Value, error) {
	seconds, _ := in["seconds"].(int64)
	nanos, _ := in["nanos"].(int64)
	if seconds < -maxDuration || seconds > maxDuration || nanos <= -int64(time.Second) || nanos >= int64(time.Second) || seconds > 0 && nanos < 0 || seconds < 0 && nanos > 0 {
		return nil, fmt.Errorf("%d seconds and %d nanoseconds are not a valid duration", seconds, nanos)
	}
	sign := ""
	if seconds < 0 || nanos < 0 {
		sign, seconds, nanos = "-", -seconds, -nanos
	}
	return lang.StringValue(sign + strconv.FormatInt(seconds, 10) + fraction(nanos) + "s"), nil
}

// parseDuration returns a duration.
func parseDuration(_ *parser, _ *Message, value any) (map[string]any, error) {
	text, ok := value.(string)
	if !ok {
		return nil, unexpected("a duration", value)
	}
	invalid := fmt.Errorf("%q is not a duration such as 1.5s", shorten(text))
	number, ok := strings.CutSuffix(text, "s")
	number, isNegative := strings.CutPrefix(number, "-")
	if !isNegative {
		number = strings.TrimPrefix(number, "+")
	}
	whole, part, _ := strings.Cut(number, ".")
	if !ok || whole+part == "" || strings.Trim(whole+part, "0123456789") != "" || len(part) > 9 || len(whole) > 1 && whole[0] == '0' {
		return nil, invalid
	}
	seconds, err := strconv.ParseInt("0"+whole, 10, 64)
	if err != nil || seconds > maxDuration {
		return nil, invalid
	}
	nanos, err := strconv.ParseInt((part + "000000000")[:9], 10, 64)
	if err != nil {
		return nil, invalid
	}
	if isNegative {
		seconds, nanos = -seconds, -nanos
	}
	return newSeconds(seconds, nanos), nil
}

// newSeconds returns the fields of a Timestamp or a Duration.
func newSeconds(seconds int64, nanos int64) map[string]any {
	return map[string]any{"seconds": seconds, "nanos": nanos}
}

// fraction returns nanoseconds with a point and 3, 6 or 9 digits, or an empty text if
// there are none.
func fraction(nanos int64) string {
	if nanos == 0 {
		return ""
	}
	out := fmt.Sprintf(".%09d", nanos)
	return strings.TrimSuffix(strings.TrimSuffix(out, "000"), "000")
}

// readFieldMask returns the names of fields with a comma between them.
func readFieldMask(_ *reader, _ *Message, in map[string]any) (lang.Value, error) {
	paths, _ := in["paths"].([]any)
	out := make([]string, len(paths))
	for i := range paths {
		path, _ := paths[i].(string)
		out[i] = toCamel(path)
		if !isPath(path) || toSnake(out[i]) != path {
			return nil, fmt.Errorf("the path %q cannot be used in JSON", shorten(path))
		}
	}
	return lang.StringValue(strings.Join(out, ",")), nil
}

// parseFieldMask returns names of fields.
func parseFieldMask(_ *parser, _ *Message, value any) (map[string]any, error) {
	text, ok := value.(string)
	if !ok {
		return nil, unexpected("names of fields", value)
	}
	out := make([]any, 0)
	if text = strings.TrimSpace(text); text != "" {
		for path := range strings.SplitSeq(text, ",") {
			if !isPath(path) || strings.Contains(path, "_") {
				return nil, fmt.Errorf("%q is not the name of a field", shorten(path))
			}
			out = append(out, toSnake(path))
		}
	}
	return map[string]any{"paths": out}, nil
}

// isPath returns whether a text consists of names with a point between them.
func isPath(text string) bool {
	for name := range strings.SplitSeq(text, ".") {
		if name == "" || isDigit(name[0]) {
			return false
		}
		for i := range len(name) {
			c := name[i] | 0x20
			if !isDigit(name[i]) && name[i] != '_' && (c < 'a' || c > 'z') {
				return false
			}
		}
	}
	return true
}

// toCamel converts a name such as user_id to userId.
func toCamel(text string) string {
	out := make([]byte, 0, len(text))
	isNext := false
	for i := range len(text) {
		c := text[i]
		if c != '_' {
			if isNext && c >= 'a' && c <= 'z' {
				c -= 'a' - 'A'
			}
			out = append(out, c)
		}
		isNext = c == '_'
	}
	return string(out)
}

// toSnake converts a name such as userId to user_id.
func toSnake(text string) string {
	out := make([]byte, 0, len(text)+1)
	for i := range len(text) {
		c := text[i]
		if c >= 'A' && c <= 'Z' {
			out = append(out, '_')
			c += 'a' - 'A'
		}
		out = append(out, c)
	}
	return string(out)
}

// readValue returns the value in a Value, which can have every type of JSON.
func readValue(r *reader, m *Message, in map[string]any) (lang.Value, error) {
	if len(in) > 1 {
		return nil, errors.New("a Value has more than one value")
	}
	for name, value := range in {
		if number, ok := value.(float64); ok && (math.IsNaN(number) || math.IsInf(number, 0)) {
			return nil, errors.New("a Value cannot be infinite or NaN")
		}
		return r.field(m.names[name], value)
	}
	return nil, nil
}

// parseValue returns a Value with a value of JSON.
func parseValue(p *parser, m *Message, value any) (map[string]any, error) {
	name := "numberValue"
	switch value.(type) {
	case nil:
		{
			name = "nullValue"
		}
	case bool:
		{
			name = "boolValue"
		}
	case string:
		{
			name = "stringValue"
		}
	case map[string]any:
		{
			name = "structValue"
		}
	case []any:
		{
			name = "listValue"
		}
	}
	return parseOnly(name)(p, m, value)
}

// typeOf returns the message for the type of an Any.
func typeOf(m *Message, address string) (*Message, error) {
	out, err := m.types.lookup(address[strings.LastIndexByte(address, '/')+1:])
	if err == nil && out == nil {
		err = fmt.Errorf("the .proto file does not contain the type %q", shorten(address))
	}
	return out, err
}

// readAny returns a message together with its type.
func readAny(r *reader, m *Message, in map[string]any) (lang.Value, error) {
	address, _ := in["typeUrl"].(string)
	data, _ := in["value"].([]byte)
	if address == "" {
		if len(data) != 0 {
			return nil, errors.New("an Any has no type")
		}
		return lang.MapValue{}, nil
	}
	if r.depth >= maxAny {
		return nil, errors.New("too many messages of type Any are inside each other")
	}
	message, err := typeOf(m, address)
	if err != nil {
		return nil, err
	}
	fields, err := message.unmarshal(data)
	if err != nil {
		return nil, err
	}
	inner := &reader{isJSON: r.isJSON, depth: r.depth + 1}
	if message.form != nil && message.name != emptyMessage {
		value, err := inner.message(message, fields)
		return lang.MapValue{typeName: lang.StringValue(address), "value": value}, err
	}
	out, err := inner.fields(message, fields)
	if err != nil {
		return nil, err
	}
	out[typeName] = lang.StringValue(address)
	return out, nil
}

// parseAny returns a message together with its type.
func parseAny(p *parser, m *Message, value any) (map[string]any, error) {
	in, ok := value.(map[string]any)
	if !ok {
		return nil, unexpected("an object", value)
	}
	address, _ := in[typeName].(string)
	if address == "" {
		if _, ok := in[typeName]; !ok && (len(in) == 0 || p.lenient) {
			return map[string]any{}, nil
		}
		return nil, fmt.Errorf("the field %s is missing", typeName)
	}
	message, err := typeOf(m, address)
	if err != nil {
		return nil, err
	}
	rest := make(map[string]any, len(in))
	for name := range in {
		if name != typeName {
			rest[name] = in[name]
		}
	}
	var fields map[string]any
	if message.form == nil {
		fields, err = p.fields(message, rest)
	} else {
		value, ok := rest["value"]
		if !ok && message.name == emptyMessage {
			value, ok = map[string]any{}, true
			rest["value"] = value
		}
		if !ok || len(rest) != 1 && !p.lenient {
			return nil, fmt.Errorf("%s needs the field value, and no other one", message.name)
		}
		fields, err = p.message(message, value)
	}
	if err != nil {
		return nil, err
	}
	data, err := m.types.codec.Marshal(fields, message.typ)
	if err != nil {
		return nil, err
	}
	return map[string]any{"typeUrl": address, "value": data}, nil
}
