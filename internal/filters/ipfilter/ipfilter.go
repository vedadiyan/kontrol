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

// Package ipfilter provides a filter for the address of the client.
package ipfilter

import (
	"context"
	"net/http"
	"net/netip"
	"slices"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (

	// IPFilter fails with status 403 if the address of the client is denied, or if there
	// is a list of allowed ones that does not contain it.
	IPFilter struct {
		pipeline.FilterWrapper
		pipeline.ChainerWrapper
		pipeline.FailerWrapper
		allow []netip.Prefix
		deny  []netip.Prefix
	}
)

// New returns a filter with the given networks.
func New(id string, allow []netip.Prefix, deny []netip.Prefix) *IPFilter {
	filter := new(IPFilter)
	filter.FilterId = id
	filter.Handler(filter.do)
	filter.ChainerWrapper.Filter = filter
	filter.FailerWrapper.Filter = filter
	filter.allow = allow
	filter.deny = deny
	return filter
}

// do checks the address.
func (f *IPFilter) do(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) error {
	text := pipeline.StateFrom(ctx).ClientIP
	address, err := netip.ParseAddr(text)
	address = address.Unmap().WithZone("")
	if err != nil || contains(f.deny, address) || len(f.allow) != 0 && !contains(f.allow, address) {
		return f.HandleError(ctx, responseNode, request, pipeline.NewStatusError(http.StatusForbidden, "address %q is not allowed", text))
	}
	return f.HandleNext(ctx, responseNode, request)
}

// contains returns whether one of the networks contains an address.
func contains(networks []netip.Prefix, address netip.Addr) bool {
	return slices.ContainsFunc(networks, func(network netip.Prefix) bool { return network.Contains(address) })
}
