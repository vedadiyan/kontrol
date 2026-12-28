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

package config

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/vedadiyan/kontrol/internal/filters/cache"
	"github.com/vedadiyan/kontrol/internal/filters/condition"
	"github.com/vedadiyan/kontrol/internal/filters/fail"
	"github.com/vedadiyan/kontrol/internal/filters/nats"
	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/protobuf"
	"github.com/vedadiyan/kontrol/internal/rule"
	"github.com/vedadiyan/kontrol/internal/store"
)

type (
	// Built is a configuration that is ready for requests.
	Built struct {
		// Routes lists the routes with their filters.
		Routes []BuiltRoute
		// Rollbacks holds all rollbacks by their key.
		Rollbacks map[string]*pipeline.Rollback

		nats    map[string]*nats.Conn
		types   *protobuf.Registry
		closers []func()
	}

	// BuiltRoute is a route with its filters.
	BuiltRoute struct {
		// Name is the name in logs and metrics.
		Name string
		// Patterns lists the patterns.
		Patterns []string
		// Message is the protobuf type of the body of requests, or nil.
		Message pipeline.Message
		// Filter is the first filter of the flow.
		Filter pipeline.Filter
		// KeepBody is set if the body of a request can be sent more than once.
		KeepBody bool
	}

	// Resources holds what stays the same when the configuration is read again.
	Resources struct {
		// Cache stores responses.
		Cache cache.Cache
		// Store is the storage that pods share. It is nil if the configuration is only
		// checked.
		Store store.Store
		// Logger is used by filters.
		Logger *slog.Logger
		// Transport replaces the connections to services, for tests. It can be nil.
		Transport http.RoundTripper
	}

	// builder builds the flow of one route.
	builder struct {
		config    *Config
		resources *Resources
		built     *Built
		// route is the name of the route.
		route string
		// flows lists the flows that are being expanded, to find loops.
		flows []string
		// bodies is the number of filters that send the body.
		bodies int
		// retries is the number of retry filters.
		retries int
		// refs collects what expressions use.
		refs rule.Refs
		// names lists the filters that call a service.
		names []string
		// variables lists the variables that filters set.
		variables []string
		// inRollback is set while the flow of a rollback is built.
		inRollback bool
	}

	// chainer is a filter that can be followed by another one.
	chainer interface {
		// OnNext sets the filter for success.
		OnNext(pipeline.Filter) pipeline.Filter
	}

	// failer is a filter that can fail.
	failer interface {
		// OnFail sets the filter for failure.
		OnFail(pipeline.Filter) pipeline.Filter
	}
)

// ParseLevel returns the level for a name.
func ParseLevel(name string) (slog.Level, error) {
	var out slog.Level
	if err := out.UnmarshalText([]byte(name)); err != nil {
		return 0, fmt.Errorf("unknown level %q, use debug, info, warn or error", name)
	}
	return out, nil
}

// Build creates the filters of all routes. It returns all mistakes that it finds.
func (c *Config) Build(resources *Resources) (*Built, error) {
	out := &Built{nats: make(map[string]*nats.Conn), Rollbacks: make(map[string]*pipeline.Rollback), types: protobuf.NewRegistry()}
	defer func() { c.files = out.types.Paths() }()
	var errs []error
	for _, path := range c.Proto {
		if err := out.types.Load(path); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	names := make(map[string]bool)
	for i, route := range c.Routes {
		built, err := c.buildRoute(out, resources, route)
		if err == nil {
			err = register(mux, built.Patterns)
		}
		if err == nil && names[built.Name] {
			err = fmt.Errorf("name %q is used twice", built.Name)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("routes[%d]: %w", i, err))
			continue
		}
		names[built.Name] = true
		out.Routes = append(out.Routes, *built)
	}
	if err := errors.Join(errs...); err != nil {
		out.Close()
		return nil, err
	}
	return out, nil
}

// Close releases connections that are not in use any more.
func (b *Built) Close() {
	for _, fn := range b.closers {
		fn()
	}
}

// register checks patterns with the router of the standard library, which panics for
// invalid ones and for conflicts.
func register(mux *http.ServeMux, patterns []string) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("match: %v", p)
		}
	}()
	for _, pattern := range patterns {
		mux.Handle(pattern, http.NotFoundHandler())
	}
	return nil
}

