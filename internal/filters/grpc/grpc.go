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

// Package grpc calls unary methods of gRPC services. Calls of clients that use gRPC
// themselves are not its task, they are forwarded by the http package.
package grpc

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/vedadiyan/kontrol/internal/filters/service"
	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/protobuf"
	"github.com/vedadiyan/kontrol/internal/rule"
)

type (
	// Caller calls a method. If the types of its messages are known, it converts between
	// JSON and protobuf.
	Caller struct {
		conn   *grpc.ClientConn
		method string
		input  *protobuf.Message
		output *protobuf.Message
	}

	// codec passes messages on that are already encoded.
	codec struct{}
)

// NewConn returns a connection to an address. It is opened when it is used for the
// first time. Without config, it is not encrypted.
func NewConn(address string, config *tls.Config, readLimit int64) (*grpc.ClientConn, error) {
	transport := insecure.NewCredentials()
	if config != nil {
		transport = credentials.NewTLS(config)
	}
	return grpc.NewClient("dns:///"+address,
		grpc.WithTransportCredentials(transport),
		grpc.WithNoProxy(),
		grpc.WithDefaultServiceConfig(`{"loadBalancingConfig":[{"round_robin":{}}]}`),
		grpc.WithDefaultCallOptions(grpc.ForceCodec(codec{}), grpc.MaxCallRecvMsgSize(int(readLimit))),
	)
}

// New returns a caller for a method such as auth.v1.Auth/Check. Without types, bodies
// are sent and received as they are.
func New(conn *grpc.ClientConn, method string, types *protobuf.Registry) (*Caller, error) {
	out := &Caller{conn: conn, method: "/" + strings.TrimPrefix(method, "/")}
	name, function, ok := strings.Cut(out.method[1:], "/")
	if !ok || name == "" || function == "" || strings.Contains(function, "/") {
		return nil, fmt.Errorf("method %q must have the form package.Service/Method", method)
	}
	if types.IsEmpty() {
		return out, nil
	}
	var err error
	out.input, out.output, err = types.Method(name, function)
	return out, err
}

// Types returns the types of the request and the response. They are nil if they are
// not known.
func (c *Caller) Types() (*protobuf.Message, *protobuf.Message) {
	return c.input, c.output
}

// String returns the method and the address.
func (c *Caller) String() string {
	return c.conn.Target() + c.method
}

// Call calls the method. An error of the service becomes a response with the HTTP
// status that belongs to its code.
func (c *Caller) Call(ctx context.Context, message *service.Message, _ pipeline.ResponseNode, _ *http.Request) (*pipeline.Response, error) {
	in, err := c.encode(message)
	if err != nil {
		return nil, pipeline.NewStatusError(http.StatusBadRequest, "%s: %w", c, err)
	}
	ctx = metadata.NewOutgoingContext(ctx, toMetadata(message.Header))
	var out []byte
	var header, trailer metadata.MD
	err = c.conn.Invoke(ctx, c.method, &in, &out, grpc.Header(&header), grpc.Trailer(&trailer))
	state, _ := status.FromError(err)
	if err != nil && (ctx.Err() != nil || state.Code() == codes.Unavailable || state.Code() == codes.Canceled) {
		// There was no answer.
		return nil, pipeline.NewStatusError(toStatus(state.Code()), "%s: %w", c, err)
	}

	statusCode := toStatus(state.Code())
	if values := trailer.Get("x-status"); len(values) == 1 {
		if exact := service.ParseStatus(values[0], statusCode); (exact < http.StatusBadRequest) == (err == nil) {
			statusCode = exact
		}
	}
	headers := toHeader(header)
	if err != nil {
		headers.Set("Content-Type", "application/json")
		body, err := rule.MarshalJSON(map[string]string{"code": state.Code().String(), "message": state.Message()})
		return service.NewResponse(statusCode, headers, body), err
	}
	body, contentType, err := c.decode(out)
	if err != nil {
		return nil, pipeline.NewStatusError(http.StatusBadGateway, "%s: %w", c, err)
	}
	headers.Set("Content-Type", contentType)
	response := service.NewResponse(statusCode, headers, body)
	if c.output != nil {
		response.Message = c.output
	}
	return response, nil
}

