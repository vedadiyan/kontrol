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
	"cmp"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"go.yaml.in/yaml/v3"
	"golang.org/x/net/http/httpguts"

	"github.com/vedadiyan/kontrol/internal/filters/background"
	"github.com/vedadiyan/kontrol/internal/filters/cache"
	"github.com/vedadiyan/kontrol/internal/filters/fail"
	_grpc "github.com/vedadiyan/kontrol/internal/filters/grpc"
	_http "github.com/vedadiyan/kontrol/internal/filters/http"
	"github.com/vedadiyan/kontrol/internal/filters/inject"
	"github.com/vedadiyan/kontrol/internal/filters/inspector"
	"github.com/vedadiyan/kontrol/internal/filters/log"
	_nats "github.com/vedadiyan/kontrol/internal/filters/nats"
	"github.com/vedadiyan/kontrol/internal/filters/parallel"
	"github.com/vedadiyan/kontrol/internal/filters/ratelimit"
	"github.com/vedadiyan/kontrol/internal/filters/retry"
	"github.com/vedadiyan/kontrol/internal/filters/rollback"
	"github.com/vedadiyan/kontrol/internal/filters/service"
	"github.com/vedadiyan/kontrol/internal/filters/term"
	"github.com/vedadiyan/kontrol/internal/filters/transform"
	"github.com/vedadiyan/kontrol/internal/filters/vars"
	"github.com/vedadiyan/kontrol/internal/filters/websocket"
	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/protobuf"
	"github.com/vedadiyan/kontrol/internal/rule"
)

