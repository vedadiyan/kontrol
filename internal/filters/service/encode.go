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

package service

import (
	"errors"
	"net/http"
	"strings"

	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/protobuf"
)

// jsonContentType is the type of a JSON body.
const jsonContentType = "application/json"

// errNoStructure is returned if a text cannot be converted to protobuf.
var errNoStructure = errors.New("body is a text, but protobuf needs a structure")

// Encode converts a body that was computed from the configuration to protobuf if it
// has a type. Unknown fields are errors, unless lenient is set.
func Encode(message pipeline.Message, body []byte, contentType string, lenient bool) ([]byte, string, error) {
	if message == nil {
		return body, contentType, nil
	}
	if !protobuf.IsJSON(contentType) {
		return nil, "", pipeline.NewStatusError(http.StatusBadGateway, "%w", errNoStructure)
	}
	out, err := message.Encode(body, lenient)
	if err != nil {
		return nil, "", pipeline.NewStatusError(http.StatusBadRequest, "%w", err)
	}
	return out, protobuf.ContentType, nil
}

// Format returns the format that a client gets, which is the content type of JSON,
// protobuf or gRPC. If it accepts everything, it is the one of its request.
func Format(header http.Header) string {
	contentType := header.Get("Content-Type")
	if protobuf.IsGRPC(contentType) {
		return protobuf.GRPCContentType
	}
	for _, line := range header["Accept"] {
		for value := range strings.SplitSeq(line, ",") {
			if protobuf.IsProtobuf(value) {
				return protobuf.ContentType
			}
			if protobuf.IsJSON(value) {
				return jsonContentType
			}
		}
	}
	if protobuf.IsProtobuf(contentType) {
		return protobuf.ContentType
	}
	return jsonContentType
}

// Negotiate converts a body between JSON and protobuf, so that a client gets its
// format. A body of another type is not changed.
func Negotiate(message pipeline.Message, response *pipeline.Response, request *http.Request, limit int64) error {
	response.Header.Add("Vary", "Accept")
	contentType, format := response.Header.Get("Content-Type"), Format(request.Header)
	isJSON := protobuf.IsJSON(contentType)
	switch {
	case response.StatusCode == http.StatusNoContent, protobuf.IsGRPC(contentType), !isJSON && contentType != "" && !protobuf.IsProtobuf(contentType):
		{
			return nil
		}
	case request.Method == http.MethodHead:
		{
			// There is no body to convert, but its length would be another one.
			response.Header.Del("Content-Length")
			response.Header.Set("Content-Type", format)
			return nil
		}
	case isJSON && format == jsonContentType:
		{
			return nil
		}
	case !isJSON && format == protobuf.ContentType:
		{
			response.Header.Set("Content-Type", format)
			return nil
		}
	}

	if err := pipeline.CheckEncoding(response.Header); err != nil {
		return err
	}
	data, err := response.Buffer(limit)
	if err != nil {
		return err
	}
	switch {
	case format == jsonContentType:
		{
			data, err = message.ToJSON(data)
		}
	case isJSON:
		{
			// The service can have more fields than the client knows.
			data, err = message.Encode(data, true)
		}
	}
	if err != nil {
		return err
	}
	if format == protobuf.GRPCContentType {
		data = protobuf.Frame(data)
	}
	response.SetBody(data)
	response.Header.Set("Content-Type", format)
	if format == protobuf.GRPCContentType && response.StatusCode < http.StatusBadRequest {
		// gRPC has its own status, and only knows 200 for a success.
		response.StatusCode = http.StatusOK
		response.Trailer = http.Header{"Grpc-Status": {"0"}}
	}
	return nil
}

// convertRequest converts the body of a client to the format of the service.
func (o *Options) convertRequest(header http.Header, state *pipeline.State) ([]byte, error) {
	if err := pipeline.CheckEncoding(header); err != nil {
		return nil, err
	}
	data, err := state.Body.Buffer()
	if err != nil {
		return nil, err
	}
	contentType := header.Get("Content-Type")
	isProtobuf := protobuf.IsProtobuf(contentType)
	switch {
	case protobuf.IsGRPC(contentType):
		{
			data, err = protobuf.Unframe(data)
		}
	case !isProtobuf && contentType != "" && !protobuf.IsJSON(contentType) && len(data) != 0:
		{
			return nil, pipeline.NewStatusError(http.StatusUnsupportedMediaType, "body has the type %q, not JSON or protobuf", contentType)
		}
	}
	// If the format is the right one already, the service checks the content.
	contentType = protobuf.ContentType
	if o.JSON {
		contentType = jsonContentType
	}
	switch {
	case err != nil:
		{
		}
	case isProtobuf && o.JSON:
		{
			data, err = o.Request.ToJSON(data)
		}
	case !isProtobuf && !o.JSON:
		{
			data, err = o.Request.Encode(data, o.IgnoreUnknown)
		}
	}
	if err != nil {
		return nil, pipeline.NewStatusError(http.StatusBadRequest, "%w", err)
	}
	RemoveContentHeaders(header)
	header.Set("Content-Type", contentType)
	return data, nil
}