// encode converts a body to protobuf.
func (c *Caller) encode(message *service.Message) ([]byte, error) {
	if c.input == nil || protobuf.IsProtobuf(message.Header.Get("Content-Type")) {
		return message.Body, nil
	}
	return c.input.Encode(message.Body, false)
}

// decode converts an answer to JSON.
func (c *Caller) decode(data []byte) ([]byte, string, error) {
	if c.output == nil {
		return data, protobuf.ContentType, nil
	}
	out, err := c.output.ToJSON(data)
	return out, "application/json", err
}

// toMetadata returns headers as metadata. Those that belong to HTTP are left out, and
// so are values that gRPC does not allow.
func toMetadata(header http.Header) metadata.MD {
	out := make(metadata.MD, len(header))
	for name, values := range header {
		key := strings.ToLower(name)
		switch {
		case strings.HasPrefix(key, "content-"), strings.HasPrefix(key, "accept"), key == "user-agent", key == "host":
			{
				continue
			}
		}
		for _, value := range values {
			if strings.HasSuffix(key, "-bin") {
				data, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(value, "="))
				if err == nil {
					out.Append(key, string(data))
				}
				continue
			}
			if strings.IndexFunc(value, func(r rune) bool { return r < ' ' || r > '~' }) < 0 {
				out.Append(key, value)
			}
		}
	}
	return out
}

// toHeader returns metadata as headers.
func toHeader(md metadata.MD) http.Header {
	out := make(http.Header, len(md))
	for key, values := range md {
		if key == "content-type" || strings.HasPrefix(key, "grpc-") || strings.HasPrefix(key, ":") {
			continue
		}
		for _, value := range values {
			if strings.HasSuffix(key, "-bin") {
				value = base64.StdEncoding.EncodeToString([]byte(value))
			}
			if !strings.ContainsAny(value, "\r\n\x00") {
				out.Add(key, value)
			}
		}
	}
	return out
}

// toStatus returns the HTTP status for a code.
func toStatus(code codes.Code) int {
	switch code {
	case codes.OK:
		{
			return http.StatusOK
		}
	case codes.InvalidArgument, codes.FailedPrecondition, codes.OutOfRange:
		{
			return http.StatusBadRequest
		}
	case codes.Unauthenticated:
		{
			return http.StatusUnauthorized
		}
	case codes.PermissionDenied:
		{
			return http.StatusForbidden
		}
	case codes.NotFound:
		{
			return http.StatusNotFound
		}
	case codes.AlreadyExists, codes.Aborted:
		{
			return http.StatusConflict
		}
	case codes.ResourceExhausted:
		{
			return http.StatusTooManyRequests
		}
	case codes.Unimplemented:
		{
			return http.StatusNotImplemented
		}
	case codes.Unavailable:
		{
			return http.StatusServiceUnavailable
		}
	case codes.DeadlineExceeded:
		{
			return http.StatusGatewayTimeout
		}
	default:
		{
			return http.StatusInternalServerError
		}
	}
}

// Marshal returns a message that is already encoded.
func (codec) Marshal(v any) ([]byte, error) {
	out, ok := v.(*[]byte)
	if !ok {
		return nil, errors.New("message is not encoded")
	}
	return *out, nil
}

// Unmarshal keeps a message encoded.
func (codec) Unmarshal(data []byte, v any) error {
	out, ok := v.(*[]byte)
	if !ok {
		return errors.New("message is not encoded")
	}
	*out = append([]byte(nil), data...)
	return nil
}

// Name returns the name of the codec that services know.
func (codec) Name() string {
	return "proto"
}