type (
	// statuses is a list of statuses.
	statuses [maxStatus + 1]bool

	// successes has the statuses that are a success. Every other one is a failure.
	successes struct{ statuses *statuses }

	// failureList has the statuses that are a failure.
	failureList struct{ statuses *statuses }

	// statusMap has the statuses to use instead of others, for single ones and for
	// classes such as 5xx.
	statusMap struct {
		single [maxStatus + 1]int
		class  [maxStatus + 1]int
	}

	// rollbackTypes finds the types of answers for rollbacks.
	rollbackTypes struct{ registry *protobuf.Registry }

	// flowSettings are the fields of flow.
	flowSettings struct {
		// Use is the name of the flow.
		Use string `yaml:"use"`
	}

	// callSettings are the fields of all filters that call a service.
	callSettings struct {
		// Method replaces the method.
		Method string `yaml:"method"`
		// Timeout limits the time for the answer.
		Timeout time.Duration `yaml:"timeout"`
		// SendBody sends the body of the request. This is always the case for a
		// forwarded one.
		SendBody bool `yaml:"sendBody"`
		// Body replaces the body for this call.
		Body any `yaml:"body"`
		// Request is the protobuf type of the body that the service expects.
		Request string `yaml:"request"`
		// Response is the protobuf type of the answer.
		Response string `yaml:"response"`
		// Encoding is the format of the service, protobuf or json.
		Encoding string `yaml:"encoding"`
		// IgnoreUnknown leaves out JSON fields that Request does not have.
		IgnoreUnknown bool `yaml:"ignoreUnknown"`
		// Headers replaces headers for this call.
		Headers map[string]string `yaml:"headers"`
		// FailOn lists the statuses that count as a failure, such as 404 and 5xx.
		FailOn []string `yaml:"failOn"`
		// SucceedOn lists the statuses that count as a success instead.
		SucceedOn []string `yaml:"succeedOn"`
		// MapStatus replaces the status of the answer. The name "none" stands for a failure
		// without an answer.
		MapStatus map[string]int `yaml:"mapStatus"`
		// Vars are variables that are set after a success.
		Vars map[string]any `yaml:"vars"`
		// Rollback is the flow that undoes the call if the request fails later.
		Rollback Flow `yaml:"rollback"`
		// RollbackUnknown also uses the rollback if there was no answer.
		RollbackUnknown bool `yaml:"rollbackUnknown"`
		// CircuitBreaker stops calls to a service that is broken.
		CircuitBreaker *breakerSettings `yaml:"circuitBreaker"`
		// TLS describes the certificates.
		TLS *ClientTLS `yaml:"tls"`
	}

	// breakerSettings describes when a service is not called any more.
	breakerSettings struct {
		// Failures is the number of failures in a row.
		Failures int `yaml:"failures"`
		// Pause is the time without calls.
		Pause time.Duration `yaml:"pause"`
	}

	// corsSettings are the fields of cors.
	corsSettings struct {
		// Origins lists the websites.
		Origins []string `yaml:"origins"`
		// Methods lists the methods.
		Methods []string `yaml:"methods"`
		// Headers lists the headers of requests.
		Headers []string `yaml:"headers"`
		// Expose lists the headers of responses.
		Expose []string `yaml:"expose"`
		// Credentials allows cookies.
		Credentials bool `yaml:"credentials"`
		// MaxAge is the time for which a browser remembers this.
		MaxAge time.Duration `yaml:"maxAge"`
	}

	// ipFilterSettings are the fields of ipFilter.
	ipFilterSettings struct {
		// Allow lists the networks that are allowed.
		Allow []string `yaml:"allow"`
		// Deny lists the networks that are denied.
		Deny []string `yaml:"deny"`
	}

	// requestIDSettings are the fields of requestId.
	requestIDSettings struct {
		// Header is the header with the ID.
		Header string `yaml:"header"`
		// Trust keeps the ID of the client.
		Trust bool `yaml:"trust"`
	}

	// concurrencySettings are the fields of concurrency.
	concurrencySettings struct {
		// Max is the number of requests at the same time.
		Max int `yaml:"max"`
		// Wait is the time for which others wait.
		Wait time.Duration `yaml:"wait"`
	}

	// timeoutSettings are the fields of timeout.
	timeoutSettings struct {
		// After is the limit.
		After time.Duration `yaml:"after"`
	}

	// bodyLimitSettings are the fields of bodyLimit.
	bodyLimitSettings struct {
		// Max is the number of bytes.
		Max int64 `yaml:"max"`
	}

	// secureHeadersSettings are the fields of secureHeaders.
	secureHeadersSettings struct {
		// Set replaces headers. An empty value leaves one out.
		Set map[string]string `yaml:"set"`
	}

	// csrfSettings are the fields of csrf.
	csrfSettings struct {
		// Origins lists other websites that are trusted.
		Origins []string `yaml:"origins"`
	}

	// validateSettings are the fields of validate.
	validateSettings struct {
		// Schema is the JSON schema.
		Schema any `yaml:"schema"`
		// File is the path of a file with the schema.
		File string `yaml:"file"`
	}

	// idempotencySettings are the fields of idempotency.
	idempotencySettings struct {
		// Header is the header with the key.
		Header string `yaml:"header"`
		// Scope separates the keys of users.
		Scope string `yaml:"scope"`
		// Required refuses requests without a key.
		Required bool `yaml:"required"`
		// TTL is the time for which a response is kept.
		TTL time.Duration `yaml:"ttl"`
		// Lock is the time after which an unfinished request is forgotten.
		Lock time.Duration `yaml:"lock"`
	}

	// httpSettings are the fields of http and proxy.
	httpSettings struct {
		callSettings `yaml:",inline"`
		// URL is the address of the service.
		URL string `yaml:"url"`
		// PreserveHost sends the host of the request. The default is true for proxy.
		PreserveHost *bool `yaml:"preserveHost"`
		// HTTP2 uses only HTTP/2, also without TLS.
		HTTP2 bool `yaml:"http2"`
	}

	// natsSettings are the fields of nats.
	natsSettings struct {
		callSettings `yaml:",inline"`
		// Forward sends the answer to the client.
		Forward bool `yaml:"forward"`
		// URL is the address of a server, or of several ones separated by commas.
		URL string `yaml:"url"`
		// Subject is the subject. The default is the path, with dots for slashes.
		Subject string `yaml:"subject"`
		// Mode is request, publish or jetstream.
		Mode string `yaml:"mode"`
		// User is the name for the server.
		User string `yaml:"user"`
		// Password is the password for the server.
		Password string `yaml:"password"`
		// Token is the token for the server.
		Token string `yaml:"token"`
		// Credentials is the path of a credentials file.
		Credentials string `yaml:"credentials"`
	}

	// websocketSettings are the fields of websocket.
	websocketSettings struct {
		callSettings `yaml:",inline"`
		// Forward sends the answer to the client.
		Forward bool `yaml:"forward"`
		// URL is the address of the service.
		URL string `yaml:"url"`
		// Format is raw or vapor.
		Format string `yaml:"format"`
		// Subject is the subject for vapor. The default is the path.
		Subject string `yaml:"subject"`
	}

	// grpcSettings are the fields of grpc.
	grpcSettings struct {
		callSettings `yaml:",inline"`
		// Forward sends the answer to the client.
		Forward bool `yaml:"forward"`
		// Address is the host and the port.
		Address string `yaml:"address"`
		// Call is the method, such as auth.v1.Auth/Check.
		Call string `yaml:"call"`
		// Proto is the path of a .proto file with the service.
		Proto string `yaml:"proto"`
	}

	// inspectorSettings are the fields of inspector.
	inspectorSettings struct {
		// Rule is the expression that must be true.
		Rule string `yaml:"rule"`
		// Status is the status for clients.
		Status int `yaml:"status"`
	}

	// injectSettings are the fields of inject.
	injectSettings struct {
		// Message is the protobuf type of Body.
		Message string `yaml:"message"`
		// Status replaces the status.
		Status int `yaml:"status"`
		// Body replaces the body.
		Body any `yaml:"body"`
		// Headers replaces headers.
		Headers map[string]string `yaml:"headers"`
		// Trailers replaces the trailers.
		Trailers map[string]string `yaml:"trailers"`
	}

	// retrySettings are the fields of retry.
	retrySettings struct {
		// Max is the number of attempts after the first one.
		Max int `yaml:"max"`
		// Interval is the first pause.
		Interval time.Duration `yaml:"interval"`
		// MaxInterval is the longest pause.
		MaxInterval time.Duration `yaml:"maxInterval"`
		// Methods lists the methods that are repeated.
		Methods []string `yaml:"methods"`
	}

	// cacheSettings are the fields of cache.
	cacheSettings struct {
		// Action is get or set.
		Action string `yaml:"action"`
		// Key is the name of the entry.
		Key string `yaml:"key"`
		// TTL is the time for which the entry is kept.
		TTL time.Duration `yaml:"ttl"`
		// Shared uses the storage of all pods.
		Shared bool `yaml:"shared"`
	}

	// logSettings are the fields of log.
	logSettings struct {
		// Message is the text.
		Message string `yaml:"message"`
		// Level is debug, info, warn or error.
		Level string `yaml:"level"`
	}

	// backgroundSettings are the fields of background.
	backgroundSettings struct {
		// Flow lists the filters that run in the background.
		Flow Flow `yaml:"flow"`
	}

	// headerSettings describes changes to headers.
	headerSettings struct {
		// Remove lists headers to remove. A name can end with an asterisk.
		Remove []string `yaml:"remove"`
		// Set replaces headers.
		Set map[string]string `yaml:"set"`
		// Add adds values.
		Add map[string]string `yaml:"add"`
	}

	// fieldSettings describes changes to a JSON object.
	fieldSettings struct {
		// Rename moves fields.
		Rename map[string]string `yaml:"rename"`
		// Remove lists the fields to remove.
		Remove []string `yaml:"remove"`
		// Set replaces fields.
		Set map[string]any `yaml:"set"`
	}

	// transformSettings are the fields of transform.
	transformSettings struct {
		// Request changes the request.
		Request *requestSettings `yaml:"request"`
		// Response changes the response.
		Response *responseSettings `yaml:"response"`
	}

	// requestSettings describes changes to the request.
	requestSettings struct {
		// Method replaces the method.
		Method string `yaml:"method"`
		// Path replaces the path.
		Path string `yaml:"path"`
		// Query replaces parameters.
		Query map[string]string `yaml:"query"`
		// Headers changes headers.
		Headers headerSettings `yaml:"headers"`
		// Body replaces the body.
		Body any `yaml:"body"`
		// Message is the protobuf type of Body.
		Message string `yaml:"message"`
		// Fields changes the JSON in the body.
		Fields *fieldSettings `yaml:"fields"`
	}

	// responseSettings describes changes to the response.
	responseSettings struct {
		// Status replaces the status.
		Status int `yaml:"status"`
		// Headers changes headers.
		Headers headerSettings `yaml:"headers"`
		// Body replaces the body.
		Body any `yaml:"body"`
		// Message is the protobuf type of Body.
		Message string `yaml:"message"`
		// Fields changes the JSON in the body.
		Fields *fieldSettings `yaml:"fields"`
	}

	// parallelSettings are the fields of parallel.
	parallelSettings struct {
		// Flows lists the flows.
		Flows []Flow `yaml:"flows"`
	}

	// varsSettings are the fields of vars.
	varsSettings struct {
		// Set lists the variables.
		Set map[string]any `yaml:"set"`
	}

	// rateLimitSettings are the fields of rateLimit.
	rateLimitSettings struct {
		// Key selects who shares a limit.
		Key string `yaml:"key"`
		// Requests is the number of requests for every interval.
		Requests int `yaml:"requests"`
		// Per is the interval.
		Per time.Duration `yaml:"per"`
		// Burst is the number of requests at once.
		Burst int `yaml:"burst"`
		// MaxKeys is the number of keys in memory.
		MaxKeys int `yaml:"maxKeys"`
		// Shared counts the requests of all pods together.
		Shared bool `yaml:"shared"`
	}

	// noSettings is used for filters without fields.
	noSettings struct{}
)

