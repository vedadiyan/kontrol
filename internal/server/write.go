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
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// recorder is a ResponseWriter that remembers the status and the size.
	recorder struct {
		http.ResponseWriter
		status int
		bytes  int64
	}
)

// buffers holds the memory for copying bodies.
var buffers = sync.Pool{
	New: func() any {
		out := make([]byte, 32<<10)
		return &out
	},
}

// newRecorder returns a recorder for w.
func newRecorder(w http.ResponseWriter) *recorder {
	return &recorder{ResponseWriter: w}
}

// WriteHeader sends the headers.
func (r *recorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

// Write sends a part of the body.
func (r *recorder) Write(data []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(data)
	r.bytes += int64(n)
	return n, err
}

// Unwrap returns the original ResponseWriter for http.ResponseController.
func (r *recorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// writeError sends a status without details, because they are only meant for the log.
func writeError(w http.ResponseWriter, status int, header http.Header) {
	maps.Copy(w.Header(), header)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, http.StatusText(status)+"\n")
}

// write sends a response to the client.
func (s *Server) write(w http.ResponseWriter, r *http.Request, response *pipeline.Response, state *pipeline.State) error {
	if response.StatusCode == http.StatusSwitchingProtocols {
		return s.upgrade(w, response)
	}

	header := w.Header()
	for name, values := range response.Header {
		if _, ok := header[name]; !ok || name == "Vary" {
			header[name] = slices.Concat(values, header[name])
		}
	}
	if state.Compress && isCompressible(response) {
		header.Add("Vary", "Accept-Encoding")
		if acceptsGzip(r.Header) && r.Method != http.MethodHead {
			compressed := newCompressor(w)
			defer compressed.release()
			w = compressed
			response = compress(header, response)
		}
	}
	if len(header["Content-Type"]) == 0 {
		// The server would guess a type, and a browser could then run the content.
		header["Content-Type"] = nil
	}
	announced := slices.Sorted(maps.Keys(response.Trailer))
	if len(announced) != 0 {
		header.Set("Trailer", strings.Join(announced, ", "))
	}
	if _, ok := w.(*compressor); !ok && response.Stream == nil && bodyAllowed(response.StatusCode) && len(announced) == 0 && r.Method != http.MethodHead {
		header.Set("Content-Length", strconv.Itoa(len(response.Body)))
	}
	w.WriteHeader(response.StatusCode)

	if response.Stream == nil {
		if len(response.Body) != 0 && bodyAllowed(response.StatusCode) {
			if _, err := w.Write(response.Body); err != nil {
				return fmt.Errorf("client: %w", err)
			}
		}
	} else if err := copyBody(w, response); err != nil {
		return err
	}
	if compressed, ok := w.(*compressor); ok {
		if err := compressed.gzip.Close(); err != nil {
			return fmt.Errorf("client: %w", err)
		}
	}
	for name, values := range response.Trailer {
		if !slices.Contains(announced, name) {
			name = http.TrailerPrefix + name
		}
		header[name] = values
	}
	return nil
}

// copyBody sends a body while it is received. If its length is not known, every part
// is sent at once, because the client may wait for it.
func copyBody(w http.ResponseWriter, response *pipeline.Response) error {
	buffer := buffers.Get().(*[]byte)
	defer buffers.Put(buffer)
	flush := response.ContentLength < 0
	controller := http.NewResponseController(w)
	if flush {
		_ = controller.Flush()
	}
	for {
		n, err := response.Stream.Read(*buffer)
		if n > 0 {
			if _, err := w.Write((*buffer)[:n]); err != nil {
				return fmt.Errorf("client: %w", err)
			}
			if flush {
				_ = controller.Flush()
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return &streamError{err}
		}
	}
}

// streamError is returned if a service ended its response too early.
type streamError struct{ err error }

// Error returns the message for logs.
func (e *streamError) Error() string {
	return "service: " + e.err.Error()
}

// Unwrap returns the error of the connection.
func (e *streamError) Unwrap() error {
	return e.err
}

// bodyAllowed returns whether a response with this status can have a body.
func bodyAllowed(status int) bool {
	return status >= 200 && status != http.StatusNoContent && status != http.StatusNotModified
}

// upgrade connects the client with the service after a protocol switch, such as for
// WebSocket.
func (s *Server) upgrade(w http.ResponseWriter, response *pipeline.Response) error {
	service, ok := response.Stream.(io.ReadWriteCloser)
	if !ok {
		writeError(w, http.StatusBadGateway, nil)
		return errors.New("protocol switch without a connection")
	}
	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		writeError(w, http.StatusBadGateway, nil)
		return fmt.Errorf("protocol switch: %w", err)
	}
	defer client.Close()
	defer service.Close()
	if recorder, ok := w.(*recorder); ok {
		recorder.status = response.StatusCode
	}

	fmt.Fprintf(buffered, "HTTP/1.1 101 Switching Protocols\r\n")
	if err := response.Header.Write(buffered); err != nil {
		return err
	}
	if _, err := buffered.WriteString("\r\n"); err != nil {
		return err
	}
	if err := buffered.Flush(); err != nil {
		return err
	}

	ended := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(service, buffered)
		ended <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, service)
		ended <- struct{}{}
	}()
	select {
	case <-ended:
	case <-s.ctx.Done():
	}
	return nil
}

// stack returns the stack of a panic.
func stack() string {
	return string(debug.Stack())
}
