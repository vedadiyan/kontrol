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

// Package log contains the filter that writes a log entry.
package log

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/rule"
)

type (
	// options holds the settings.
	options struct {
		level  slog.Level
		logger *slog.Logger
	}

	// Option configures a LogFilter.
	Option func(*options)

	// LogFilter writes a log entry. It never fails.
	LogFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		message *rule.Template
		options options
	}
)

// WithLevel sets the level of the entry. The default is info.
func WithLevel(level slog.Level) Option {
	return func(o *options) {
		o.level = level
	}
}

// WithLogger sets the logger. The default is the one of the slog package.
func WithLogger(logger *slog.Logger) Option {
	return func(o *options) {
		o.logger = logger
	}
}

// New returns a filter that logs a message.
func New(id string, message *rule.Template, opts ...Option) *LogFilter {
	filter := new(LogFilter)
	filter.FilterId = id
	filter.message = message
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter
	filter.options.logger = slog.Default()

	for _, opt := range opts {
		opt(&filter.options)
	}

	return filter
}

// do writes the entry.
func (f *LogFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	if f.options.logger.Enabled(ctx, f.options.level) {
		attributes := []any{"filter", f.Id(), "route", pipeline.StateFrom(ctx).Route}
		message, err := f.message.Execute(ctx, responseNode, request)
		if err != nil {
			f.options.logger.ErrorContext(ctx, "log message failed", append(attributes, "error", err)...)
		} else {
			f.options.logger.Log(ctx, f.options.level, message, attributes...)
		}
	}
	return f.HandleNext(ctx, responseNode, request)
}
