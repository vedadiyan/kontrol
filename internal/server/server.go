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

// Package server receives requests, runs the flow of their route and sends the
// response.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vedadiyan/vapor"

	"github.com/vedadiyan/kontrol/internal/config"
	"github.com/vedadiyan/kontrol/internal/store"
)

type (
	// signal tells several goroutines that something has happened.
	signal struct {
		once sync.Once
		sent chan struct{}
	}

	// options holds the settings.
	options struct {
		logger  *slog.Logger
		access  bool
		metrics *Metrics
		journal store.Journal
		config  config.Listen
	}

	// Option configures a Server.
	Option func(*options)

	// Server is the port for requests. It implements vapor.Server, so that vapor.App
	// starts and stops it.
	Server struct {
		options options
		router  atomic.Pointer[router]
		slots   chan struct{}

		mut        sync.Mutex
		server     *http.Server
		address    net.Addr
		done       *signal
		err        error
		background sync.WaitGroup
		running    chan struct{}
		stop       context.CancelFunc
		ctx        context.Context
	}
)

// maxBackground is the number of background flows at the same time.
const maxBackground = 1000

// ErrNotSupported is returned by HandleFunc, because the routes come from the
// configuration.
var ErrNotSupported = errors.New("routes are set by the configuration")

// WithLogger sets the logger. The default is the one of the slog package.
func WithLogger(logger *slog.Logger) Option {
	return func(o *options) {
		o.logger = logger
	}
}

// WithAccessLog writes a log entry for every request.
func WithAccessLog() Option {
	return func(o *options) {
		o.access = true
	}
}

// WithMetrics records metrics of requests.
func WithMetrics(metrics *Metrics) Option {
	return func(o *options) {
		o.metrics = metrics
	}
}

// WithJournal stores rollbacks outside of this process, and continues the ones of pods
// that have ended.
func WithJournal(journal store.Journal) Option {
	return func(o *options) {
		o.journal = journal
	}
}

// WithListen sets the timeouts, limits and certificates of the port.
func WithListen(listen config.Listen) Option {
	return func(o *options) {
		o.config = listen
	}
}

// New returns a server. It needs routes, which Use sets, before it is started.
func New(opts ...Option) *Server {
	out := new(Server)
	out.options.logger = slog.Default()
	out.options.config = config.Default().Listen
	for _, opt := range opts {
		opt(&out.options)
	}
	if out.options.config.MaxRequests > 0 {
		out.slots = make(chan struct{}, out.options.config.MaxRequests)
	}
	out.running = make(chan struct{}, maxBackground)
	out.ctx, out.stop = context.WithCancel(context.Background())
	return out
}

// Use replaces the routes. Requests that are already running continue with the old
// ones.
func (s *Server) Use(cfg *config.Config, built *config.Built) error {
	next, err := newRouter(s, cfg, built)
	if err != nil {
		return err
	}
	if previous := s.router.Swap(next); previous != nil {
		go previous.close(s.ctx)
	}
	return nil
}

// Listen starts the server and returns.
func (s *Server) Listen(addr string) error {
	s.mut.Lock()
	defer s.mut.Unlock()
	if s.server != nil {
		return errors.New("server is already running")
	}
	server := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: s.options.config.ReadHeaderTimeout,
		IdleTimeout:       s.options.config.IdleTimeout,
		MaxHeaderBytes:    s.options.config.MaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(s.options.logger.Handler(), slog.LevelWarn),
		Protocols:         new(http.Protocols),
	}
	server.Protocols.SetHTTP1(true)
	server.Protocols.SetHTTP2(true)
	server.Protocols.SetUnencryptedHTTP2(true)
	if settings := s.options.config.TLS; settings != nil {
		certificates, err := newCertificates(settings, s.options.logger)
		if err != nil {
			return fmt.Errorf("tls: %w", err)
		}
		server.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}, GetConfigForClient: certificates.config}
	}

	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	s.server, s.address, s.done = server, listener.Addr(), newSignal()
	go s.serve(server, listener, s.done)
	if s.options.journal != nil {
		go s.recover()
	}
	return nil
}

// newSignal returns a signal that was not sent yet.
func newSignal() *signal {
	return &signal{sent: make(chan struct{})}
}

// send closes the channel. It can be called several times.
func (s *signal) send() {
	s.once.Do(func() { close(s.sent) })
}

