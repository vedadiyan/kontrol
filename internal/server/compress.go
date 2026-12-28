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
	"compress/gzip"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// compressor is a ResponseWriter that compresses the body.
	compressor struct {
		http.ResponseWriter
		gzip *gzip.Writer
	}
)

// minCompressBytes is the size from which it is worth it.
const minCompressBytes = 1024

// compressors holds the memory for compressing bodies.
var compressors = sync.Pool{
	New: func() any {
		out, _ := gzip.NewWriterLevel(nil, gzip.BestSpeed)
		return out
	},
}

// newCompressor returns a compressor for w.
func newCompressor(w http.ResponseWriter) *compressor {
	out := &compressor{ResponseWriter: w, gzip: compressors.Get().(*gzip.Writer)}
	out.gzip.Reset(w)
	return out
}

// Write compresses a part of the body.
func (c *compressor) Write(data []byte) (int, error) {
	return c.gzip.Write(data)
}

// FlushError sends what was written until now.
func (c *compressor) FlushError() error {
	if err := c.gzip.Flush(); err != nil {
		return err
	}
	return http.NewResponseController(c.ResponseWriter).Flush()
}

// release returns the memory.
func (c *compressor) release() {
	c.gzip.Reset(nil)
	compressors.Put(c.gzip)
}

// compress changes the headers for a compressed body.
func compress(header http.Header, response *pipeline.Response) *pipeline.Response {
	header.Del("Content-Length")
	header.Del("Accept-Ranges")
	header.Set("Content-Encoding", "gzip")
	if tag := header.Get("Etag"); tag != "" && !strings.HasPrefix(tag, "W/") {
		// The bytes are not the same any more.
		header.Set("Etag", "W/"+tag)
	}
	return response
}

// isCompressible returns whether a response becomes smaller. Pictures and videos are
// compressed already, and events must arrive one by one.
func isCompressible(response *pipeline.Response) bool {
	if !bodyAllowed(response.StatusCode) || response.StatusCode == http.StatusPartialContent || len(response.Header["Content-Encoding"]) != 0 {
		return false
	}
	length := response.ContentLength
	if response.Stream == nil {
		length = int64(len(response.Body))
	}
	if length >= 0 && length < minCompressBytes {
		return false
	}
	kind, _, _ := strings.Cut(strings.ToLower(response.Header.Get("Content-Type")), ";")
	kind = strings.TrimSpace(kind)
	if kind == "text/event-stream" || strings.Contains(strings.ToLower(response.Header.Get("Cache-Control")), "no-transform") {
		return false
	}
	return strings.HasPrefix(kind, "text/") || strings.HasSuffix(kind, "+json") || strings.HasSuffix(kind, "+xml") ||
		kind == "application/json" || kind == "application/javascript" || kind == "application/xml" || kind == "application/wasm"
}

// acceptsGzip returns whether a client can read gzip.
func acceptsGzip(header http.Header) bool {
	for _, value := range header["Accept-Encoding"] {
		for _, item := range strings.Split(value, ",") {
			name, parameter, _ := strings.Cut(item, ";")
			if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
				continue
			}
			weight, ok := strings.CutPrefix(strings.ReplaceAll(parameter, " ", ""), "q=")
			number, err := strconv.ParseFloat(weight, 64)
			return !ok || err != nil || number > 0
		}
	}
	return false
}
