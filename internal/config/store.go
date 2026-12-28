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
	"crypto/tls"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/vedadiyan/kontrol/internal/store"
	"github.com/vedadiyan/kontrol/internal/store/jetstream"
	"github.com/vedadiyan/kontrol/internal/store/redis"
)

// storePrefix describes the names that NATS allows for buckets.
var storePrefix = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// complete sets what is missing.
func (s *Store) complete() {
	if s.Type == "" {
		switch scheme, _, _ := strings.Cut(s.URL, "://"); scheme {
		case "redis", "rediss":
			{
				s.Type = "redis"
			}
		default:
			{
				s.Type = "jetstream"
			}
		}
	}
	if s.Prefix == "" {
		s.Prefix = "kontrol"
	}
	if s.Replicas == 0 {
		s.Replicas = 1
	}
}

// validate returns an error if a value is missing or cannot work.
func (s *Store) validate() error {
	switch {
	case s.Type != "jetstream" && s.Type != "redis" && s.Type != "memory":
		{
			return fmt.Errorf("unknown type %q, use jetstream, redis or memory", s.Type)
		}
	case s.URL == "" && s.Type != "memory":
		{
			return errors.New("url is missing")
		}
	case !storePrefix.MatchString(s.Prefix):
		{
			return fmt.Errorf("prefix %q must only contain letters, digits, - and _", s.Prefix)
		}
	case s.Replicas < 1 || s.Replicas > 5:
		{
			return errors.New("replicas must be between 1 and 5")
		}
	}
	if s.EncryptionKey != "" {
		if _, err := store.NewSealed(nil, s.EncryptionKey); err != nil {
			return fmt.Errorf("encryptionKey: %w", err)
		}
	}
	return nil
}

// IsShared returns whether pods share the storage, and whether it still exists after
// they have ended.
func (s *Store) IsShared() bool {
	return s != nil && s.Type != "memory"
}

// OpenStore returns the storage, or nil if there is none. The connection is opened
// when it is used for the first time.
func (c *Config) OpenStore() (store.Store, error) {
	settings := c.Store
	if settings == nil {
		return nil, nil
	}
	var out store.Store
	var config *tls.Config
	var err error
	if settings.TLS != nil {
		if config, err = settings.TLS.config(); err != nil {
			return nil, fmt.Errorf("store: tls: %w", err)
		}
	}
	switch settings.Type {
	case "memory":
		{
			out = store.NewMemory(c.Rollback.Lease)
		}
	case "redis":
		{
			out, err = redis.New(settings.URL, settings.User, settings.Password, config, settings.Prefix, c.Rollback.Lease)
		}
	default:
		{
			var opts []nats.Option
			if opts, err = natsOptions(settings.User, settings.Password, settings.Token, settings.Credentials, config); err == nil {
				out = jetstream.New(settings.URL, jetstream.Options{Prefix: settings.Prefix, Replicas: settings.Replicas, Lease: c.Rollback.Lease, CacheBytes: c.CacheBytes}, opts...)
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	if settings.EncryptionKey != "" {
		return store.NewSealed(out, settings.EncryptionKey)
	}
	return out, nil
}
