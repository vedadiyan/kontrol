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

package pipeline

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"sync"
)

type (
	// Response is a response to a request. Its body is either in memory or still
	// being received.
	Response struct {
		// Body is the content if there is no Stream.
		Body []byte
		// Stream is the content that is still being received, or nil. For a connection
		// that was upgraded, it is an io.ReadWriteCloser.
		Stream io.ReadCloser
		// StatusCode is the status, or 0 if there is no response yet.
		StatusCode int
		// Header holds the headers.
		Header http.Header
		// Trailer holds the trailers. They are complete once Stream was read.
		Trailer http.Header
		// Internal is set for the answer of a service that is only meant for other
		// filters. The client never gets it as the result of a flow.
		Internal bool
		// Message is the type of the body. It can be nil.
		Message Message
		// ContentLength is the length of Stream, or -1 if it is not known.
		ContentLength int64
	}

	// ResponseNode is a response in the chain of a request.
	ResponseNode interface {
		// Prev returns the node before this one, or nil.
		Prev() ResponseNode
		// Next returns the node after this one, or nil.
		Next() ResponseNode
		// Current returns the response of this node. It is never nil.
		Current() *Response
		// Set adds a response to the chain and returns its node.
		Set(rs *Response) ResponseNode
		// Clone returns a chain that contains only a copy of this response.
		Clone() ResponseNode
	}

	// responseNode implements ResponseNode.
	responseNode struct {
		mut      sync.Mutex
		previous ResponseNode
		next     ResponseNode
		current  *Response
	}

	// joinedBody reads the part of a body that is in memory, and then the rest.
	joinedBody struct {
		io.Reader
		io.Closer
	}
)

// ErrBodyTooLarge is returned if a body does not fit in memory.
var ErrBodyTooLarge = errors.New("body is larger than the buffer limit")

// DefaultResponseNode returns the first node of a chain.
func DefaultResponseNode(r *Response) ResponseNode {
	if r == nil {
		r = new(Response)
	}
	return &responseNode{current: r}
}

// Last returns the last node of the chain that contains node.
func Last(node ResponseNode) ResponseNode {
	for next := node.Next(); next != nil; next = node.Next() {
		node = next
	}
	return node
}

// Answer returns the latest response at or before node that is meant for the client.
// It is empty if there is none.
func Answer(node ResponseNode) *Response {
	for ; node != nil; node = node.Prev() {
		if current := node.Current(); !current.Internal && current.StatusCode != 0 {
			return current
		}
	}
	return new(Response)
}

// CloseAll closes the bodies of all responses from node to the end of the chain.
func CloseAll(node ResponseNode) {
	for ; node != nil; node = node.Next() {
		node.Current().Close()
	}
}

// Prev returns the node before this one, or nil.
func (r *responseNode) Prev() ResponseNode {
	if r.previous == nil {
		return nil
	}
	return r.previous
}

// Next returns the node after this one, or nil.
func (r *responseNode) Next() ResponseNode {
	r.mut.Lock()
	defer r.mut.Unlock()
	return r.next
}

// Current returns the response of this node.
func (r *responseNode) Current() *Response {
	return r.current
}

// Set adds the response after the end of the chain, because a filter can be run
// again with a node that already has followers.
func (r *responseNode) Set(rs *Response) ResponseNode {
	last := Last(r).(*responseNode)
	out := &responseNode{previous: last, current: rs}
	last.mut.Lock()
	defer last.mut.Unlock()
	last.next = out
	return out
}

// Clone returns a chain that contains only a copy of this response.
func (r *responseNode) Clone() ResponseNode {
	return DefaultResponseNode(r.current.Clone())
}

// ToResponse returns a Response that reads the body of rs when it is needed.
func ToResponse(rs *http.Response) *Response {
	out := new(Response)
	out.StatusCode = rs.StatusCode
	out.Header = rs.Header
	out.Trailer = rs.Trailer
	out.Stream = rs.Body
	out.ContentLength = rs.ContentLength
	return out
}

// Clone returns a copy of the response. A body that is still being received is
// left out.
func (r *Response) Clone() *Response {
	out := new(Response)
	out.StatusCode = r.StatusCode
	out.Header = r.Header.Clone()
	out.Trailer = r.Trailer.Clone()
	out.ContentLength = r.ContentLength
	out.Internal = r.Internal
	out.Message = r.Message
	if r.Stream == nil {
		out.Body = r.Body
	}
	return out
}

// Close releases the body if it is still being received.
func (r *Response) Close() {
	if r.Stream != nil {
		_ = r.Stream.Close()
	}
}

// Buffer reads the body to memory and returns it. If it is larger than limit, it
// returns ErrBodyTooLarge, and the body can still be sent to the client.
func (r *Response) Buffer(limit int64) ([]byte, error) {
	if r.Stream == nil {
		return r.Body, nil
	}
	if r.StatusCode == http.StatusSwitchingProtocols || r.ContentLength > limit {
		return nil, ErrBodyTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(r.Stream, limit+1))
	if err != nil {
		r.Stream = joinedBody{io.MultiReader(bytes.NewReader(data), errorReader{err}), r.Stream}
		return nil, err
	}
	if int64(len(data)) > limit {
		r.Stream = joinedBody{io.MultiReader(bytes.NewReader(data), r.Stream), r.Stream}
		return nil, ErrBodyTooLarge
	}
	_ = r.Stream.Close()
	r.Stream, r.Body = nil, data
	return data, nil
}

// SetBody replaces the body, and removes the headers that describe the old one.
func (r *Response) SetBody(body []byte) {
	r.Close()
	r.Stream, r.Body = nil, body
	r.ContentLength = int64(len(body))
	r.Trailer = nil
	for _, name := range []string{"Content-Length", "Content-Encoding", "Content-Range", "Accept-Ranges", "Etag", "Last-Modified", "Digest", "Trailer", "Transfer-Encoding"} {
		r.Header.Del(name)
	}
}
