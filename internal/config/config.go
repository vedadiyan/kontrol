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

// Package config reads the configuration of Kontrol from YAML and builds the flows of
// filters that it describes.
package config

import (
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

type (
	// Config is the content of the configuration file.
	Config struct {
		// Listen describes the port for requests.
		Listen Listen `yaml:"listen"`
		// Admin describes the port for probes and metrics.
		Admin Admin `yaml:"admin"`
		// Log describes the log.
		Log Log `yaml:"log"`
		// TrustedProxies lists the networks of proxies whose X-Forwarded headers are
		// used.
		TrustedProxies []string `yaml:"trustedProxies"`
		// BufferBytes is the size up to which bodies are kept in memory.
		BufferBytes int64 `yaml:"bufferBytes"`
		// CacheBytes is the size of the cache for responses.
		CacheBytes int64 `yaml:"cacheBytes"`
		// Shutdown describes how the process ends.
		Shutdown Shutdown `yaml:"shutdown"`
		// Store describes the storage for rollbacks and for what pods share.
		Store *Store `yaml:"store"`
		// Rollback describes how services are rolled back.
		Rollback Rollback `yaml:"rollback"`
		// Reload is the time between checks for a new version of the file. 0 turns them
		// off.
		Reload time.Duration `yaml:"reload"`
		// Proto lists .proto files whose messages can be used.
		Proto Patterns `yaml:"proto"`
		// Middleware lists filters that run before the flow of every route.
		Middleware Flow `yaml:"middleware"`
		// Flows holds flows that can be used by several routes.
		Flows map[string]Flow `yaml:"flows"`
		// Routes lists what happens to requests.
		Routes []Route `yaml:"routes"`

		files []string
	}

	// Listen describes the port for requests.
	Listen struct {
		// Address is the address, such as ":8080".
		Address string `yaml:"address"`
		// TLS turns on HTTPS.
		TLS *ServerTLS `yaml:"tls"`
		// ReadHeaderTimeout limits the time for receiving headers.
		ReadHeaderTimeout time.Duration `yaml:"readHeaderTimeout"`
		// IdleTimeout limits how long an unused connection is kept.
		IdleTimeout time.Duration `yaml:"idleTimeout"`
		// MaxHeaderBytes limits the size of the headers.
		MaxHeaderBytes int `yaml:"maxHeaderBytes"`
		// MaxBodyBytes limits the size of bodies. 0 means no limit.
		MaxBodyBytes int64 `yaml:"maxBodyBytes"`
		// MaxRequests limits the number of requests at the same time. 0 means no limit.
		MaxRequests int `yaml:"maxRequests"`
	}

	// ServerTLS describes the certificates of the server.
	ServerTLS struct {
		// Cert is the path of the certificate.
		Cert string `yaml:"cert"`
		// Key is the path of the private key.
		Key string `yaml:"key"`
		// ClientCA is the path of the certificates that sign clients. If it is set, every
		// client needs a certificate.
		ClientCA string `yaml:"clientCa"`
	}

	// ClientTLS describes the certificates for requests to a service.
	ClientTLS struct {
		// CA is the path of the certificates that sign the service. The default is the
		// certificates of the system.
		CA string `yaml:"ca"`
		// Cert is the path of the certificate of Kontrol.
		Cert string `yaml:"cert"`
		// Key is the path of the private key of Kontrol.
		Key string `yaml:"key"`
		// ServerName is the name in the certificate of the service.
		ServerName string `yaml:"serverName"`
	}

	// Admin describes the port for probes and metrics.
	Admin struct {
		// Address is the address, such as ":9901".
		Address string `yaml:"address"`
	}

	// Log describes the log.
	Log struct {
		// Level is debug, info, warn or error.
		Level string `yaml:"level"`
		// Format is json or text.
		Format string `yaml:"format"`
		// Access writes an entry for every request.
		Access bool `yaml:"access"`
	}

	// Shutdown describes how the process ends.
	Shutdown struct {
		// Delay is the time for which requests are still accepted after SIGTERM.
		Delay time.Duration `yaml:"delay"`
		// Timeout is the time for which running requests can continue.
		Timeout time.Duration `yaml:"timeout"`
	}

	// Rollback describes how services are rolled back after a failure.
	Rollback struct {
		// Attempts is the number of times that a rollback is tried.
		Attempts int `yaml:"attempts"`
		// Interval is the pause after the first attempt. It doubles after each one.
		Interval time.Duration `yaml:"interval"`
		// Lease is the time after which another pod continues the rollbacks of a pod that
		// has ended.
		Lease time.Duration `yaml:"lease"`
		// MaxAge is the time after which a rollback is given up.
		MaxAge time.Duration `yaml:"maxAge"`
	}

	// Store describes a storage outside of the process.
	Store struct {
		// Type is jetstream, redis or memory. The default depends on the URL.
		Type string `yaml:"type"`
		// URL is the address of a server, or of several ones separated by commas.
		URL string `yaml:"url"`
		// User is the name for the server.
		User string `yaml:"user"`
		// Password is the password for the server.
		Password string `yaml:"password"`
		// Token is the token for NATS.
		Token string `yaml:"token"`
		// Credentials is the path of a credentials file for NATS.
		Credentials string `yaml:"credentials"`
		// TLS describes the certificates.
		TLS *ClientTLS `yaml:"tls"`
		// Prefix is the beginning of all names. Applications with the same prefix share
		// their data.
		Prefix string `yaml:"prefix"`
		// Replicas is the number of NATS servers that store the data.
		Replicas int `yaml:"replicas"`
		// EncryptionKey encrypts the data. It has 32 bytes, written in base64.
		EncryptionKey string `yaml:"encryptionKey"`
	}

	// Route describes what happens to requests that match a pattern.
	Route struct {
		// Name is the name in logs and metrics. The default is the first pattern.
		Name string `yaml:"name"`
		// Match lists patterns in the form of http.ServeMux, such as "GET /users/{id}".
		Match Patterns `yaml:"match"`
		// Request is the protobuf type of the body of requests.
		Request string `yaml:"request"`
		// Flow lists the filters.
		Flow Flow `yaml:"flow"`
		// SkipMiddleware leaves out the filters for every route.
		SkipMiddleware bool `yaml:"skipMiddleware"`
	}

	// Patterns is a list that can also be written as a single text.
	Patterns []string

	// Flow is a list of filters. Each one is followed by the next one if it succeeds.
	Flow []Step

	// Step describes a filter.
	Step struct {
		// Type selects the filter.
		Type string
		// Id is the name in logs. The default is the type.
		Id string
		// When is a rule. If it is false, the filter is skipped.
		When string
		// OnFail is the flow for a failure.
		OnFail Flow

		line   int
		fields *yaml.Node
	}
)

// unmarshaler is implemented by types that check their fields themselves.
var unmarshaler = reflect.TypeFor[yaml.Unmarshaler]()

// Default returns the configuration that is used for everything that is not set.
func Default() *Config {
	out := new(Config)
	out.Listen.Address = ":8080"
	out.Listen.ReadHeaderTimeout = 10 * time.Second
	out.Listen.IdleTimeout = 2 * time.Minute
	out.Admin.Address = ":9901"
	out.Log = Log{Level: "info", Format: "json", Access: true}
	out.BufferBytes = 1 << 20
	out.CacheBytes = 64 << 20
	out.Shutdown = Shutdown{Delay: 5 * time.Second, Timeout: 20 * time.Second}
	out.Rollback = Rollback{Attempts: 5, Interval: 200 * time.Millisecond, Lease: 30 * time.Second, MaxAge: 24 * time.Hour}
	out.Reload = 10 * time.Second
	return out
}

// Load reads and checks a file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return out, nil
}