// DefaultTimeout is the timeout for requests to services.
const DefaultTimeout = 15 * time.Second

// filters maps the types to the functions that create a filter. It is filled by
// init, because background flows use it again.
var filters map[string]func(*builder, Step) (pipeline.Filter, error)

// init fills filters.
func init() {
	filters = map[string]func(*builder, Step) (pipeline.Filter, error){
		"background":    newBackground,
		"bodyLimit":     newBodyLimit,
		"cache":         newCache,
		"compress":      newCompress,
		"concurrency":   newConcurrency,
		"cors":          newCORS,
		"csrf":          newCSRF,
		"fail":          newFail,
		"grpc":          newGRPC,
		"http":          newHTTP,
		"idempotency":   newIdempotency,
		"inject":        newInject,
		"inspector":     newInspector,
		"ipFilter":      newIPFilter,
		"log":           newLog,
		"nats":          newNATS,
		"parallel":      newParallel,
		"proxy":         newHTTP,
		"rateLimit":     newRateLimit,
		"requestId":     newRequestID,
		"retry":         newRetry,
		"rollback":      newRollback,
		"secureHeaders": newSecureHeaders,
		"term":          newTerm,
		"timeout":       newTimeout,
		"transform":     newTransform,
		"validate":      newValidate,
		"vars":          newVars,
		"websocket":     newWebSocket,
	}
}

// filterTypes returns the types that can be used in a flow.
func filterTypes() []string {
	return append(slices.Sorted(maps.Keys(filters)), "flow")
}

// call checks the fields that all calls have.
func (b *builder) call(step Step, settings callSettings, forward bool) (*service.Options, error) {
	out := new(service.Options)
	out.Forward = forward
	out.SendBody = forward || settings.SendBody
	out.RollbackUnknown = settings.RollbackUnknown
	out.Timeout = settings.Timeout
	if out.Timeout == 0 {
		out.Timeout = DefaultTimeout
	}
	if out.Timeout < 0 {
		return nil, errors.New("timeout must be positive")
	}
	if settings.Method != "" && !httpguts.ValidHeaderFieldName(settings.Method) {
		return nil, fmt.Errorf("invalid method %q", settings.Method)
	}
	out.Method = strings.ToUpper(settings.Method)
	if settings.SendBody && settings.Body != nil {
		return nil, errors.New("use sendBody or body, not both")
	}
	if out.SendBody && settings.Body == nil {
		b.bodies++
	}

	var err error
	if settings.Body != nil {
		if out.Body, err = b.value("body", settings.Body); err != nil {
			return nil, err
		}
	}
	if err := checkNames(settings.Headers); err != nil {
		return nil, err
	}
	if out.Headers, err = b.templates("headers", settings.Headers); err != nil {
		return nil, err
	}
	if out.Vars, err = b.vars("vars", settings.Vars); err != nil {
		return nil, err
	}

	if out.FailOn, err = failures(settings, forward); err != nil {
		return nil, err
	}
	if out.MapStatus, err = parseStatusMap(settings.MapStatus, out.FailOn); err != nil {
		return nil, err
	}
	if settings.Request != "" && settings.Body == nil && !out.SendBody {
		return nil, errors.New("request is the type of the body, so it needs body or sendBody")
	}
	if out.Request, err = b.typed("request", settings.Request, settings.Body); err != nil {
		return nil, err
	}
	switch settings.Encoding {
	case "", "protobuf":
		{
		}
	case "json":
		{
			out.JSON = true
		}
	default:
		{
			return nil, fmt.Errorf("unknown encoding %q, use protobuf or json", settings.Encoding)
		}
	}
	out.IgnoreUnknown = settings.IgnoreUnknown
	if settings.Encoding != "" && settings.Request == "" && settings.Response == "" {
		return nil, errors.New("encoding needs a request or a response")
	}
	if out.Response, err = b.message("response", settings.Response); err != nil {
		return nil, err
	}

	if breaker := settings.CircuitBreaker; breaker != nil {
		if breaker.Failures < 1 || breaker.Pause <= 0 {
			return nil, errors.New("circuitBreaker needs positive failures and pause")
		}
		out.Breaker = service.NewBreaker(breaker.Failures, breaker.Pause)
	}
	if settings.Rollback == nil {
		if settings.RollbackUnknown {
			return nil, errors.New("rollbackUnknown needs a rollback")
		}
		return out, nil
	}
	out.Rollback, err = b.rollback(step, settings.Rollback)
	return out, err
}

