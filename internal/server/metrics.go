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

package server

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// Metrics holds the metrics of requests.
	Metrics struct {
		requests *prometheus.CounterVec
		duration *prometheus.HistogramVec
		failures *prometheus.CounterVec
		reloads  *prometheus.CounterVec
		rollback *prometheus.CounterVec
		inFlight prometheus.Gauge
	}
)

// NewMetrics registers the metrics.
func NewMetrics(registerer prometheus.Registerer) (*Metrics, error) {
	out := new(Metrics)
	out.requests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kontrol_requests_total", Help: "Requests by route, method and status.",
	}, []string{"route", "method", "status"})
	out.duration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "kontrol_request_duration_seconds", Help: "Time until the response was sent.", Buckets: prometheus.DefBuckets,
	}, []string{"route"})
	out.failures = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kontrol_filter_failures_total", Help: "Failures of filters, also those that were handled.",
	}, []string{"route", "filter"})
	out.reloads = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kontrol_config_reloads_total", Help: "New versions of the configuration by result.",
	}, []string{"result"})
	out.rollback = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kontrol_rollbacks_total", Help: "Rollbacks of services by result.",
	}, []string{"route", "filter", "result"})
	out.inFlight = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "kontrol_requests_in_flight", Help: "Requests that are being handled.",
	})
	for _, collector := range []prometheus.Collector{out.requests, out.duration, out.failures, out.reloads, out.rollback, out.inFlight} {
		if err := registerer.Register(collector); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Reloaded counts a new version of the configuration.
func (m *Metrics) Reloaded(err error) {
	m.reloads.WithLabelValues(resultLabel(err)).Inc()
}

// resultLabel returns a result for metrics.
func resultLabel(err error) string {
	if err != nil {
		return "failure"
	}
	return "success"
}

// rolledBack records the result of a rollback. After a failure, somebody has to look
// at the service, so it is always logged.
func (s *Server) rolledBack(route string, filter string, result pipeline.RollbackResult, err error) {
	if s.options.metrics != nil {
		s.options.metrics.rollback.WithLabelValues(route, filter, string(result)).Inc()
	}
	switch result {
	case pipeline.ROLLBACK_SUCCESS:
		{
			s.options.logger.Info("rolled back", "route", route, "filter", filter)
		}
	case pipeline.ROLLBACK_RETRY:
		{
			s.options.logger.Warn("rollback failed and will be repeated", "route", route, "filter", filter, "error", err)
		}
	default:
		{
			s.options.logger.Error("rollback failed", "route", route, "filter", filter, "error", err)
		}
	}
}

// record writes the metrics and the log entry of a request.
func (s *Server) record(r *http.Request, w *recorder, entry *entry, duration time.Duration) {
	if m := s.options.metrics; m != nil {
		m.requests.WithLabelValues(entry.route, methodLabel(r.Method), strconv.Itoa(w.status)).Inc()
		m.duration.WithLabelValues(entry.route).Observe(duration.Seconds())
		for _, failure := range entry.failures {
			m.failures.WithLabelValues(entry.route, failure.Filter).Inc()
		}
	}
	if !s.options.access {
		return
	}
	level := slog.LevelInfo
	if w.status >= http.StatusInternalServerError {
		level = slog.LevelError
	}
	attributes := []slog.Attr{
		slog.String("method", r.Method),
		slog.String("path", r.URL.Path),
		slog.Int("status", w.status),
		slog.Float64("ms", float64(duration.Microseconds())/1000),
		slog.Int64("bytes", w.bytes),
		slog.String("client", entry.client),
		slog.String("route", entry.route),
	}
	if entry.id != "" {
		attributes = append(attributes, slog.String("requestId", entry.id))
	}
	if len(entry.failures) != 0 {
		failures := make([]string, len(entry.failures))
		for i, failure := range entry.failures {
			failures[i] = failure.Filter + ": " + failure.Err.Error()
		}
		attributes = append(attributes, slog.Any("failures", failures))
	} else if entry.err != nil {
		attributes = append(attributes, slog.String("error", entry.err.Error()))
	}
	s.options.logger.LogAttrs(context.Background(), level, "request", attributes...)
}

// methodLabel returns a method for metrics. Clients can invent methods, which would
// create any number of metrics.
func methodLabel(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions, http.MethodTrace, http.MethodConnect:
		{
			return method
		}
	default:
		{
			return "OTHER"
		}
	}
}
