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
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"
)

// ErrEncoded is returned if a body is compressed. A rule would otherwise check
// something else than what the application reads.
var ErrEncoded = errors.New("body is compressed")

// CheckEncoding returns ErrEncoded if the headers belong to a compressed body.
func CheckEncoding(header http.Header) error {
	for _, value := range header["Content-Encoding"] {
		if value != "" && !strings.EqualFold(value, "identity") {
			return ErrEncoded
		}
	}
	return nil
}

// SetHeader replaces a header, also if it is written with an underscore. An empty
// value removes it.
func SetHeader(header http.Header, name string, value string) error {
	if strings.ContainsAny(value, "\r\n\x00") {
		return fmt.Errorf("value for header %s contains a line break", name)
	}
	RemoveHeader(header, name)
	if value != "" {
		header.Set(name, value)
	}
	return nil
}

// RemoveHeader removes a header, or all headers that start with the text before an
// asterisk.
func RemoveHeader(header http.Header, name string) {
	prefix, all := strings.CutSuffix(name, "*")
	for name := range header {
		if (all || len(name) == len(prefix)) && HasHeaderPrefix(name, prefix) {
			delete(header, name)
		}
	}
}

// IsPlainPath returns whether a path has only one meaning. It has none of ".", "..",
// empty segments, escaped slashes, backslashes and control characters.
func IsPlainPath(address *url.URL) bool {
	decoded := address.Path
	if !strings.HasPrefix(decoded, "/") {
		return false
	}
	for _, c := range []byte(decoded) {
		if c < 0x20 || c == 0x7f || c == '\\' {
			return false
		}
	}
	clean := path.Clean(decoded)
	if clean != "/" && strings.HasSuffix(decoded, "/") {
		clean += "/"
	}
	if clean != decoded {
		return false
	}
	return address.RawPath == "" || !strings.Contains(strings.ToLower(address.RawPath), "%2f")
}

// HasHeaderPrefix returns whether the name of a header starts with prefix. It does not
// distinguish - and _, because many applications read X_User as X-User. A client could
// otherwise send a header that Kontrol is supposed to remove.
func HasHeaderPrefix(name string, prefix string) bool {
	if len(name) < len(prefix) {
		return false
	}
	for i := range len(prefix) {
		if fold(name[i]) != fold(prefix[i]) {
			return false
		}
	}
	return true
}

// fold returns the form of a character that is used for comparisons.
func fold(c byte) byte {
	switch {
	case c == '_':
		{
			return '-'
		}
	case c >= 'A' && c <= 'Z':
		{
			return c + 'a' - 'A'
		}
	default:
		{
			return c
		}
	}
}
