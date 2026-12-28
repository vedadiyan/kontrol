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

// Package websocket sends single messages to services over WebSocket. Connections of
// clients are not its task, they are forwarded by the http package.
package websocket

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"

	"github.com/vedadiyan/kontrol/internal/filters/service"
	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/rule"
)

type (
	// Caller opens a connection, sends a message and waits for the next one. Every call
	// has its own connection, so that it cannot get the answer to another one.
	Caller struct {
		url       *url.URL
		dialer    *websocket.Dialer
		subject   *rule.Template
		envelope  bool
		readLimit int64
	}

	// request is a message for a service of vapor.
	request struct {
		ID      string              `json:"id"`
		Subject string              `json:"subject"`
		Method  string              `json:"method,omitempty"`
		Query   string              `json:"query,omitempty"`
		Headers map[string][]string `json:"headers,omitempty"`
		Content []byte              `json:"content,omitempty"`
	}

	// response is the answer of a service of vapor.
	response struct {
		ID      string              `json:"id"`
		Status  int                 `json:"status"`
		Headers map[string][]string `json:"headers"`
		Content []byte              `json:"content"`
	}
)

// New returns a caller that sends the body as a message, and uses the answer as the
// body. Messages can have up to readLimit bytes.
func New(target *url.URL, config *tls.Config, readLimit int64) *Caller {
	return &Caller{url: target, dialer: &websocket.Dialer{TLSClientConfig: config}, readLimit: readLimit}
}

// NewVapor returns a caller for a server of vapor, whose messages also contain a
// subject, headers and a status. If subject is nil, the path of the request is used.
func NewVapor(target *url.URL, config *tls.Config, readLimit int64, subject *rule.Template) *Caller {
	out := New(target, config, readLimit)
	out.envelope = true
	out.subject = subject
	return out
}

// String returns the address of the service.
func (c *Caller) String() string {
	return c.url.Redacted()
}

// Call sends a message and waits for the answer.
func (c *Caller) Call(ctx context.Context, message *service.Message, responseNode pipeline.ResponseNode, httpRequest *http.Request) (*pipeline.Response, error) {
	// The library sets these itself.
	pipeline.RemoveHeader(message.Header, "Sec-Websocket-*")
	message.Header.Del("Origin")
	kind, data, id, err := c.encode(ctx, message, responseNode, httpRequest)
	if err != nil {
		return nil, err
	}

	conn, handshake, err := c.dialer.DialContext(ctx, c.url.String(), message.Header)
	if err != nil {
		if handshake != nil {
			// The service has refused the connection, for example with status 401.
			_ = handshake.Body.Close()
			if handshake.StatusCode >= http.StatusBadRequest {
				return service.NewResponse(handshake.StatusCode, handshake.Header, nil), nil
			}
		}
		return nil, c.newError(err)
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	conn.SetReadLimit(c.readLimit)

	if err := conn.WriteMessage(kind, data); err != nil {
		return nil, c.newError(err)
	}
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return nil, c.newError(err)
		}
		if !c.envelope {
			c.leave(conn)
			return service.NewResponse(http.StatusOK, make(http.Header), data), nil
		}
		answer := new(response)
		if err := json.Unmarshal(data, answer); err != nil {
			return nil, c.newError(err)
		}
		if answer.ID != id {
			continue
		}
		c.leave(conn)
		if answer.Status < 200 || answer.Status > 599 {
			return nil, c.newError(errors.New("answer has no valid status"))
		}
		header := make(http.Header, len(answer.Headers))
		for name, values := range answer.Headers {
			header[http.CanonicalHeaderKey(name)] = values
		}
		return service.NewResponse(answer.Status, header, answer.Content), nil
	}
}

// encode returns the message in the form that the service expects.
func (c *Caller) encode(ctx context.Context, message *service.Message, responseNode pipeline.ResponseNode, httpRequest *http.Request) (int, []byte, string, error) {
	if !c.envelope {
		if utf8.Valid(message.Body) {
			return websocket.TextMessage, message.Body, "", nil
		}
		return websocket.BinaryMessage, message.Body, "", nil
	}
	subject := httpRequest.URL.Path
	if c.subject != nil {
		text, err := c.subject.ExecuteWith(ctx, responseNode, httpRequest, checkSegment)
		if err != nil {
			return 0, nil, "", pipeline.NewStatusError(http.StatusBadRequest, "subject: %w", err)
		}
		subject = text
	}
	out := &request{ID: rand.Text(), Subject: subject, Method: message.Method, Query: message.Query, Headers: message.Header, Content: message.Body}
	data, err := json.Marshal(out)
	return websocket.TextMessage, data, out.ID, err
}

// checkSegment returns an error if a value from a request would change the structure
// of a subject.
func checkSegment(segment string) (string, error) {
	if segment == "" || segment == "." || segment == ".." || strings.Contains(segment, "/") {
		return "", errors.New("value is not a single segment")
	}
	return segment, nil
}

// leave tells the service that the connection ends.
func (c *Caller) leave(conn *websocket.Conn) {
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
}

// newError returns the error with the status for the client.
func (c *Caller) newError(err error) error {
	return pipeline.NewStatusError(http.StatusBadGateway, "%s: %w", c, err)
}