// failures returns which statuses are a failure.
func failures(settings callSettings, forward bool) (service.StatusCheck, error) {
	switch {
	case settings.FailOn != nil && settings.SucceedOn != nil:
		{
			return nil, errors.New("use failOn or succeedOn, not both")
		}
	case settings.SucceedOn != nil:
		{
			succeeds, err := parseStatuses("succeedOn", settings.SucceedOn)
			if err != nil {
				return nil, err
			}
			return &successes{statuses: succeeds}, nil
		}
	case settings.FailOn != nil || forward:
		{
			failOn := settings.FailOn
			if failOn == nil {
				failOn = []string{"502", "503", "504"}
			}
			fails, err := parseStatuses("failOn", failOn)
			if err != nil {
				return nil, err
			}
			return &failureList{statuses: fails}, nil
		}
	default:
		{
			return service.Successful{}, nil
		}
	}
}

// rollback creates the flow of a rollback. The body of the request is gone at that
// time, so a rollback cannot use it.
func (b *builder) rollback(step Step, flow Flow) (*pipeline.Rollback, error) {
	if b.config.Store == nil {
		return nil, errors.New("rollback needs a store with jetstream or redis, or with type memory if rollbacks can be lost")
	}
	bodies, refs, inside := b.bodies, b.refs, b.inRollback
	b.bodies, b.refs, b.inRollback = 0, rule.Refs{}, true
	built, err := b.flow(flow, false)
	usesBody, own := b.bodies > 0 || b.refs.RequestBody, b.refs
	b.bodies, b.refs, b.inRollback = bodies, refs, inside
	if err == nil && usesBody {
		err = errors.New("the body of the request cannot be used, store what is needed in vars")
	}
	if err != nil {
		return nil, fmt.Errorf("rollback: %w", err)
	}
	b.refs.Add(own)

	out := &pipeline.Rollback{Key: b.route + "/" + step.Id, Flow: built, Body: own.ResponseBody, Services: own.Services, Vars: own.Vars, AllVars: own.AllVars}
	out.Types = &rollbackTypes{registry: b.built.types}
	if b.built.Rollbacks[out.Key] != nil && b.config.Store.IsShared() {
		return nil, fmt.Errorf("two filters with a rollback have the id %q in this route, but another pod has to find the right one", step.Id)
	}
	b.built.Rollbacks[out.Key] = out
	return out, nil
}

// needsStore returns an error if there is no storage that pods share.
func (b *builder) needsStore() error {
	if !b.config.Store.IsShared() {
		return errors.New("shared needs a store with jetstream or redis")
	}
	return nil
}

// newHTTP creates a filter of type http and proxy.
func newHTTP(b *builder, step Step) (pipeline.Filter, error) {
	var settings httpSettings
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	target, err := parseURL("url", settings.URL, "http", "https")
	if err != nil {
		return nil, err
	}
	forward := step.Type == "proxy"
	call, err := b.call(step, settings.callSettings, forward)
	if err != nil {
		return nil, err
	}
	transport, err := b.transport(settings.TLS, settings.HTTP2)
	if err != nil {
		return nil, err
	}
	opts := []_http.Option{_http.WithOptions(*call), _http.WithTransport(transport), _http.WithIdentity(&b.refs.ResponseBody)}
	if settings.PreserveHost == nil && forward || settings.PreserveHost != nil && *settings.PreserveHost {
		opts = append(opts, _http.WithPreserveHost())
	}
	return _http.New(step.Id, target, opts...), nil
}

// newNATS creates a filter of type nats.
func newNATS(b *builder, step Step) (pipeline.Filter, error) {
	settings := natsSettings{Mode: "request"}
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	if settings.URL == "" {
		return nil, errors.New("url is missing")
	}
	mode, err := _nats.ParseMode(settings.Mode)
	if err != nil {
		return nil, err
	}
	subject, err := b.subject(settings.Subject, settings.Forward)
	if err != nil {
		return nil, err
	}
	if settings.Response != "" && mode != _nats.NATS_REQUEST {
		return nil, errors.New("only the mode request has a response")
	}
	call, err := b.call(step, settings.callSettings, settings.Forward)
	if err != nil {
		return nil, err
	}
	conn, err := b.nats(&settings)
	if err != nil {
		return nil, err
	}
	return service.New(step.Id, _nats.New(conn, mode, subject), call), nil
}

