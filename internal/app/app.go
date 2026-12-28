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

// Package app connects the configuration, the server and the admin port, and reads the
// configuration again after it was changed.
package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/vedadiyan/vapor"
	_http "github.com/vedadiyan/vapor/http"
	"github.com/vedadiyan/vapor/metrics"

	"github.com/vedadiyan/kontrol/internal/config"
	"github.com/vedadiyan/kontrol/internal/filters/cache"
	"github.com/vedadiyan/kontrol/internal/server"
)

type (
	// watcher reads the configuration again after it was changed.
	watcher struct {
		path      string
		current   *config.Config
		files     []string
		version   [sha256.Size]byte
		resources *config.Resources
		server    *server.Server
		metrics   *server.Metrics
		logger    *slog.Logger
	}
)

// Run starts Kontrol and blocks until it is stopped by a signal, by ctx or by an
// error.
func Run(ctx context.Context, path string, cfg *config.Config, output io.Writer) error {
	logger, err := newLogger(cfg.Log, output)
	if err != nil {
		return err
	}
	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	recorded, err := server.NewMetrics(registry)
	if err != nil {
		return err
	}

	storage, err := cfg.OpenStore()
	if err != nil {
		return err
	}
	if storage != nil {
		defer storage.Close()
	}
	resources := &config.Resources{Cache: cache.NewMemory(cfg.CacheBytes), Store: storage, Logger: logger}
	built, err := cfg.Build(resources)
	if err != nil {
		return err
	}
	opts := []server.Option{server.WithLogger(logger), server.WithMetrics(recorded), server.WithListen(cfg.Listen)}
	if cfg.Log.Access {
		opts = append(opts, server.WithAccessLog())
	}
	if cfg.Store.IsShared() {
		opts = append(opts, server.WithJournal(storage.Journal()))
	}
	proxy := server.New(opts...)
	if err := proxy.Use(cfg, built); err != nil {
		return err
	}

	admin := _http.New()
	if err := admin.HandleFunc("GET /metrics", metrics.Handler(registry)); err != nil {
		return err
	}
	application := vapor.NewApp(
		vapor.WithHealthServer(admin, cfg.Admin.Address),
		vapor.WithShutdownDelay(cfg.Shutdown.Delay),
		vapor.WithShutdownTimeout(cfg.Shutdown.Timeout),
	)
	application.Add(proxy, cfg.Listen.Address)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if cfg.Reload > 0 {
		w := &watcher{path: path, current: cfg, resources: resources, server: proxy, metrics: recorded, logger: logger, files: cfg.Files()}
		w.version, _ = w.read()
		go w.run(ctx, cfg.Reload)
	}
	logger.Info("kontrol is starting", "listen", cfg.Listen.Address, "admin", cfg.Admin.Address, "routes", len(built.Routes))
	return application.Run(ctx)
}

// newLogger returns the logger for a configuration.
func newLogger(settings config.Log, output io.Writer) (*slog.Logger, error) {
	level, err := config.ParseLevel(settings.Level)
	if err != nil {
		return nil, err
	}
	options := &slog.HandlerOptions{Level: level}
	if settings.Format == "text" {
		return slog.New(slog.NewTextHandler(output, options)), nil
	}
	return slog.New(slog.NewJSONHandler(output, options)), nil
}

// run looks for a new version until ctx is done. It does not use notifications of
// the file system, because Kubernetes replaces a ConfigMap through links.
func (w *watcher) run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			{
				w.check()
			}
		case <-ctx.Done():
			{
				return
			}
		}
	}
}

// read returns the hash of the file and of the .proto files that it uses.
func (w *watcher) read() ([sha256.Size]byte, error) {
	data, err := os.ReadFile(w.path)
	hash := sha256.New()
	hash.Write(data)
	for _, path := range w.files {
		// A file that is missing now can exist later.
		content, _ := os.ReadFile(path)
		fmt.Fprintf(hash, "%s %d ", path, len(content))
		hash.Write(content)
	}
	return [sha256.Size]byte(hash.Sum(nil)), err
}

// check uses the file if it has changed. If it is invalid, the old configuration
// stays in use.
func (w *watcher) check() {
	version, err := w.read()
	if err != nil || version == w.version {
		return
	}
	err = w.reload()
	// The new file can use other .proto files.
	w.version, _ = w.read()
	w.metrics.Reloaded(err)
	if err != nil {
		w.logger.Error("new configuration is invalid, the old one stays in use", "error", err)
		return
	}
	w.logger.Info("new configuration is in use", "routes", len(w.current.Routes))
}

// reload reads the file and replaces the routes. A new file must never stop a proxy
// that works, so a panic is an error too.
func (w *watcher) reload() (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	next, err := config.Load(w.path)
	if err != nil {
		return err
	}
	built, err := next.Build(w.resources)
	w.files = next.Files()
	if err != nil {
		return err
	}
	if err := w.server.Use(next, built); err != nil {
		built.Close()
		return err
	}
	if !next.SameProcess(w.current) {
		w.logger.Warn("changes to listen, admin, log, cacheBytes, store, rollback.lease, shutdown and reload need a restart")
	}
	w.current = next
	return nil
}