// buildRoute creates the filters of a route.
func (c *Config) buildRoute(built *Built, resources *Resources, route Route) (*BuiltRoute, error) {
	if len(route.Match) == 0 {
		return nil, errors.New("match is missing")
	}
	name := route.Name
	if name == "" {
		name = route.Match[0]
	}
	flow := route.Flow
	if len(flow) != 0 && !route.SkipMiddleware {
		flow = slices.Concat(c.Middleware, flow)
	}
	b := &builder{config: c, resources: resources, built: built, route: name}
	filter, err := b.flow(flow, false)
	if err != nil {
		return nil, err
	}
	if err := b.checkRefs(); err != nil {
		return nil, err
	}
	if !c.responds(route.Flow) {
		return nil, errors.New("flow never creates a response for the client, add a proxy, inject or cache filter")
	}
	out := new(BuiltRoute)
	if out.Message, err = b.message("request", route.Request); err != nil {
		return nil, err
	}
	out.Name = name
	out.Patterns = route.Match
	out.Filter = filter
	out.KeepBody = b.retries > 0 || b.bodies > 1 || b.refs.RequestBody
	return out, nil
}

// checkRefs returns an error if an expression uses an answer or a variable that no
// filter of the route provides.
func (b *builder) checkRefs() error {
	for _, name := range b.refs.Services {
		if !slices.Contains(b.names, name) {
			return fmt.Errorf("service('%s') does not belong to a filter with this id that calls a service", name)
		}
	}
	for _, name := range b.refs.Vars {
		if !slices.Contains(b.variables, name) {
			return fmt.Errorf("no filter sets vars.%s", name)
		}
	}
	return nil
}

// responds returns whether a flow can create a response for the client. The answer of
// a service that is not forwarded is only meant for the filters after it.
func (c *Config) responds(flow Flow) bool {
	for _, step := range flow {
		switch step.Type {
		case "proxy", "inject":
			{
				return true
			}
		case "cache", "nats", "websocket", "grpc":
			{
				var settings struct {
					Forward bool   `yaml:"forward"`
					Action  string `yaml:"action"`
				}
				if step.fields.Decode(&settings) == nil && (settings.Forward || settings.Action == "get") {
					return true
				}
			}
		case "flow":
			{
				var settings flowSettings
				if decode(step.fields, &settings) == nil && c.responds(c.Flows[settings.Use]) {
					return true
				}
			}
		}
	}
	return false
}

// flow creates the filters of a list and connects them. It returns the first one. If
// failed is set, the flow handles a failure, and the request is still refused if
// nothing in it creates a response.
func (b *builder) flow(flow Flow, failed bool) (pipeline.Filter, error) {
	if len(flow) == 0 {
		return nil, errors.New("flow is empty")
	}
	var next pipeline.Filter
	if last := b.last(flow); failed && (last.When != "" || last.Type != "term" && last.Type != "retry" && last.Type != "fail") {
		next = fail.NewUnanswered()
	}
	return b.connect(flow, next, failed)
}

// last returns the last step of a flow, also if it belongs to another flow.
func (b *builder) last(flow Flow) Step {
	out := flow[len(flow)-1]
	for range len(b.config.Flows) {
		var settings flowSettings
		if out.Type != "flow" || out.When != "" || decode(out.fields, &settings) != nil || len(b.config.Flows[settings.Use]) == 0 {
			break
		}
		flow = b.config.Flows[settings.Use]
		out = flow[len(flow)-1]
	}
	return out
}

// connect creates the filters of a list, so that the last one is followed by next. It
// returns the first one.
func (b *builder) connect(flow Flow, next pipeline.Filter, failed bool) (pipeline.Filter, error) {
	for i := len(flow) - 1; i >= 0; i-- {
		step := flow[i]
		head, err := b.head(step, next, failed)
		if err != nil {
			return nil, step.wrap(err)
		}
		if step.When != "" {
			when, err := b.rule("when", step.When)
			if err != nil {
				return nil, step.wrap(err)
			}
			head = condition.New(step.Id, when, head, next)
		}
		next = head
	}
	return next, nil
}

// head creates the filter of a step, or the filters of the flow that it refers to, and
// connects them to next.
func (b *builder) head(step Step, next pipeline.Filter, failed bool) (pipeline.Filter, error) {
	if step.Type == "flow" {
		return b.reference(step, next, failed)
	}
	filter, err := b.step(step, failed)
	if err != nil || next == nil {
		return filter, err
	}
	chainer, ok := filter.(chainer)
	switch {
	case ok:
		{
			chainer.OnNext(next)
		}
	case step.When == "":
		{
			return nil, errors.New("nothing can follow this filter")
		}
	}
	return filter, nil
}