// nats returns the connection to a server. Filters with the same settings share it.
func (b *builder) nats(settings *natsSettings) (*_nats.Conn, error) {
	key := fmt.Sprintf("%q %q %q %q %q", settings.URL, settings.User, settings.Password, settings.Token, settings.Credentials)
	if settings.TLS != nil {
		key += fmt.Sprintf(" %q", *settings.TLS)
	}
	if conn, ok := b.built.nats[key]; ok {
		return conn, nil
	}
	var config *tls.Config
	if settings.TLS != nil {
		var err error
		if config, err = settings.TLS.config(); err != nil {
			return nil, fmt.Errorf("tls: %w", err)
		}
	}
	opts, err := natsOptions(settings.User, settings.Password, settings.Token, settings.Credentials, config)
	if err != nil {
		return nil, err
	}
	out := _nats.NewConn(settings.URL, opts...)
	b.built.nats[key] = out
	b.built.closers = append(b.built.closers, out.Close)
	return out, nil
}

// natsOptions returns the options for a connection to NATS. All of them can be empty.
func natsOptions(user string, password string, token string, credentials string, config *tls.Config) ([]nats.Option, error) {
	var out []nats.Option
	if user != "" {
		out = append(out, nats.UserInfo(user, password))
	}
	if token != "" {
		out = append(out, nats.Token(token))
	}
	if credentials != "" {
		if _, err := os.Stat(credentials); err != nil {
			return nil, err
		}
		out = append(out, nats.UserCredentials(credentials))
	}
	if config != nil {
		out = append(out, nats.Secure(config))
	}
	return out, nil
}

// subject checks a subject. Only a forwarded request can use its path instead.
func (b *builder) subject(text string, forward bool) (*rule.Template, error) {
	if text == "" {
		if !forward {
			return nil, errors.New("subject is missing")
		}
		return nil, nil
	}
	return b.template("subject", text)
}

// newWebSocket creates a filter of type websocket.
func newWebSocket(b *builder, step Step) (pipeline.Filter, error) {
	settings := websocketSettings{Format: "raw"}
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	target, err := parseURL("url", settings.URL, "ws", "wss")
	if err != nil {
		return nil, err
	}
	call, err := b.call(step, settings.callSettings, settings.Forward)
	if err != nil {
		return nil, err
	}
	var config *tls.Config
	if settings.TLS != nil {
		if config, err = settings.TLS.config(); err != nil {
			return nil, fmt.Errorf("tls: %w", err)
		}
	}
	switch settings.Format {
	case "raw":
		{
			if settings.Subject != "" {
				return nil, errors.New("only the format vapor has a subject")
			}
			return service.New(step.Id, websocket.New(target, config, b.config.BufferBytes), call), nil
		}
	case "vapor":
		{
			subject, err := b.subject(settings.Subject, settings.Forward)
			if err != nil {
				return nil, err
			}
			return service.New(step.Id, websocket.NewVapor(target, config, b.config.BufferBytes, subject), call), nil
		}
	default:
		{
			return nil, fmt.Errorf("unknown format %q, use raw or vapor", settings.Format)
		}
	}
}

// newGRPC creates a filter of type grpc.
func newGRPC(b *builder, step Step) (pipeline.Filter, error) {
	var settings grpcSettings
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	if _, _, err := net.SplitHostPort(settings.Address); err != nil {
		return nil, fmt.Errorf("address must have a host and a port: %w", err)
	}
	if settings.Request != "" || settings.Response != "" || settings.Encoding != "" {
		return nil, errors.New("request and response are known from the method, use proto")
	}
	call, err := b.call(step, settings.callSettings, settings.Forward)
	if err != nil {
		return nil, err
	}
	if settings.Proto != "" {
		if err := b.built.types.Load(settings.Proto); err != nil {
			return nil, err
		}
	}
	var config *tls.Config
	if settings.TLS != nil {
		if config, err = settings.TLS.config(); err != nil {
			return nil, fmt.Errorf("tls: %w", err)
		}
	}
	conn, err := _grpc.NewConn(settings.Address, config, b.config.BufferBytes)
	if err != nil {
		return nil, err
	}
	b.built.closers = append(b.built.closers, func() { _ = conn.Close() })
	caller, err := _grpc.New(conn, settings.Call, b.built.types)
	if err != nil {
		return nil, err
	}
	if in, out := caller.Types(); in != nil {
		if err := in.Check(settings.Body, rule.EachValue); err != nil {
			return nil, fmt.Errorf("body: %w", err)
		}
		if settings.Body == nil && call.SendBody {
			call.Request = in
		}
		// The caller returns JSON, but the client can use protobuf.
		call.Response = out
	}
	return service.New(step.Id, caller, call), nil
}

// newInspector creates a filter of type inspector.
func newInspector(b *builder, step Step) (pipeline.Filter, error) {
	settings := inspectorSettings{Status: http.StatusForbidden}
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	if _, err := b.rule("rule", settings.Rule); err != nil {
		return nil, err
	}
	if err := checkStatus(settings.Status); err != nil {
		return nil, err
	}
	return inspector.New(step.Id, settings.Rule, inspector.WithStatus(settings.Status))
}

// newInject creates a filter of type inject.
func newInject(b *builder, step Step) (pipeline.Filter, error) {
	var settings injectSettings
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	var opts []inject.Option
	if settings.Status != 0 {
		if err := checkStatus(settings.Status); err != nil {
			return nil, err
		}
		opts = append(opts, inject.WithStatusCode(settings.Status))
	}
	if settings.Body != nil {
		body, err := b.value("body", settings.Body)
		if err != nil {
			return nil, err
		}
		message, err := b.typed("message", settings.Message, settings.Body)
		if err != nil {
			return nil, err
		}
		opts = append(opts, inject.WithBody(body), inject.WithMessage(message))
	} else if settings.Message != "" {
		return nil, errors.New("message is the type of body, so it needs one")
	}
	if err := checkNames(settings.Headers, settings.Trailers); err != nil {
		return nil, err
	}
	values, err := b.templates("headers", settings.Headers)
	if err != nil {
		return nil, err
	}
	opts = append(opts, inject.WithHeaders(values))
	if settings.Trailers != nil {
		trailers := make(http.Header)
		for name, value := range settings.Trailers {
			trailers.Set(name, value)
		}
		opts = append(opts, inject.WithTrailers(trailers))
	}
	return inject.New(step.Id, opts...), nil
}

