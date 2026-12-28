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
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"strings"
	"unicode/utf8"

	"github.com/vedadiyan/exql/lang"
)

const (
	// ContentType is the type of a protobuf body. It is the one that vRPC uses.
	ContentType = "application/protobuf"
	// GRPCContentType is the type of a body of gRPC.
	GRPCContentType = "application/grpc"

	// maxExact is the largest number up to which all integers can be stored in a number
	// of ExQL.
	maxExact = 1 << 53
	// frameBytes is the size of the header in front of a message of gRPC.
	frameBytes = 5
)

// Name returns the full name of the message, such as orders.v1.Order.
func (m *Message) Name() string {
	return m.name
}

// Decode returns the fields of a body, which can also be JSON. The names are the ones
// that protobuf uses in JSON. Fields without a value have their default, but messages
// and optional fields that are not set are missing.
func (m *Message) Decode(contentType string, data []byte) (lang.Value, error) {
	var fields map[string]any
	var err error
	switch {
	case IsJSON(contentType):
		{
			fields, err = m.parse(data, true)
		}
	case IsGRPC(contentType):
		{
			if data, err = Unframe(data); err != nil {
				return nil, err
			}
			fields, err = m.unmarshal(data)
		}
	default:
		{
			fields, err = m.unmarshal(data)
		}
	}
	var out lang.Value
	if err == nil {
		out, err = new(reader).message(m, fields)
	}
	if err != nil {
		return nil, m.wrap(err)
	}
	return out, nil
}

// Encode converts JSON to protobuf. Unknown fields are errors, unless lenient is set.
func (m *Message) Encode(data []byte, lenient bool) ([]byte, error) {
	if len(data) == 0 {
		return nil, nil
	}
	fields, err := m.parse(data, lenient)
	if err != nil {
		return nil, m.wrap(err)
	}
	out, err := m.types.codec.Marshal(fields, m.typ)
	if err != nil {
		return nil, m.wrap(err)
	}
	return out, nil
}

// ToJSON converts protobuf to JSON.
func (m *Message) ToJSON(data []byte) ([]byte, error) {
	fields, err := m.unmarshal(data)
	if err != nil {
		return nil, m.wrap(err)
	}
	value, err := (&reader{isJSON: true}).message(m, fields)
	if err != nil {
		return nil, m.wrap(err)
	}
	out := new(bytes.Buffer)
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, m.wrap(err)
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

// wrap adds the name of the message to an error.
func (m *Message) wrap(err error) error {
	return fmt.Errorf("body is not a %s: %w", m.name, err)
}

// unmarshal returns the fields that are in data.
func (m *Message) unmarshal(data []byte) (map[string]any, error) {
	out, err := m.types.codec.Unmarshal(data, m.typ)
	if err != nil {
		return nil, err
	}
	return out.(map[string]any), nil
}

// parse returns the fields that are in JSON, with the values that Protolizer needs.
func (m *Message) parse(data []byte, lenient bool) (map[string]any, error) {
	if !utf8.Valid(data) {
		return nil, errText
	}
	value, err := unmarshalJSON(data)
	if err != nil {
		return nil, err
	}
	return (&parser{lenient: lenient}).message(m, value)
}

// DecodeJSON returns JSON as values for rules.
func DecodeJSON(data []byte) (lang.Value, error) {
	out, err := unmarshalJSON(data)
	if err != nil {
		return nil, fmt.Errorf("body is not JSON: %w", err)
	}
	return fromJSON(out)
}

// unmarshalJSON returns a JSON value whose numbers are texts, so that they stay exact.
func unmarshalJSON(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var out any
	if err := decoder.Decode(&out); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("there is more than one JSON value")
	}
	return out, nil
}

// fromJSON returns a value of encoding/json for rules.
func fromJSON(value any) (lang.Value, error) {
	switch value := value.(type) {
	case string:
		{
			return lang.StringValue(value), nil
		}
	case bool:
		{
			return lang.BoolValue(value), nil
		}
	case json.Number:
		{
			return number(value)
		}
	case []any:
		{
			out := make(lang.ListValue, len(value))
			for i := range value {
				item, err := fromJSON(value[i])
				if err != nil {
					return nil, err
				}
				out[i] = item
			}
			return out, nil
		}
	case map[string]any:
		{
			out := make(lang.MapValue, len(value))
			for name := range value {
				item, err := fromJSON(value[name])
				if err != nil {
					return nil, err
				}
				out[name] = item
			}
			return out, nil
		}
	default:
		{
			return nil, nil
		}
	}
}

// number returns a number for rules. An integer that would be rounded becomes a text,
// because a wrong ID is worse than an ID of another type.
func number(value json.Number) (lang.Value, error) {
	if exact, err := value.Int64(); err == nil {
		if exact > maxExact || exact < -maxExact {
			return lang.StringValue(value), nil
		}
		return lang.NumberValue(exact), nil
	}
	if !strings.ContainsAny(string(value), ".eE") {
		return lang.StringValue(value), nil
	}
	out, err := value.Float64()
	return lang.NumberValue(out), err
}

// IsJSON returns whether a content type is the one of JSON.
func IsJSON(contentType string) bool {
	kind, _, err := mime.ParseMediaType(contentType)
	return err == nil && (kind == "application/json" || strings.HasSuffix(kind, "+json"))
}

// IsProtobuf returns whether a content type is one of protobuf.
func IsProtobuf(contentType string) bool {
	kind, _, err := mime.ParseMediaType(contentType)
	return err == nil && (kind == ContentType || kind == "application/x-protobuf" || kind == "application/vnd.google.protobuf") || IsGRPC(contentType)
}

// IsGRPC returns whether a content type is the one of gRPC.
func IsGRPC(contentType string) bool {
	kind, _, err := mime.ParseMediaType(contentType)
	return err == nil && (kind == GRPCContentType || kind == GRPCContentType+"+proto")
}

// Frame puts the header of gRPC in front of a message.
func Frame(data []byte) []byte {
	out := make([]byte, frameBytes, frameBytes+len(data))
	binary.BigEndian.PutUint32(out[1:], uint32(len(data)))
	return append(out, data...)
}

// Unframe removes the header of gRPC from a body with a single message.
func Unframe(data []byte) ([]byte, error) {
	switch {
	case len(data) < frameBytes:
		{
			return nil, errors.New("gRPC body has no message")
		}
	case data[0] != 0:
		{
			return nil, errors.New("gRPC message is compressed")
		}
	case uint64(binary.BigEndian.Uint32(data[1:])) != uint64(len(data)-frameBytes):
		{
			return nil, errors.New("gRPC body is not a single message")
		}
	default:
		{
			return data[frameBytes:], nil
		}
	}
}
