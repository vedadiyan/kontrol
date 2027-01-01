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
	"errors"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"github.com/vedadiyan/exql/lang"

	"github.com/vedadiyan/kontrol/internal/config"
	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// router finds the flow for a request.
	router struct {
		server      *Server
		mux         *http.ServeMux
		built       *config.Built
		trusted     []netip.Prefix
		bufferBytes int64
		rollback    config.Rollback
		// users is the number of requests and background flows that use the routes.
		users atomic.Int64
	}

	// rollbackReporter records the results of the rollbacks of a request.
	rollbackReporter struct {
		server *Server
		state  *pipeline.State
	}

	// route runs the flow of a route.
	route struct {
		router *router
		config.BuiltRoute
	}

	// entry collects what is logged about a request.
	entry struct {
		route    string
		client   string
		id       string
		err      error
		failures []pipeline.Failure
	}

	// entryKey is the key of the entry in a context.
	entryKey struct{}
)

// newRouter returns a router for a configuration.
func newRouter(server *Server, cfg *config.Config, built *config.Built) (*router, error) {
	trusted, err := cfg.TrustedNetworks()
	if err != nil {
		return nil, err
	}
	out := &router{server: server, mux: http.NewServeMux(), built: built, trusted: trusted, bufferBytes: cfg.BufferBytes, rollback: cfg.Rollback}
	for _, item := range built.Routes {
		handler := &route{router: out, BuiltRoute: item}
		for _, pattern := range item.Patterns {
			out.mux.Handle(pattern, handler)
		}
	}
	return out, nil
}

// close closes the connections of old routes once nobody uses them.
func (rt *router) close(ctx context.Context) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for rt.users.Load() != 0 {
		select {
		case <-ticker.C:
		case <-ctx.Done():
			{
				rt.built.Close()
				return
			}
		}
	}
	rt.built.Close()
}

// serve checks the path and runs the route. A path that a service could read in
// another way than Kontrol is refused, because it could get around a route.
func (rt *router) serve(w *recorder, r *http.Request, entry *entry) {
	if r.Method == http.MethodConnect || r.URL.Host != "" && r.URL.Path == "" {
		writeError(w, http.StatusMethodNotAllowed, nil)
		return
	}
	if !(r.Method == http.MethodOptions && r.URL.Path == "*") && !pipeline.IsPlainPath(r.URL) {
		entry.err = errors.New("path is not in its simplest form")
		writeError(w, http.StatusBadRequest, nil)
		return
	}
	if limit := rt.server.options.config.MaxBodyBytes; limit > 0 {
		if r.ContentLength > limit {
			entry.err = errors.New("body is too large")
			writeError(w, http.StatusRequestEntityTooLarge, nil)
			return
		}
		r.Body = http.MaxBytesReader(w.ResponseWriter, r.Body, limit)
	}
	rt.mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), entryKey{}, entry)))
}

// ServeHTTP runs the flow.
func (rt *route) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	entry := r.Context().Value(entryKey{}).(*entry)
	entry.route = rt.Name
	state := rt.router.newState(r, rt)
	entry.client = state.ClientIP

	ctx := pipeline.WithState(r.Context(), state)
	root := pipeline.DefaultResponseNode(nil)
	defer pipeline.CloseAll(root)
	// Filters can change the method and the address, but the response depends on what
	// the client has sent.
	request := *r
	succeeded := false
	defer state.Close()
	defer func() {
		// This also happens after a panic.
		if !succeeded {
			state.RollBack(ctx)
			state.Settle(nil)
		}
	}()
	err := rt.Filter.Do(ctx, root, &request)
	entry.failures = state.Failures()
	entry.id = state.RequestID
	response := pipeline.Answer(pipeline.Last(root))
	if err == nil && response.StatusCode == 0 {
		err = errors.New("flow has no response")
	}
	if err == nil && response.StatusCode < http.StatusBadRequest {
		// From now on, nothing is rolled back, so this comes before the response.
		if err = state.Commit(ctx); err != nil {
			err = pipeline.NewStatusError(http.StatusServiceUnavailable, "%w", err)
		} else {
			succeeded = true
			state.Settle(response)
		}
	}
	entry.err = err

	maps.Copy(w.Header(), state.Header())
	if err != nil {
		if latest := pipeline.Last(root).Current(); isAnswer(err, latest) {
			response = latest
		} else {
			status, header := pipeline.StatusOf(err)
			writeError(w, status, header)
			return
		}
	}
	entry.err = errors.Join(err, rt.router.server.write(w, r, response, state))
	var broken *streamError
	if errors.As(entry.err, &broken) {
		// The client must not take a part for the whole response.
		panic(http.ErrAbortHandler)
	}
}