// reference creates the filters of the flow that a step refers to.
func (b *builder) reference(step Step, next pipeline.Filter, failed bool) (pipeline.Filter, error) {
	var settings flowSettings
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	if step.OnFail != nil {
		return nil, errors.New("this filter cannot have onFail, add it to the filters of the flow")
	}
	flow, ok := b.config.Flows[settings.Use]
	if !ok {
		return nil, fmt.Errorf("unknown flow %q", settings.Use)
	}
	if len(flow) == 0 {
		return nil, fmt.Errorf("flow %q is empty", settings.Use)
	}
	if slices.Contains(b.flows, settings.Use) {
		return nil, fmt.Errorf("flow %q uses itself: %s", settings.Use, strings.Join(append(b.flows, settings.Use), " -> "))
	}
	b.flows = append(b.flows, settings.Use)
	defer func() { b.flows = b.flows[:len(b.flows)-1] }()
	return b.connect(flow, next, failed)
}

// step creates a filter and the flow for its failure.
func (b *builder) step(step Step, failed bool) (pipeline.Filter, error) {
	create, ok := filters[step.Type]
	if !ok {
		return nil, fmt.Errorf("unknown type, use one of %s", strings.Join(filterTypes(), ", "))
	}
	if (step.Type == "retry" || step.Type == "fail") && !failed {
		return nil, errors.New("this filter can only be used in onFail")
	}
	switch step.Type {
	case "proxy", "http", "nats", "websocket", "grpc":
		{
			b.names = append(b.names, step.Id)
		}
	}
	filter, err := create(b, step)
	if err != nil {
		return nil, err
	}
	if step.OnFail == nil {
		return filter, nil
	}
	target, ok := filter.(failer)
	if !ok {
		return nil, errors.New("this filter cannot fail, so it cannot have onFail")
	}
	onFail, err := b.flow(step.OnFail, true)
	if err != nil {
		return nil, fmt.Errorf("onFail: %w", err)
	}
	target.OnFail(onFail)
	return filter, nil
}

// wrap adds the place of the filter to an error.
func (s *Step) wrap(err error) error {
	return fmt.Errorf("line %d, %s: %w", s.line, s.Type, err)
}

// rule checks an expression.
func (b *builder) rule(name string, text string) (*rule.Rule, error) {
	out, err := rule.Compile(text)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	b.refs.Add(out.Refs())
	return out, nil
}

// template checks a text with expressions.
func (b *builder) template(name string, text string) (*rule.Template, error) {
	out, err := rule.CompileTemplate(text)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	b.refs.Add(out.Refs())
	return out, nil
}

// templates checks several texts with expressions.
func (b *builder) templates(name string, texts map[string]string) (map[string]*rule.Template, error) {
	out := make(map[string]*rule.Template, len(texts))
	for key, text := range texts {
		template, err := b.template(name+"."+key, text)
		if err != nil {
			return nil, err
		}
		out[key] = template
	}
	return out, nil
}

// value checks a structure with expressions.
func (b *builder) value(name string, source any) (*rule.Value, error) {
	out, err := rule.CompileValue(source)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	b.refs.Add(out.Refs())
	return out, nil
}

// vars checks several structures with expressions, whose names become variables.
func (b *builder) vars(name string, sources map[string]any) (map[string]*rule.Value, error) {
	out, err := b.values(name, sources)
	b.variables = slices.AppendSeq(b.variables, maps.Keys(out))
	return out, err
}

// values checks several structures with expressions.
func (b *builder) values(name string, sources map[string]any) (map[string]*rule.Value, error) {
	out := make(map[string]*rule.Value, len(sources))
	for key, source := range sources {
		value, err := b.value(name+"."+key, source)
		if err != nil {
			return nil, err
		}
		out[key] = value
	}
	return out, nil
}

// message returns a protobuf type, or nil if the name is empty.
func (b *builder) message(field string, name string) (pipeline.Message, error) {
	if name == "" {
		return nil, nil
	}
	return b.typed(field, name, nil)
}

// typed returns the protobuf type of a body that is written in the configuration. It
// returns an error if the body does not fit.
func (b *builder) typed(field string, name string, body any) (pipeline.Message, error) {
	if name == "" {
		return nil, nil
	}
	out, err := b.built.types.Message(name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", field, err)
	}
	if err := out.Check(body, rule.EachValue); err != nil {
		return nil, fmt.Errorf("body: %w", err)
	}
	return out, nil
}
