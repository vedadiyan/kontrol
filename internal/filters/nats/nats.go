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

// Package nats sends messages to services over NATS.
package nats

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/vedadiyan/kontrol/internal/filters/service"
	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/rule"
)

type (
	// Mode selects what happens with a message.
	Mode int

	// Conn is a connection that is opened when it is used for the first time, and again
	// whenever it was lost.
	Conn struct {
		url     string
		options []nats.Option

		mut    sync.Mutex
		conn   *nats.Conn
		closed bool
	}

	// Caller sends messages to a subject.
	Caller struct {
		conn    *Conn
		mode    Mode
		subject *rule.Template
	}
)

const (
	// NATS_REQUEST waits for the reply of a service.
	NATS_REQUEST Mode = iota
	// NATS_PUBLISH does not wait. The answer is status 202.
	NATS_PUBLISH
	// NATS_JETSTREAM waits until a stream has stored the message. The answer is status
	// 202.
	NATS_JETSTREAM

	// flushTimeout limits how long a connection waits for its last messages.
	flushTimeout = 2 * time.Second
)

// errClosed is returned if a connection is used after it was closed.
var errClosed = errors.New("connection is closed")

// NewConn returns a connection to a server or to a list of servers, separated by
// commas.
func NewConn(url string, options ...nats.Option) *Conn {
	out := new(Conn)
	out.url = url
	out.options = append([]nats.Option{nats.Name("kontrol"), nats.MaxReconnects(-1), nats.RetryOnFailedConnect(true)}, options...)
	return out
}

// Get returns the connection if it can be used now.
func (c *Conn) Get() (*nats.Conn, error) {
	c.mut.Lock()
	defer c.mut.Unlock()
	if c.closed {
		return nil, errClosed
	}
	if c.conn == nil {
		conn, err := nats.Connect(c.url, c.options...)
		if err != nil {
			return nil, err
		}
		c.conn = conn
	}
	if !c.conn.IsConnected() {
		if err := c.conn.LastError(); err != nil {
			return nil, err
		}
		return nil, nats.ErrDisconnected
	}
	return c.conn, nil
}

// Close sends what is left and closes the connection.
func (c *Conn) Close() {
	c.mut.Lock()
	defer c.mut.Unlock()
	c.closed = true
	if c.conn != nil {
		_ = c.conn.FlushTimeout(flushTimeout)
		c.conn.Close()
	}
}

// New returns a caller. If subject is nil, the path of the request is used, so that
// /users/42 becomes users.42.
func New(conn *Conn, mode Mode, subject *rule.Template) *Caller {
	return &Caller{conn: conn, mode: mode, subject: subject}
}

// String returns the kind of the service, because the address can contain a password.
func (c *Caller) String() string {
	return "nats"
}

// Call sends a message and waits for the reply. The method and the query are sent as
// X-Method and X-Q, and the status is received as X-Status, as vapor does it.
func (c *Caller) Call(ctx context.Context, message *service.Message, responseNode pipeline.ResponseNode, request *http.Request) (*pipeline.Response, error) {
	subject, err := c.subjectOf(ctx, responseNode, request)
	if err != nil {
		return nil, pipeline.NewStatusError(http.StatusBadRequest, "subject: %w", err)
	}
	conn, err := c.conn.Get()
	if err != nil {
		return nil, pipeline.NewStatusError(http.StatusServiceUnavailable, "nats: %w", err)
	}
	out := &nats.Msg{Subject: subject, Data: message.Body, Header: nats.Header(message.Header)}
	out.Header.Set("X-Method", message.Method)
	out.Header.Del("X-Q")
	if message.Query != "" {
		out.Header.Set("X-Q", message.Query)
	}

	switch c.mode {
	case NATS_PUBLISH:
		{
			err = conn.PublishMsg(out)
		}
	case NATS_JETSTREAM:
		{
			var stream jetstream.JetStream
			if stream, err = jetstream.New(conn); err == nil {
				_, err = stream.PublishMsg(ctx, out)
			}
		}
	default:
		{
			reply, err := conn.RequestMsgWithContext(ctx, out)
			if err != nil {
				return nil, newError(subject, err)
			}
			return newResponse(reply), nil
		}
	}
	if err != nil {
		return nil, newError(subject, err)
	}
	return &pipeline.Response{StatusCode: http.StatusAccepted, Header: make(http.Header)}, nil
}

// subjectOf returns the subject of a message.
func (c *Caller) subjectOf(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) (string, error) {
	if c.subject != nil {
		return c.subject.ExecuteWith(ctx, responseNode, request, checkToken)
	}
	tokens := strings.Split(strings.Trim(request.URL.Path, "/"), "/")
	for _, token := range tokens {
		if _, err := checkToken(token); err != nil {
			return "", err
		}
	}
	if strings.HasPrefix(tokens[0], "$") || strings.HasPrefix(tokens[0], "_") {
		return "", errors.New("subject is reserved")
	}
	return strings.Join(tokens, "."), nil
}

// checkToken returns an error if a value from a request would change the structure of
// a subject.
func checkToken(token string) (string, error) {
	if token == "" || strings.ContainsAny(token, ".*> \t\r\n\x00") {
		return "", errors.New("value is not a single token")
	}
	return token, nil
}

// newError returns the error with the status for the client.
func newError(subject string, err error) error {
	status := http.StatusBadGateway
	switch {
	case errors.Is(err, nats.ErrNoResponders), errors.Is(err, jetstream.ErrNoStreamResponse):
		{
			status = http.StatusServiceUnavailable
		}
	case errors.Is(err, nats.ErrMaxPayload):
		{
			status = http.StatusRequestEntityTooLarge
		}
	}
	return pipeline.NewStatusError(status, "nats %s: %w", subject, err)
}

// newResponse returns the answer in a reply. It also knows the errors of the
// services of nats.go.
func newResponse(reply *nats.Msg) *pipeline.Response {
	header := http.Header(reply.Header)
	if header == nil {
		header = make(http.Header)
	}
	status := http.StatusOK
	if text := reply.Header.Get("Nats-Service-Error-Code"); text != "" {
		status = service.ParseStatus(text, http.StatusBadGateway)
		if status < http.StatusBadRequest {
			status = http.StatusBadGateway
		}
	}
	if text := reply.Header.Get("X-Status"); text != "" {
		status = service.ParseStatus(text, http.StatusBadGateway)
	}
	out := make(http.Header, len(header))
	for name, values := range header {
		if name != "X-Status" && !strings.HasPrefix(name, "Nats-") {
			out[http.CanonicalHeaderKey(name)] = values
		}
	}
	return service.NewResponse(status, out, reply.Data)
}

// ParseMode returns the mode for a name.
func ParseMode(name string) (Mode, error) {
	modes := map[string]Mode{"request": NATS_REQUEST, "publish": NATS_PUBLISH, "jetstream": NATS_JETSTREAM}
	out, ok := modes[name]
	if !ok {
		return 0, errors.New("unknown mode " + strconv.Quote(name) + ", use request, publish or jetstream")
	}
	return out, nil
}