// newRetry creates a filter of type retry.
func newRetry(b *builder, step Step) (pipeline.Filter, error) {
	settings := retrySettings{Max: 2, Interval: 100 * time.Millisecond, MaxInterval: 2 * time.Second, Methods: retry.DefaultMethods}
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	if settings.Max < 1 || settings.Interval < 0 || settings.MaxInterval < 0 || len(settings.Methods) == 0 {
		return nil, errors.New("max must be at least 1, intervals must not be negative, and methods must not be empty")
	}
	for i := range settings.Methods {
		settings.Methods[i] = strings.ToUpper(settings.Methods[i])
	}
	if b.inRollback && !hasField(step.fields, "methods") {
		// The method is the one of the request that has failed, which says nothing about
		// a rollback.
		settings.Methods = nil
	}
	b.retries++
	return retry.New(step.Id, settings.Interval, settings.Max, retry.WithBackoff(settings.MaxInterval), retry.WithMethods(settings.Methods...)), nil
}

// newCache creates a filter of type cache.
func newCache(b *builder, step Step) (pipeline.Filter, error) {
	settings := cacheSettings{TTL: cache.DefaultTTL}
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	types := map[string]cache.CacheType{"get": cache.CACHE_GET, "set": cache.CACHE_SET}
	cacheType, ok := types[settings.Action]
	if !ok {
		return nil, fmt.Errorf("unknown action %q, use get or set", settings.Action)
	}
	if settings.TTL <= 0 {
		return nil, errors.New("ttl must be positive")
	}
	if settings.Key == "" {
		return nil, errors.New("key is missing")
	}
	key, err := b.template("key", settings.Key)
	if err != nil {
		return nil, err
	}
	target := b.resources.Cache
	if settings.Shared {
		if err := b.needsStore(); err != nil {
			return nil, err
		}
		if b.resources.Store != nil {
			target = cache.NewShared(b.resources.Store.Values(), b.resources.Logger)
		}
	}
	// A compressed response would also be sent to clients that cannot read it.
	b.refs.ResponseBody = true
	return cache.New(step.Id, cacheType, key, target, cache.WithTTL(settings.TTL)), nil
}

// newLog creates a filter of type log.
func newLog(b *builder, step Step) (pipeline.Filter, error) {
	settings := logSettings{Level: "info"}
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	level, err := ParseLevel(settings.Level)
	if err != nil {
		return nil, err
	}
	message, err := b.template("message", settings.Message)
	if err != nil {
		return nil, err
	}
	return log.New(step.Id, message, log.WithLevel(level), log.WithLogger(b.resources.Logger)), nil
}

// newBackground creates a filter of type background.
func newBackground(b *builder, step Step) (pipeline.Filter, error) {
	var settings backgroundSettings
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	flow, err := b.flow(settings.Flow, false)
	if err != nil {
		return nil, err
	}
	b.refs.RequestBody = true
	return background.New(step.Id, flow, background.WithLogger(b.resources.Logger)), nil
}

// newTransform creates a filter of type transform.
func newTransform(b *builder, step Step) (pipeline.Filter, error) {
	var settings transformSettings
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	if settings.Request == nil && settings.Response == nil {
		return nil, errors.New("request or response is needed")
	}
	request, err := b.transformRequest(settings.Request)
	if err != nil {
		return nil, fmt.Errorf("request: %w", err)
	}
	response, err := b.transformResponse(settings.Response)
	if err != nil {
		return nil, fmt.Errorf("response: %w", err)
	}
	return transform.New(step.Id, request, response), nil
}

// transformRequest checks the changes to a request.
func (b *builder) transformRequest(settings *requestSettings) (*transform.Request, error) {
	if settings == nil {
		return nil, nil
	}
	if settings.Method != "" && !httpguts.ValidHeaderFieldName(settings.Method) {
		return nil, fmt.Errorf("invalid method %q", settings.Method)
	}
	out := &transform.Request{Method: strings.ToUpper(settings.Method)}
	var err error
	if settings.Path != "" {
		if !strings.HasPrefix(settings.Path, "/") {
			return nil, errors.New("path must start with a slash")
		}
		if out.Path, err = b.template("path", settings.Path); err != nil {
			return nil, err
		}
	}
	if out.Query, err = b.templates("query", settings.Query); err != nil {
		return nil, err
	}
	if out.Headers, err = b.changes("headers", settings.Headers); err != nil {
		return nil, err
	}
	b.refs.RequestBody = b.refs.RequestBody || settings.Fields != nil
	if settings.Message != "" && settings.Body == nil {
		return nil, errors.New("message is the type of body, so it needs one")
	}
	if out.Message, err = b.typed("message", settings.Message, settings.Body); err != nil {
		return nil, err
	}
	out.Body, out.Fields, err = b.body(settings.Body, settings.Fields)
	return out, err
}

