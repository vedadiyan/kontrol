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
	"crypto/tls"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/vedadiyan/kontrol/internal/config"
)

type (
	// certificates holds the certificates of the server. It reads the files again after
	// they were changed.
	certificates struct {
		settings *config.ServerTLS
		logger   *slog.Logger

		mut     sync.Mutex
		current *tls.Config
		version [3]time.Time
		checked time.Time
	}
)

// checkInterval is the time between checks for new certificates.
const checkInterval = 10 * time.Second

// newCertificates reads the certificates for the first time.
func newCertificates(settings *config.ServerTLS, logger *slog.Logger) (*certificates, error) {
	out := &certificates{settings: settings, logger: logger}
	out.version = out.versions()
	out.checked = time.Now()
	current, err := out.load()
	if err != nil {
		return nil, err
	}
	out.current = current
	return out, nil
}

// config returns the settings for a new connection. If new files cannot be read, the
// old certificates stay in use.
func (c *certificates) config(*tls.ClientHelloInfo) (*tls.Config, error) {
	c.mut.Lock()
	defer c.mut.Unlock()
	if time.Since(c.checked) < checkInterval {
		return c.current, nil
	}
	c.checked = time.Now()
	version := c.versions()
	if version == c.version {
		return c.current, nil
	}
	next, err := c.load()
	if err != nil {
		c.logger.Error("new certificates cannot be used", "error", err)
		return c.current, nil
	}
	c.logger.Info("certificates were read again")
	c.current, c.version = next, version
	return c.current, nil
}

// versions returns the times at which the files were changed.
func (c *certificates) versions() [3]time.Time {
	var out [3]time.Time
	for i, path := range []string{c.settings.Cert, c.settings.Key, c.settings.ClientCA} {
		if info, err := os.Stat(path); err == nil {
			out[i] = info.ModTime()
		}
	}
	return out
}

// load reads the files.
func (c *certificates) load() (*tls.Config, error) {
	certificate, err := tls.LoadX509KeyPair(c.settings.Cert, c.settings.Key)
	if err != nil {
		return nil, err
	}
	out := &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}, Certificates: []tls.Certificate{certificate}}
	if c.settings.ClientCA != "" {
		pool, err := config.ReadCertPool(c.settings.ClientCA)
		if err != nil {
			return nil, err
		}
		out.ClientCAs = pool
		out.ClientAuth = tls.RequireAndVerifyClientCert
	}
	return out, nil
}
