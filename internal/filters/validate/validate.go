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

// Package validate provides a filter that checks bodies with a JSON schema.
package validate

import (
	"bytes"
	"context"
	"fmt"
	"net/http"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// noLoader refuses to load other schemas.
	noLoader struct{}

	// ValidateFilter fails with status 400 if the body of a request is not JSON that
	// follows a schema.
	ValidateFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		pipeline.FailerWrapper
		schema *jsonschema.Schema
	}
)

// New returns a filter for a schema, which is given as decoded JSON.
func New(id string, schema any) (*ValidateFilter, error) {
	compiler := jsonschema.NewCompiler()
	// A schema cannot load others from files or the network.
	compiler.UseLoader(noLoader{})
	if err := compiler.AddResource("schema.json", schema); err != nil {
		return nil, err
	}
	compiled, err := compiler.Compile("schema.json")
	if err != nil {
		return nil, err
	}
	filter := new(ValidateFilter)
	filter.FilterId = id
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter
	filter.FailerWrapper.Filter = filter
	filter.schema = compiled
	return filter, nil
}

// Load returns an error for every address.
func (noLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("%s: other schemas are not supported", url)
}

// do checks the body.
func (f *ValidateFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	if err := f.check(ctx, request); err != nil {
		return f.HandleError(ctx, responseNode, request, err)
	}
	return f.HandleNext(ctx, responseNode, request)
}

// check returns an error if the body does not follow the schema.
func (f *ValidateFilter) check(ctx context.Context, request *http.Request) error {
	if err := pipeline.CheckEncoding(request.Header); err != nil {
		return err
	}
	data, err := pipeline.StateFrom(ctx).Body.Buffer()
	if err != nil {
		return err
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err == nil {
		err = f.schema.Validate(value)
	}
	if err != nil {
		return pipeline.NewStatusError(http.StatusBadRequest, "body: %w", err)
	}
	return nil
}