// transformResponse checks the changes to a response.
func (b *builder) transformResponse(settings *responseSettings) (*transform.Response, error) {
	if settings == nil {
		return nil, nil
	}
	out := &transform.Response{Status: settings.Status}
	if settings.Status != 0 {
		if err := checkStatus(settings.Status); err != nil {
			return nil, err
		}
	}
	var err error
	if out.Headers, err = b.changes("headers", settings.Headers); err != nil {
		return nil, err
	}
	b.refs.ResponseBody = b.refs.ResponseBody || settings.Fields != nil
	if settings.Message != "" && settings.Body == nil {
		return nil, errors.New("message is the type of body, so it needs one")
	}
	if out.Message, err = b.typed("message", settings.Message, settings.Body); err != nil {
		return nil, err
	}
	out.Body, out.Fields, err = b.body(settings.Body, settings.Fields)
	return out, err
}

// body checks the changes to a body.
func (b *builder) body(body any, fields *fieldSettings) (*rule.Value, *transform.Fields, error) {
	if body != nil && fields != nil {
		return nil, nil, errors.New("use body or fields, not both")
	}
	if body != nil {
		out, err := b.value("body", body)
		return out, nil, err
	}
	if fields == nil {
		return nil, nil, nil
	}
	set, err := b.values("fields.set", fields.Set)
	if err != nil {
		return nil, nil, err
	}
	for _, path := range slices.Concat(fields.Remove, slices.Collect(maps.Keys(fields.Set)), slices.Collect(maps.Keys(fields.Rename)), slices.Collect(maps.Values(fields.Rename))) {
		if slices.Contains(strings.Split(path, "."), "") {
			return nil, nil, fmt.Errorf("invalid field %q", path)
		}
	}
	return nil, &transform.Fields{Rename: fields.Rename, Remove: fields.Remove, Set: set}, nil
}

// changes checks the changes to headers.
func (b *builder) changes(name string, settings headerSettings) (transform.Headers, error) {
	out := transform.Headers{Remove: settings.Remove}
	err := checkNames(settings.Set, settings.Add)
	if err == nil {
		out.Set, err = b.templates(name+".set", settings.Set)
	}
	if err == nil {
		out.Add, err = b.templates(name+".add", settings.Add)
	}
	return out, err
}

// newRateLimit creates a filter of type rateLimit.
func newRateLimit(b *builder, step Step) (pipeline.Filter, error) {
	settings := rateLimitSettings{Key: "${client.ip}", Per: time.Second, MaxKeys: ratelimit.DefaultMaxKeys}
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	if settings.Shared && settings.Burst != 0 {
		return nil, errors.New("a shared limit has no burst")
	}
	if settings.Burst == 0 {
		settings.Burst = settings.Requests
	}
	if settings.Requests < 1 || settings.Per <= 0 || settings.Burst < 1 || settings.MaxKeys < 1 {
		return nil, errors.New("requests, per, burst and maxKeys must be positive")
	}
	key, err := b.template("key", settings.Key)
	if err != nil {
		return nil, err
	}
	opts := []ratelimit.Option{ratelimit.WithBurst(settings.Burst), ratelimit.WithMaxKeys(settings.MaxKeys)}
	if settings.Shared {
		if err := b.needsStore(); err != nil {
			return nil, err
		}
		if b.resources.Store != nil {
			opts = append(opts, ratelimit.WithValues(b.resources.Store.Values(), b.resources.Logger))
		}
	}
	// The name separates the limits of several filters.
	return ratelimit.New(b.route+"/"+step.Id, key, settings.Requests, settings.Per, opts...), nil
}

// newParallel creates a filter of type parallel.
func newParallel(b *builder, step Step) (pipeline.Filter, error) {
	var settings parallelSettings
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	if len(settings.Flows) < 2 {
		return nil, errors.New("flows needs at least two flows")
	}
	bodies, readsBody := b.bodies, b.refs.RequestBody
	b.refs.RequestBody = false
	flows := make([]pipeline.Filter, len(settings.Flows))
	for i := range settings.Flows {
		flow, err := b.flow(settings.Flows[i], false)
		if err != nil {
			return nil, fmt.Errorf("flows[%d]: %w", i, err)
		}
		flows[i] = flow
	}
	body := b.refs.RequestBody || b.bodies > bodies
	b.refs.RequestBody = readsBody || body
	return parallel.New(step.Id, body, flows...), nil
}

// newVars creates a filter of type vars.
func newVars(b *builder, step Step) (pipeline.Filter, error) {
	var settings varsSettings
	if err := decode(step.fields, &settings); err != nil {
		return nil, err
	}
	if len(settings.Set) == 0 {
		return nil, errors.New("set is empty")
	}
	values, err := b.vars("set", settings.Set)
	if err != nil {
		return nil, err
	}
	return vars.New(step.Id, values), nil
}

// newRollback creates a filter of type rollback.
func newRollback(b *builder, step Step) (pipeline.Filter, error) {
	if b.inRollback {
		return nil, errors.New("this filter cannot be used in a rollback")
	}
	if err := decode(step.fields, new(noSettings)); err != nil {
		return nil, err
	}
	return rollback.New(step.Id), nil
}

// newTerm creates a filter of type term.
func newTerm(_ *builder, step Step) (pipeline.Filter, error) {
	if err := decode(step.fields, new(noSettings)); err != nil {
		return nil, err
	}
	return term.New(), nil
}

// newFail creates a filter of type fail.
func newFail(_ *builder, step Step) (pipeline.Filter, error) {
	if err := decode(step.fields, new(noSettings)); err != nil {
		return nil, err
	}
	return fail.New(), nil
}

// transport returns the connections to a service. Proxies from the environment are
// not used, because Kontrol talks to services in the cluster.
func (b *builder) transport(settings *ClientTLS, http2 bool) (http.RoundTripper, error) {
	if b.resources.Transport != nil {
		return b.resources.Transport, nil
	}
	out := http.DefaultTransport.(*http.Transport).Clone()
	out.Proxy = nil
	out.DisableCompression = true
	out.MaxIdleConns = 0
	out.MaxIdleConnsPerHost = 256
	if http2 {
		out.Protocols = new(http.Protocols)
		out.Protocols.SetHTTP2(true)
		out.Protocols.SetUnencryptedHTTP2(true)
	}
	if settings != nil {
		config, err := settings.config()
		if err != nil {
			return nil, fmt.Errorf("tls: %w", err)
		}
		out.TLSClientConfig = config
	}
	b.built.closers = append(b.built.closers, out.CloseIdleConnections)
	return out, nil
}

