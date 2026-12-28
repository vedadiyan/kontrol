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

package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"

	"github.com/vedadiyan/kontrol/internal/filters/bodylimit"
	"github.com/vedadiyan/kontrol/internal/filters/compress"
	"github.com/vedadiyan/kontrol/internal/filters/concurrency"
	"github.com/vedadiyan/kontrol/internal/filters/cors"
	"github.com/vedadiyan/kontrol/internal/filters/csrf"
	"github.com/vedadiyan/kontrol/internal/filters/idempotency"
	"github.com/vedadiyan/kontrol/internal/filters/ipfilter"
	"github.com/vedadiyan/kontrol/internal/filters/requestid"
	"github.com/vedadiyan/kontrol/internal/filters/secureheaders"
	"github.com/vedadiyan/kontrol/internal/filters/timeout"
	"github.com/vedadiyan/kontrol/internal/filters/validate"
	"github.com/vedadiyan/kontrol/internal/pipeline"
)

// newCORS creates a filter of type cors.
func newCORS(_ *builder, step Step) (pipeline.Filter, error) {
	settings := corsSettings{Methods: []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"}, Headers: []string{"Authorization", "Content-Type"}, MaxAge: 10 * time.Minute}
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	if len(settings.Origins) == 0 {
		return nil, errors.New("origins is empty")
	}
	for _, origin := range settings.Origins {
		switch {
		case origin == "*":
			{
				if settings.Credentials {
					return nil, errors.New("credentials cannot be used with the origin *, because every website could then act for the user")
				}
			}
		case !strings.Contains(origin, "://") || strings.HasSuffix(origin, "/") || strings.Contains(origin, "*") && (!strings.Contains(origin, "://*.") || strings.Count(origin, "*") != 1):
			{
				return nil, fmt.Errorf("origin %q must have the form https://example.com or https://*.example.com", origin)
			}
		}
	}
	return cors.New(step.Id, &cors.Options{Origins: settings.Origins, Methods: settings.Methods, Headers: settings.Headers, Expose: settings.Expose, Credentials: settings.Credentials, MaxAge: settings.MaxAge}), nil
}

// newIPFilter creates a filter of type ipFilter.
func newIPFilter(_ *builder, step Step) (pipeline.Filter, error) {
	var settings ipFilterSettings
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	if len(settings.Allow)+len(settings.Deny) == 0 {
		return nil, errors.New("allow or deny is needed")
	}
	allow, err := parseNetworks("allow", settings.Allow)
	if err != nil {
		return nil, err
	}
	deny, err := parseNetworks("deny", settings.Deny)
	if err != nil {
		return nil, err
	}
	return ipfilter.New(step.Id, allow, deny), nil
}

// parseNetworks returns networks from a list of addresses and networks.
func parseNetworks(name string, texts []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(texts))
	for _, text := range texts {
		if address, err := netip.ParseAddr(text); err == nil {
			out = append(out, netip.PrefixFrom(address, address.BitLen()))
			continue
		}
		network, err := netip.ParsePrefix(text)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out = append(out, network.Masked())
	}
	return out, nil
}

// newRequestID creates a filter of type requestId.
func newRequestID(_ *builder, step Step) (pipeline.Filter, error) {
	settings := requestIDSettings{Header: "X-Request-Id"}
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	if !httpguts.ValidHeaderFieldName(settings.Header) {
		return nil, fmt.Errorf("invalid header %q", settings.Header)
	}
	return requestid.New(step.Id, settings.Header, settings.Trust), nil
}

// newConcurrency creates a filter of type concurrency.
func newConcurrency(_ *builder, step Step) (pipeline.Filter, error) {
	var settings concurrencySettings
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	if settings.Max < 1 || settings.Wait < 0 {
		return nil, errors.New("max must be positive, and wait must not be negative")
	}
	return concurrency.New(step.Id, settings.Max, settings.Wait), nil
}

// newTimeout creates a filter of type timeout.
func newTimeout(_ *builder, step Step) (pipeline.Filter, error) {
	var settings timeoutSettings
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	if settings.After <= 0 {
		return nil, errors.New("after must be positive")
	}
	return timeout.New(step.Id, settings.After), nil
}

// newBodyLimit creates a filter of type bodyLimit.
func newBodyLimit(_ *builder, step Step) (pipeline.Filter, error) {
	settings := bodyLimitSettings{Max: -1}
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	if settings.Max < 0 {
		return nil, errors.New("max is missing or negative")
	}
	return bodylimit.New(step.Id, settings.Max), nil
}

// newCompress creates a filter of type compress.
func newCompress(_ *builder, step Step) (pipeline.Filter, error) {
	if err := decode(step.fields, new(noSettings)); err != nil {
		return nil, err
	}
	return compress.New(step.Id), nil
}

// newSecureHeaders creates a filter of type secureHeaders.
func newSecureHeaders(_ *builder, step Step) (pipeline.Filter, error) {
	var settings secureHeadersSettings
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	if err := checkNames(settings.Set); err != nil {
		return nil, err
	}
	for name, value := range settings.Set {
		if !httpguts.ValidHeaderFieldValue(value) {
			return nil, fmt.Errorf("invalid value for %s", name)
		}
	}
	return secureheaders.New(step.Id, settings.Set), nil
}

// newCSRF creates a filter of type csrf.
func newCSRF(_ *builder, step Step) (pipeline.Filter, error) {
	var settings csrfSettings
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	return csrf.New(step.Id, settings.Origins)
}

// newValidate creates a filter of type validate.
func newValidate(b *builder, step Step) (pipeline.Filter, error) {
	var settings validateSettings
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	if (settings.Schema == nil) == (settings.File == "") {
		return nil, errors.New("schema or file is needed, not both")
	}
	var data []byte
	var err error
	if settings.File != "" {
		data, err = os.ReadFile(settings.File)
	} else {
		data, err = json.Marshal(settings.Schema)
	}
	if err != nil {
		return nil, err
	}
	// The library needs the types that encoding/json creates.
	var schema any
	if err := json.Unmarshal(data, &schema); err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	b.refs.RequestBody = true
	out, err := validate.New(step.Id, schema)
	if err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	return out, nil
}

// newIdempotency creates a filter of type idempotency.
func newIdempotency(b *builder, step Step) (pipeline.Filter, error) {
	settings := idempotencySettings{Header: "Idempotency-Key", Scope: "${header('Authorization')}", TTL: 24 * time.Hour, Lock: time.Minute}
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	if b.config.Store == nil {
		return nil, errors.New("this filter needs a store")
	}
	if !httpguts.ValidHeaderFieldName(settings.Header) {
		return nil, fmt.Errorf("invalid header %q", settings.Header)
	}
	if settings.TTL <= 0 || settings.Lock <= 0 {
		return nil, errors.New("ttl and lock must be positive")
	}
	scope, err := b.template("scope", settings.Scope)
	if err != nil {
		return nil, err
	}
	b.refs.RequestBody = true
	options := &idempotency.Options{Header: http.CanonicalHeaderKey(settings.Header), Scope: scope, Required: settings.Required, TTL: settings.TTL, Lock: settings.Lock, Logger: b.resources.Logger}
	if b.resources.Store == nil {
		// The configuration is only checked.
		return idempotency.New(step.Id, nil, options), nil
	}
	return idempotency.New(step.Id, b.resources.Store.Values(), options), nil
}
