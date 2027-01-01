# Kontrol

Kontrol is a workflow engine and proxy that runs as a sidecar in Kubernetes. It receives the requests for an application, calls other services such as an authentication service, changes requests and responses, and undoes completed steps if a later one fails. All of this is described in a YAML file, with rules in [ExQL](https://github.com/vedadiyan/exql).

## Features

- **Services** over HTTP, NATS, WebSocket and gRPC. Any of them can check a request or be its target.
- **Forwarding** of HTTP/1.1, HTTP/2, WebSocket, server-sent events and gRPC, including streams.
- **Rules** about the method, path, headers, body, client certificate and the answers of services.
- **Transformation** of the method, path, query, headers and body of requests, and of the status, headers and body of responses.
- **Protobuf** for all of them. A client can send JSON to a service that only knows protobuf, and rules read both in the same way.
- **Workflows** with conditions, parallel steps, variables, retries, fallbacks and background steps.
- **Sagas**: every service can have a rollback, which gets the token that the service has returned. Rollbacks are stored in NATS JetStream or Redis, so another pod finishes them if one is killed.
- **Middleware** for CORS, CSRF, rate limits, caching, idempotency, circuit breakers, JSON schemas, compression, IP filters, request IDs and more. Pods can share limits, the cache and idempotency keys.
- TLS and mutual TLS with renewal of certificates.
- New configurations without a restart, Prometheus metrics, JSON logs, probes and graceful shutdown.

Kontrol does not authenticate users itself. It asks your authentication service and acts on the answer.

## Quick start

```yaml
# kontrol.yaml
routes:
  - name: api
    match: /
    flow:
      # A client must not be able to choose its identity.
      - type: transform
        request: {headers: {remove: [X-User]}}

      # Any status except 2xx ends the request. The client gets a 4xx answer as it is,
      # and 502, 503 or 504 for everything else. Both can be changed.
      - type: http
        id: auth
        url: http://auth.default.svc/check
        # succeedOn: [2xx, 404]
        # mapStatus: {401: 403, none: 503}

      - type: transform
        request: {headers: {set: {X-User: "${http.header(service('auth'), 'X-User')}"}}}

      - type: proxy
        url: http://127.0.0.1:3000
```

    kontrol -config kontrol.yaml

Download the program for Linux, macOS or Windows from the [releases](https://github.com/vedadiyan/kontrol/releases), or use the image `ghcr.io/vedadiyan/kontrol:v0.0.1`.

Requests are received on port 8080, and probes and metrics on port 9901. `kontrol -config kontrol.yaml -check` only checks the file.

## Rollbacks

A step that calls a service can store parts of the answer in `vars` and have a `rollback`. If the client does not get a success in the end, Kontrol runs the rollbacks of all completed steps, beginning with the latest one.

```yaml
store: {url: "nats://nats:4222"}   # or redis://redis:6379
```

```yaml
- type: nats
  id: stock
  url: nats://nats:4222
  subject: stock.reserve
  body: {order: "${vars.order}"}
  vars: {stockToken: "${json.parse(http.body(response)).token}"}
  rollback:
    - type: nats
      url: nats://nats:4222
      subject: stock.release
      body: {token: "${vars.stockToken}"}
```

A full example is in [examples/saga](examples/saga/kontrol.yaml). See also [how rollbacks are stored](docs/configuration.md#how-rollbacks-are-stored).

## Documentation

- [Configuration](docs/configuration.md): all filters, fields and rules
- [Kubernetes](docs/kubernetes.md) and an [example](examples/kubernetes)
- [Architecture](docs/architecture.md)
- [Security self-assessment](docs/security-self-assessment.md)
- [Roadmap](ROADMAP.md) and [changelog](CHANGELOG.md)

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Vulnerabilities are reported as described in [SECURITY.md](SECURITY.md).

## License

[Apache 2.0](LICENSE)