// Parse reads the configuration from YAML. Fields that are not known are errors,
// because a misspelled one would otherwise be ignored.
func Parse(data []byte) (*Config, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	if len(root.Content) == 0 {
		return nil, errors.New("configuration is empty")
	}
	if err := substitute(&root); err != nil {
		return nil, err
	}
	out := Default()
	if err := decode(root.Content[0], out); err != nil {
		return nil, err
	}
	if out.Store != nil {
		out.Store.complete()
	}
	return out, out.validate()
}

// decode decodes a node and rejects fields that are not known. The decoder of the
// yaml package can only do that for text, which would lose the line numbers.
func decode(node *yaml.Node, out any) error {
	if err := node.Decode(out); err != nil {
		return errors.New(strings.TrimPrefix(err.Error(), "yaml: "))
	}
	return checkFields(node, reflect.TypeOf(out))
}

// checkFields returns an error if a node has fields that t does not have.
func checkFields(node *yaml.Node, t reflect.Type) error {
	if t.Implements(unmarshaler) || reflect.PointerTo(t).Implements(unmarshaler) {
		return nil
	}
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	switch t.Kind() {
	case reflect.Pointer:
		{
			return checkFields(node, t.Elem())
		}
	case reflect.Slice, reflect.Map:
		{
			for i, child := range node.Content {
				if node.Kind == yaml.MappingNode && i%2 == 0 {
					continue
				}
				if err := checkFields(child, t.Elem()); err != nil {
					return err
				}
			}
		}
	case reflect.Struct:
		{
			known := make(map[string]reflect.Type)
			collectFields(t, known)
			for i := 0; node.Kind == yaml.MappingNode && i < len(node.Content); i += 2 {
				name := node.Content[i]
				field, ok := known[name.Value]
				if !ok {
					return fmt.Errorf("line %d: unknown field %q, use one of %s", name.Line, name.Value, strings.Join(slices.Sorted(maps.Keys(known)), ", "))
				}
				if err := checkFields(node.Content[i+1], field); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// collectFields adds the names of the fields of t.
func collectFields(t reflect.Type, out map[string]reflect.Type) {
	for i := range t.NumField() {
		field := t.Field(i)
		name, option, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		switch {
		case option == "inline":
			{
				collectFields(field.Type, out)
			}
		case name != "":
			{
				out[name] = field.Type
			}
		}
	}
}

// substitute replaces $(NAME) with an environment variable and $(file:path) with the
// content of a file. This happens after parsing, so a value cannot change the
// structure of the configuration.
func substitute(node *yaml.Node) error {
	for _, child := range node.Content {
		if err := substitute(child); err != nil {
			return err
		}
	}
	if node.Kind != yaml.ScalarNode || !strings.Contains(node.Value, "$(") {
		return nil
	}

	out := new(strings.Builder)
	text := node.Value
	for {
		i := strings.Index(text, "$(")
		if i < 0 {
			break
		}
		if i > 0 && text[i-1] == '$' {
			out.WriteString(text[:i-1])
			out.WriteString("$(")
			text = text[i+2:]
			continue
		}
		end := strings.IndexByte(text[i:], ')')
		if end < 0 {
			return fmt.Errorf("line %d: $( is not closed", node.Line)
		}
		value, err := lookup(text[i+2 : i+end])
		if err != nil {
			return fmt.Errorf("line %d: %w", node.Line, err)
		}
		out.WriteString(text[:i])
		out.WriteString(value)
		text = text[i+end+1:]
	}
	out.WriteString(text)
	if node.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) == 0 {
		// A plain value can be a number or a duration.
		node.Tag = ""
	}
	node.Value = out.String()
	return nil
}

// lookup returns the value of a reference.
func lookup(name string) (string, error) {
	if path, ok := strings.CutPrefix(name, "file:"); ok {
		data, err := os.ReadFile(path)
		return strings.TrimRight(string(data), "\r\n"), err
	}
	value, ok := os.LookupEnv(name)
	if !ok {
		return "", fmt.Errorf("environment variable %s is not set", name)
	}
	return value, nil
}

// UnmarshalYAML reads a list or a single text.
func (p *Patterns) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		*p = Patterns{node.Value}
		return nil
	}
	return node.Decode((*[]string)(p))
}

// UnmarshalYAML reads the fields that all filters have. The others are read when the
// filter is built.
func (s *Step) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: a filter needs a type and its settings", node.Line)
	}
	s.line = node.Line
	s.fields = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for i := 0; i < len(node.Content); i += 2 {
		name, value := node.Content[i], node.Content[i+1]
		var err error
		switch name.Value {
		case "type":
			{
				err = value.Decode(&s.Type)
			}
		case "id":
			{
				err = value.Decode(&s.Id)
			}
		case "when":
			{
				err = value.Decode(&s.When)
				if err == nil && s.When == "" {
					err = fmt.Errorf("line %d: when is empty", name.Line)
				}
			}
		case "onFail":
			{
				err = value.Decode(&s.OnFail)
				if err == nil && len(s.OnFail) == 0 {
					err = fmt.Errorf("line %d: onFail is empty", name.Line)
				}
			}
		default:
			{
				s.fields.Content = append(s.fields.Content, name, value)
			}
		}
		if err != nil {
			return err
		}
	}
	if s.Type == "" {
		return fmt.Errorf("line %d: type is missing", node.Line)
	}
	if s.Id == "" {
		s.Id = s.Type
	}
	return nil
}

