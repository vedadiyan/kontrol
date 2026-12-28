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
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"sync"

	"github.com/vedadiyan/protolizer/codecs"
	"github.com/vedadiyan/protolizer/metadata"
	"github.com/vedadiyan/protolizer/pdk"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type (
	// kind is the name of the type of a value in a .proto file.
	kind string

	// Message converts messages of one type.
	Message struct {
		name string
		// typ describes the message for Protolizer.
		typ    *metadata.Type
		types  *types
		fields []*field
		// names leads from the name in JSON and the one in the .proto file to a field.
		names map[string]*field
		// form is the special form in JSON, or nil.
		form *form
	}

	// field is a field of a message.
	field struct {
		// name is the name in JSON.
		name string
		// key is the type of the keys of a map, or nil.
		key    *element
		value  *element
		isList bool
		// presence is set if a missing field is not the same as one that is zero.
		presence bool
		// oneof is the name of the group of which only one field can be set.
		oneof string
	}

	// element is a single value.
	element struct {
		kind kind
		// message is the type if the value is a message.
		message *Message
		// enum is the type if the value is an enum.
		enum *enum
	}

	// enum is the type of an enum.
	enum struct {
		name    string
		numbers map[string]int32
		names   map[int32]string
	}

	// types creates messages from the content of a .proto file and its imports.
	types struct {
		found    map[string]protoreflect.Descriptor
		messages map[string]*Message
		codec    *codecs.Typeless
		// mut is needed because Any can use a message that nothing has used before.
		mut sync.Mutex
	}
)

const (
	// boolKind is the type bool.
	boolKind kind = "bool"
	// enumKind is the type of enums.
	enumKind kind = "enum"
	// int32Kind is the type int32.
	int32Kind kind = "int32"
	// sint32Kind is the type sint32.
	sint32Kind kind = "sint32"
	// sfixed32Kind is the type sfixed32.
	sfixed32Kind kind = "sfixed32"
	// uint32Kind is the type uint32.
	uint32Kind kind = "uint32"
	// fixed32Kind is the type fixed32.
	fixed32Kind kind = "fixed32"
	// int64Kind is the type int64.
	int64Kind kind = "int64"
	// sint64Kind is the type sint64.
	sint64Kind kind = "sint64"
	// sfixed64Kind is the type sfixed64.
	sfixed64Kind kind = "sfixed64"
	// uint64Kind is the type uint64.
	uint64Kind kind = "uint64"
	// fixed64Kind is the type fixed64.
	fixed64Kind kind = "fixed64"
	// floatKind is the type float.
	floatKind kind = "float"
	// doubleKind is the type double.
	doubleKind kind = "double"
	// stringKind is the type string.
	stringKind kind = "string"
	// bytesKind is the type bytes.
	bytesKind kind = "bytes"
	// messageKind is the type of messages.
	messageKind kind = "message"
	// groupKind is an old form of messages.
	groupKind kind = "group"
)

// kinds are the kinds and the wire types with which Protolizer describes a value.
var kinds = map[kind]struct {
	kind     reflect.Kind
	wireType pdk.WireType
}{
	boolKind:     {reflect.Bool, pdk.WireTypeVarint},
	enumKind:     {reflect.Int32, pdk.WireTypeVarint},
	int32Kind:    {reflect.Int32, pdk.WireTypeVarint},
	sint32Kind:   {reflect.Int32, pdk.WireTypeZigzag},
	sfixed32Kind: {reflect.Int32, pdk.WireTypeI32},
	uint32Kind:   {reflect.Uint32, pdk.WireTypeVarint},
	fixed32Kind:  {reflect.Uint32, pdk.WireTypeI32},
	int64Kind:    {reflect.Int64, pdk.WireTypeVarint},
	sint64Kind:   {reflect.Int64, pdk.WireTypeZigzag},
	sfixed64Kind: {reflect.Int64, pdk.WireTypeI64},
	uint64Kind:   {reflect.Uint64, pdk.WireTypeVarint},
	fixed64Kind:  {reflect.Uint64, pdk.WireTypeI64},
	floatKind:    {reflect.Float32, pdk.WireTypeI32},
	doubleKind:   {reflect.Float64, pdk.WireTypeI64},
	stringKind:   {reflect.String, pdk.WireTypeLen},
	bytesKind:    {reflect.Slice, pdk.WireTypeLen},
	messageKind:  {reflect.Struct, pdk.WireTypeLen},
}

// newTypes returns the types of a file and its imports.
func newTypes(file protoreflect.FileDescriptor) *types {
	out := &types{found: make(map[string]protoreflect.Descriptor), messages: make(map[string]*Message), codec: codecs.NewTypeless()}
	out.addFile(file, make(map[string]bool))
	return out
}

