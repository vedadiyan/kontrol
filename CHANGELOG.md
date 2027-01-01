# Changelog

## Unreleased

### Added

- Releases contain the program for Linux, macOS and Windows.

### Changed

- The Kubernetes example uses the published image.

### Fixed

- The image and the programs of a release know their version. `-version` printed `(devel)` in the image.

## 0.0.1 - 2026-12-28

### Added

- Configuration in YAML, which is checked at the start and read again after a change.
- Rules in ExQL, which are checked when the configuration is read.
- Services over HTTP, NATS, WebSocket and gRPC, which can check requests or be their target.
- Protobuf: conversion from and to JSON for all services and clients, structures with other names and lists, and `message` for rules. Kontrol reads `.proto` files itself.
- `failOn`, `succeedOn` and `mapStatus` for the statuses of services, after a success and after a failure.
- `transform`, which changes requests and responses, including JSON bodies.
- Workflows with `when`, `parallel`, `vars`, `background`, `retry` and flows for failures.
- Sagas: rollbacks for every service, with tokens in `vars`. They are stored in NATS JetStream or Redis, and other pods finish them if one is killed.
- Middleware: `bodyLimit`, `cache`, `compress`, `concurrency`, `cors`, `csrf`, `idempotency`, `ipFilter`, `rateLimit`, `requestId`, `secureHeaders`, `timeout` and `validate`.
- Circuit breakers for services.
- `-rollbacks` and `-retry` for rollbacks that were given up.
- Forwarding of streams, WebSocket and gRPC.
- TLS, mutual TLS, trusted proxies and limits.
- Metrics, access logs, probes and graceful shutdown.
- A Kubernetes guide and example.