// validate returns an error if a value is missing or cannot work.
func (c *Config) validate() error {
	var errs []error
	report := func(ok bool, format string, args ...any) {
		if !ok {
			errs = append(errs, fmt.Errorf(format, args...))
		}
	}
	report(c.Listen.Address != "", "listen.address is missing")
	report(c.Admin.Address != "", "admin.address is missing")
	report(c.Admin.Address != c.Listen.Address, "admin.address must differ from listen.address")
	report(c.Listen.ReadHeaderTimeout > 0, "listen.readHeaderTimeout must be positive")
	report(c.Listen.IdleTimeout > 0, "listen.idleTimeout must be positive")
	report(c.Listen.MaxHeaderBytes >= 0, "listen.maxHeaderBytes must not be negative")
	report(c.Listen.MaxBodyBytes >= 0, "listen.maxBodyBytes must not be negative")
	report(c.Listen.MaxRequests >= 0, "listen.maxRequests must not be negative")
	report(c.BufferBytes > 0, "bufferBytes must be positive")
	report(c.CacheBytes > 0, "cacheBytes must be positive")
	report(c.Shutdown.Delay >= 0, "shutdown.delay must not be negative")
	report(c.Shutdown.Timeout > 0, "shutdown.timeout must be positive")
	report(c.Rollback.Attempts > 0, "rollback.attempts must be positive")
	report(c.Rollback.Interval >= 0, "rollback.interval must not be negative")
	report(c.Rollback.Lease >= 3*time.Second, "rollback.lease must be at least 3s")
	report(c.Rollback.MaxAge > 0, "rollback.maxAge must be positive")
	if c.Store != nil {
		if err := c.Store.validate(); err != nil {
			errs = append(errs, fmt.Errorf("store: %w", err))
		}
	}
	report(c.Reload == 0 || c.Reload >= time.Second, "reload must be 0 or at least 1s")
	if tls := c.Listen.TLS; tls != nil {
		report(tls.Cert != "" && tls.Key != "", "listen.tls needs cert and key")
	}
	if _, err := ParseLevel(c.Log.Level); err != nil {
		errs = append(errs, err)
	}
	report(c.Log.Format == "json" || c.Log.Format == "text", "log.format must be json or text")
	if _, err := c.TrustedNetworks(); err != nil {
		errs = append(errs, err)
	}
	report(len(c.Routes) != 0, "routes is empty")
	return errors.Join(errs...)
}

// TrustedNetworks returns the networks of trusted proxies.
func (c *Config) TrustedNetworks() ([]netip.Prefix, error) {
	return parseNetworks("trustedProxies", c.TrustedProxies)
}

// Files returns the .proto files that Build has read or looked for. If one of them
// changes, the configuration has to be read again.
func (c *Config) Files() []string {
	return c.files
}

// SameProcess returns whether two configurations differ only in what can be changed
// while the process is running.
func (c *Config) SameProcess(other *Config) bool {
	return reflect.DeepEqual(c.Listen, other.Listen) && c.Admin == other.Admin && c.Log == other.Log &&
		c.CacheBytes == other.CacheBytes && reflect.DeepEqual(c.Store, other.Store) && c.Rollback.Lease == other.Rollback.Lease && c.Shutdown == other.Shutdown && c.Reload == other.Reload
}
