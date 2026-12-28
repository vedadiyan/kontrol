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

// Package protobuf reads .proto files and converts messages, without generated code.
// Files are read like protov does it, so both accept the same ones.
package protobuf

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/bufbuild/protocompile"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Registry holds the messages and services of .proto files.
type Registry struct {
	files map[string]*types
	order []*types
	paths []string
}

// rootFile is the name of an empty file in the directory that imports are relative to.
const rootFile = ".root"

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{files: make(map[string]*types)}
}

// Paths returns all files that were read, or that could not be read.
func (r *Registry) Paths() []string {
	return r.paths
}

// IsEmpty returns whether no file was loaded.
func (r *Registry) IsEmpty() bool {
	return len(r.order) == 0
}

// Load reads a .proto file and its imports. Imports are relative to the directory of
// the file, or to the closest directory above it that contains a file named .root.
func (r *Registry) Load(path string) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if r.files[path] != nil {
		return nil
	}
	root := findRoot(filepath.Dir(path))
	name, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	// The name is the one that other files would use in an import.
	name = filepath.ToSlash(name)
	compiler := protocompile.Compiler{Resolver: protocompile.WithStandardImports(&protocompile.SourceResolver{
		Accessor: func(name string) (io.ReadCloser, error) {
			source := filepath.Join(root, filepath.FromSlash(name))
			r.paths = append(r.paths, source)
			return os.Open(source)
		},
	}), MaxParallelism: 1}
	compiled, err := compiler.Compile(context.Background(), name)
	if err != nil {
		return fmt.Errorf("proto %s: %w", path, err)
	}
	out := newTypes(compiled[0])
	r.files[path] = out
	r.order = append(r.order, out)
	return nil
}

// findRoot returns the closest directory with a file named .root, starting with dir.
// If there is none, it returns dir.
func findRoot(dir string) string {
	for current := dir; ; {
		if _, err := os.Stat(filepath.Join(current, rootFile)); err == nil {
			return current
		}
		parent := filepath.Dir(current)
		if parent == current {
			return dir
		}
		current = parent
	}
}

// find returns something in the files. If several files have the same name, the first
// one is used.
func (r *Registry) find(name string) (protoreflect.Descriptor, *types, error) {
	if r.IsEmpty() {
		return nil, nil, fmt.Errorf("%q cannot be used without a .proto file, add it to proto", name)
	}
	for _, item := range r.order {
		if found, ok := item.found[name]; ok {
			return found, item, nil
		}
	}
	return nil, nil, fmt.Errorf("no .proto file contains %q", name)
}

// Message returns the message with a name such as orders.v1.Order.
func (r *Registry) Message(name string) (*Message, error) {
	_, item, err := r.find(name)
	if err != nil {
		return nil, err
	}
	out, err := item.lookup(name)
	if err == nil && out == nil {
		err = fmt.Errorf("%q is not a message", name)
	}
	return out, err
}

// Method returns the messages for the request and the response of a method.
func (r *Registry) Method(service string, name string) (*Message, *Message, error) {
	found, item, err := r.find(service)
	if err != nil {
		return nil, nil, err
	}
	descriptor, ok := found.(protoreflect.ServiceDescriptor)
	if !ok {
		return nil, nil, fmt.Errorf("%q is not a service", service)
	}
	method := descriptor.Methods().ByName(protoreflect.Name(name))
	if method == nil {
		return nil, nil, fmt.Errorf("service %s has no method %s", service, name)
	}
	if method.IsStreamingClient() || method.IsStreamingServer() {
		return nil, nil, fmt.Errorf("method %s of %s uses streams, which only a proxy filter can forward", name, service)
	}
	in, err := item.lookup(string(method.Input().FullName()))
	if err != nil {
		return nil, nil, err
	}
	out, err := item.lookup(string(method.Output().FullName()))
	return in, out, err
}