// config returns the settings for connections to a service. The files are read again
// for new connections, because they can be renewed.
func (c *ClientTLS) config() (*tls.Config, error) {
	out := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: c.ServerName}
	if c.CA != "" {
		pool, err := ReadCertPool(c.CA)
		if err != nil {
			return nil, err
		}
		out.RootCAs = pool
	}
	if c.Cert == "" && c.Key == "" {
		return out, nil
	}
	if _, err := tls.LoadX509KeyPair(c.Cert, c.Key); err != nil {
		return nil, err
	}
	out.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
		certificate, err := tls.LoadX509KeyPair(c.Cert, c.Key)
		return &certificate, err
	}
	return out, nil
}

// ReadCertPool reads certificates from a file.
func ReadCertPool(path string) (*x509.CertPool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := x509.NewCertPool()
	if !out.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("%s contains no certificates", path)
	}
	return out, nil
}

// parseURL checks the address of a service.
func parseURL(name string, text string, schemes ...string) (*url.URL, error) {
	out, err := url.Parse(text)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(schemes, out.Scheme) || out.Host == "" {
		return nil, fmt.Errorf("%s must be an address such as %s://127.0.0.1:3000, but is %q", name, schemes[0], text)
	}
	return out, nil
}

// parseStatuses returns whether a status is in a list, such as "404" and "5xx".
func parseStatuses(name string, texts []string) (*statuses, error) {
	found := new(statuses)
	for _, text := range texts {
		first, last, err := parseStatus(text)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		for status := first; status <= last; status++ {
			found[status] = true
		}
	}
	return found, nil
}

// maxStatus is the largest status that can be used.
const maxStatus = 599

// parseStatus returns the first and the last status for a text such as "404" or "5xx".
func parseStatus(text string) (int, int, error) {
	if class, ok := strings.CutSuffix(strings.ToLower(text), "xx"); ok && len(class) == 1 && class[0] >= '1' && class[0] <= '5' {
		first := int(class[0]-'0') * 100
		return first, first + 99, nil
	}
	status, err := strconv.Atoi(text)
	if err != nil || status < 100 || status > maxStatus {
		return 0, 0, fmt.Errorf("unknown status %q, use one such as 404 or 5xx", text)
	}
	return status, status, nil
}

// parseStatusMap returns the status to use instead of another one. A single status is
// preferred to a class, and "none" stands for no answer. The result is nil if the map
// is empty.
func parseStatusMap(texts map[string]int, fails service.StatusCheck) (service.StatusMap, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	out := new(statusMap)
	for text, target := range texts {
		if target < 200 || target > maxStatus {
			return nil, fmt.Errorf("mapStatus: %d is not between 200 and %d", target, maxStatus)
		}
		if text == "none" {
			if target < http.StatusBadRequest {
				return nil, fmt.Errorf("mapStatus: a failure without an answer cannot become %d", target)
			}
			out.single[0] = target
			continue
		}
		first, last, err := parseStatus(text)
		if err != nil {
			return nil, fmt.Errorf("mapStatus: %w", err)
		}
		for status := first; status <= last; status++ {
			if first == last {
				out.single[status] = target
			} else {
				out.class[status] = target
			}
		}
	}
	// A failure that looks like a success would hide that rollbacks have run.
	for status := 100; status <= maxStatus; status++ {
		if target := out.Map(status); target != 0 && target < http.StatusBadRequest && fails.IsFailure(status) {
			return nil, fmt.Errorf("mapStatus: %d is a failure and cannot become %d, add it to succeedOn", status, target)
		}
	}
	return out, nil
}

// has returns whether a status is in the list.
func (s *statuses) has(status int) bool {
	return status >= 0 && status <= maxStatus && s[status]
}

// IsFailure returns whether a status is not in the list.
func (s *successes) IsFailure(status int) bool {
	return !s.statuses.has(status)
}

// IsFailure returns whether a status is in the list, or is one that HTTP does not know.
// Those are never a success.
func (f *failureList) IsFailure(status int) bool {
	return status < 100 || status > maxStatus || f.statuses.has(status)
}

// Map returns the status to use instead of another one, or 0. A single status is
// preferred to a class.
func (m *statusMap) Map(status int) int {
	if status < 0 || status > maxStatus {
		return 0
	}
	return cmp.Or(m.single[status], m.class[status])
}

// Message returns the type with a name, or nil.
func (t *rollbackTypes) Message(name string) pipeline.Message {
	if found, err := t.registry.Message(name); err == nil {
		return found
	}
	return nil
}

// checkStatus returns an error if a status cannot be sent to a client.
func checkStatus(status int) error {
	if status < 200 || status > 599 {
		return fmt.Errorf("status %d is not between 200 and 599", status)
	}
	return nil
}

// checkNames returns an error if a name is not valid for a header.
func checkNames(headers ...map[string]string) error {
	for _, header := range headers {
		for name := range header {
			if !httpguts.ValidHeaderFieldName(name) {
				return fmt.Errorf("invalid header %q", name)
			}
		}
	}
	return nil
}

// hasField returns whether a node has a field.
func hasField(node *yaml.Node, name string) bool {
	for i := 0; i < len(node.Content); i += 2 {
		if node.Content[i].Value == name {
			return true
		}
	}
	return false
}