// isAnswer returns whether the latest response is the reason for an error that was
// not handled. The client then gets this response.
func isAnswer(err error, response *pipeline.Response) bool {
	var status *pipeline.StatusError
	return errors.As(err, &status) && status.Answer && status.Status == response.StatusCode
}

// Run starts a function in the background. It returns false if too many are running.
func (rt *router) Run(fn func(context.Context)) bool {
	return rt.server.run(rt, fn)
}

// RolledBack records the result of a rollback.
func (r *rollbackReporter) RolledBack(id string, result pipeline.RollbackResult, err error) {
	r.server.rolledBack(r.state.Route, id, result, err)
}

// newState returns what filters know about a request.
func (rt *router) newState(r *http.Request, route *route) *pipeline.State {
	out := new(pipeline.State)
	out.Route = route.Name
	out.Message = route.Message
	out.Body = pipeline.NewBody(r.Body, r.ContentLength, rt.bufferBytes, route.KeepBody)
	out.BufferLimit = rt.bufferBytes
	out.Background = rt
	out.Policy = pipeline.RollbackPolicy{Attempts: rt.rollback.Attempts, Interval: rt.rollback.Interval, Lease: rt.rollback.Lease, MaxAge: rt.rollback.MaxAge, Observer: &rollbackReporter{server: rt.server, state: out}}
	out.Journal = rt.server.options.journal
	out.Scheme = "http"
	if r.TLS != nil {
		out.Scheme = "https"
	}

	peer := peerOf(r)
	out.ClientIP = peer
	trusted := rt.isTrusted(peer)
	for name := range r.Header {
		if isForwarded(name) && (!trusted || strings.Contains(name, "_")) {
			delete(r.Header, name)
		}
	}
	forwarded := http.Header{"X-Forwarded-For": {peer}, "X-Forwarded-Host": {r.Host}, "X-Forwarded-Proto": {out.Scheme}}
	if trusted {
		addresses := strings.Join(r.Header["X-Forwarded-For"], ",")
		out.ClientIP = rt.client(peer, addresses)
		if addresses != "" {
			forwarded["X-Forwarded-For"] = []string{addresses + ", " + peer}
		}
		for _, name := range []string{"X-Forwarded-Host", "X-Forwarded-Proto"} {
			if values := r.Header[name]; len(values) == 1 {
				forwarded[name] = values
			}
		}
	}
	forwarded["X-Real-Ip"] = []string{out.ClientIP}
	out.Forwarded = forwarded
	out.Client = lang.MapValue{"ip": lang.StringValue(out.ClientIP), "subject": lang.StringValue(""), "names": lang.ListValue{}}
	if r.TLS != nil && len(r.TLS.VerifiedChains) != 0 {
		certificate := r.TLS.VerifiedChains[0][0]
		names := make(lang.ListValue, 0)
		for _, name := range certificate.DNSNames {
			names = append(names, lang.StringValue(name))
		}
		for _, uri := range certificate.URIs {
			names = append(names, lang.StringValue(uri.String()))
		}
		out.Client["subject"] = lang.StringValue(certificate.Subject.CommonName)
		out.Client["names"] = names
	}
	return out
}

// isForwarded returns whether a header says something about the original request. Only
// trusted proxies may set it.
func isForwarded(name string) bool {
	return pipeline.HasHeaderPrefix(name, "X-Forwarded-") || pipeline.HasHeaderPrefix(name, "X-Real-Ip") || name == "Forwarded"
}

// peerOf returns the address of the other end of the connection.
func peerOf(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// client returns the address of the client from X-Forwarded-For. It is the last one
// that does not belong to a trusted proxy, because everything before it can be made
// up.
func (rt *router) client(peer string, addresses string) string {
	list := strings.Split(addresses, ",")
	out := peer
	for i := len(list) - 1; i >= 0; i-- {
		address, err := netip.ParseAddr(strings.TrimSpace(list[i]))
		if err != nil {
			return out
		}
		out = address.Unmap().String()
		if !rt.isTrusted(out) {
			return out
		}
	}
	return out
}

// isTrusted returns whether an address belongs to a trusted proxy.
func (rt *router) isTrusted(text string) bool {
	if len(rt.trusted) == 0 {
		return false
	}
	address, err := netip.ParseAddr(text)
	if err != nil {
		return false
	}
	address = address.Unmap()
	for _, network := range rt.trusted {
		if network.Contains(address) {
			return true
		}
	}
	return false
}