// addFile adds everything in a file and its imports.
func (t *types) addFile(file protoreflect.FileDescriptor, visited map[string]bool) {
	if visited[file.Path()] {
		return
	}
	visited[file.Path()] = true
	t.addMessages(file.Messages())
	for i := range file.Services().Len() {
		t.found[string(file.Services().Get(i).FullName())] = file.Services().Get(i)
	}
	for i := range file.Imports().Len() {
		t.addFile(file.Imports().Get(i).FileDescriptor, visited)
	}
}

// addMessages adds messages and the ones inside them.
func (t *types) addMessages(messages protoreflect.MessageDescriptors) {
	for i := range messages.Len() {
		message := messages.Get(i)
		if message.IsMapEntry() {
			continue
		}
		t.found[string(message.FullName())] = message
		t.addMessages(message.Messages())
	}
}

// lookup returns the message with a name. The result is nil if it does not exist.
func (t *types) lookup(name string) (*Message, error) {
	descriptor, ok := t.found[name].(protoreflect.MessageDescriptor)
	if !ok {
		return nil, nil
	}
	t.mut.Lock()
	defer t.mut.Unlock()
	return t.message(descriptor)
}

// message returns a message, whose types are created when they are needed first.
func (t *types) message(descriptor protoreflect.MessageDescriptor) (*Message, error) {
	name := string(descriptor.FullName())
	if found, ok := t.messages[name]; ok {
		return found, nil
	}
	out := &Message{name: name, types: t, names: make(map[string]*field), typ: &metadata.Type{Name: name}, form: forms[name]}
	// A message can contain itself, so it has to be known before its fields.
	t.messages[name] = out
	for i := range descriptor.Fields().Len() {
		if err := out.addField(descriptor.Fields().Get(i)); err != nil {
			delete(t.messages, name)
			return nil, fmt.Errorf("%s: %w", descriptor.Fields().Get(i).FullName(), err)
		}
	}
	slices.SortFunc(out.typ.Fields, func(a *metadata.Field, b *metadata.Field) int {
		return cmp.Compare(a.Tags.Protobuf.FieldNum, b.Tags.Protobuf.FieldNum)
	})
	t.codec.Register(out.typ)
	return out, nil
}

// addField adds a field and its description.
func (m *Message) addField(descriptor protoreflect.FieldDescriptor) error {
	out := &field{name: descriptor.JSONName(), isList: descriptor.IsList(), presence: descriptor.HasPresence()}
	if group := descriptor.ContainingOneof(); group != nil && !group.IsSynthetic() {
		out.oneof = string(group.Name())
	}
	value := descriptor
	tags := &metadata.Tags{Protobuf: &metadata.ProtobufInfo{FieldNum: int(descriptor.Number())}}
	described := &metadata.Field{Name: out.name, IsPointer: out.presence, Tags: tags}
	if descriptor.IsMap() {
		var err error
		if out.key, err = m.types.element(descriptor.MapKey()); err != nil {
			return err
		}
		key := kinds[out.key.kind]
		described.Key, tags.MapKey = key.kind, key.wireType
		value = descriptor.MapValue()
	}
	var err error
	if out.value, err = m.types.element(value); err != nil {
		return err
	}

	found := kinds[out.value.kind]
	switch {
	case out.key != nil:
		{
			described.Kind, described.Index, tags.MapValue = reflect.Map, found.kind, found.wireType
			tags.Protobuf.WireType = pdk.WireTypeLen
		}
	case out.isList:
		{
			described.Kind, described.Index, tags.Protobuf.WireType = reflect.Slice, found.kind, found.wireType
		}
	default:
		{
			described.Kind, tags.Protobuf.WireType = found.kind, found.wireType
			if found.kind == reflect.Slice {
				described.Index = reflect.Uint8
			}
		}
	}
	if out.value.message != nil {
		described.TypeName, described.IndexType = out.value.message.name, out.value.message.name
	}
	m.typ.Fields = append(m.typ.Fields, described)
	m.fields = append(m.fields, out)
	m.names[out.name] = out
	if _, ok := m.names[string(descriptor.Name())]; !ok {
		m.names[string(descriptor.Name())] = out
	}
	return nil
}

// element returns the type of a single value.
func (t *types) element(descriptor protoreflect.FieldDescriptor) (*element, error) {
	out := &element{kind: kind(descriptor.Kind().String())}
	switch out.kind {
	case groupKind:
		{
			return nil, fmt.Errorf("groups are not supported")
		}
	case messageKind:
		{
			var err error
			out.message, err = t.message(descriptor.Message())
			return out, err
		}
	case enumKind:
		{
			values := descriptor.Enum().Values()
			out.enum = &enum{name: string(descriptor.Enum().FullName()), numbers: make(map[string]int32), names: make(map[int32]string)}
			for i := range values.Len() {
				name, number := string(values.Get(i).Name()), int32(values.Get(i).Number())
				out.enum.numbers[name] = number
				if _, ok := out.enum.names[number]; !ok {
					out.enum.names[number] = name
				}
			}
		}
	}
	return out, nil
}