// serve accepts connections until the server stops.
func (s *Server) serve(server *http.Server, listener net.Listener, done *signal) {
	var err error
	if server.TLSConfig != nil {
		err = server.ServeTLS(listener, "", "")
	} else {
		err = server.Serve(listener)
	}
	if !errors.Is(err, http.ErrServerClosed) {
		s.mut.Lock()
		s.err = err
		s.mut.Unlock()
		done.send()
	}
}

// Addr returns the address of the server, or nil if it was not started.
func (s *Server) Addr() net.Addr {
	s.mut.Lock()
	defer s.mut.Unlock()
	return s.address
}

// Shutdown stops the server with the default timeout of vapor.
func (s *Server) Shutdown() error {
	ctx, cancel := context.WithTimeout(context.Background(), vapor.DefaultShutdownTimeout)
	defer cancel()
	return s.ShutdownContext(ctx)
}

// ShutdownContext stops accepting requests, and waits for running ones and for flows
// in the background until ctx is done.
func (s *Server) ShutdownContext(ctx context.Context) error {
	s.mut.Lock()
	server, done := s.server, s.done
	s.mut.Unlock()
	if server == nil {
		return nil
	}
	select {
	case <-done.sent:
		{
			return nil
		}
	default:
	}

	err := server.Shutdown(ctx)
	finished := make(chan struct{})
	go func() {
		s.background.Wait()
		close(finished)
	}()
	select {
	case <-finished:
	case <-ctx.Done():
		{
			err = errors.Join(err, ctx.Err())
		}
	}
	// This ends what is still running, such as WebSocket connections.
	s.stop()
	if current := s.router.Load(); current != nil {
		current.built.Close()
	}
	if err != nil {
		err = errors.Join(err, server.Close())
	}
	done.send()
	return err
}

// Wait blocks until the server has stopped.
func (s *Server) Wait() error {
	s.mut.Lock()
	done := s.done
	s.mut.Unlock()
	if done == nil {
		return nil
	}
	<-done.sent
	s.mut.Lock()
	defer s.mut.Unlock()
	return s.err
}

// HandleFunc returns ErrNotSupported.
func (s *Server) HandleFunc(vapor.Pattern, func(vapor.Request) vapor.Response) error {
	return ErrNotSupported
}

// ServeHTTP handles a request with the current routes.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	current := s.acquire()
	if current == nil {
		http.Error(w, "not ready", http.StatusServiceUnavailable)
		return
	}
	defer current.users.Add(-1)
	out := newRecorder(w)
	start := time.Now()
	entry := &entry{route: "none", client: peerOf(r)}
	defer func() {
		if p := recover(); p != nil && p != http.ErrAbortHandler {
			entry.err = fmt.Errorf("panic: %v", p)
			s.options.logger.Error("request panicked", "route", entry.route, "panic", p, "stack", stack())
			if out.status == 0 {
				writeError(out, http.StatusInternalServerError, nil)
			} else {
				defer panic(http.ErrAbortHandler)
			}
		} else if p != nil {
			defer panic(p)
		}
		s.record(r, out, entry, time.Since(start))
	}()

	if s.slots != nil {
		select {
		case s.slots <- struct{}{}:
			{
				defer func() { <-s.slots }()
			}
		default:
			{
				entry.err = errors.New("too many requests at the same time")
				writeError(out, http.StatusServiceUnavailable, http.Header{"Retry-After": {"1"}})
				return
			}
		}
	}
	if s.options.metrics != nil {
		s.options.metrics.inFlight.Inc()
		defer s.options.metrics.inFlight.Dec()
	}
	current.serve(out, r, entry)
}

// acquire returns the current routes, whose connections are not closed until the
// request is done.
func (s *Server) acquire() *router {
	for {
		out := s.router.Load()
		if out == nil {
			return nil
		}
		out.users.Add(1)
		if out == s.router.Load() {
			return out
		}
		out.users.Add(-1)
	}
}

// run starts a flow in the background, which can use the connections of rt. Shutdown
// waits for it. It returns false if too many are running, because they would fill the
// memory if a service is too slow.
func (s *Server) run(rt *router, fn func(context.Context)) bool {
	select {
	case s.running <- struct{}{}:
	default:
		{
			return false
		}
	}
	s.background.Add(1)
	rt.users.Add(1)
	go func() {
		defer s.background.Done()
		defer rt.users.Add(-1)
		defer func() { <-s.running }()
		fn(s.ctx)
	}()
	return true
}

var _ vapor.Server = (*Server)(nil)
