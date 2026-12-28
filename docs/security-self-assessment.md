# Security self-assessment

Written by the project. It is not an independent audit.

## Metadata

| | |
|---|---|
| Software | https://github.com/vedadiyan/kontrol |
| Language | Go |
| Security provider | Yes. Applications can rely on Kontrol to refuse requests |
| Dependencies | `go.mod`. An SBOM is attached to each release |

## Overview

Kontrol receives requests from the network, evaluates rules, calls other services and forwards requests to an application.

### Actors

- **Clients** send requests and are not trusted.
- **Trusted proxies** are listed in the configuration. Their `X-Forwarded` headers are believed.
- **Services and the application** receive requests and are trusted to answer correctly.
- **The store** contains data of requests, and is trusted.
- **Operators** write the configuration and are trusted.

### Goals

- A request that a rule or a service refuses does not reach the application through Kontrol.
- A failure, a mistake in a rule or a panic leads to a refusal.
- Clients do not see details of failures, or answers that are only meant for Kontrol.

### Non-goals

- Authentication. A service does that.
- Protection from pods that can reach the application directly.
- Filtering of single WebSocket messages, or of messages in a gRPC stream.

## Security functions

- Paths with more than one meaning are refused, so they cannot get around a route.
- `X-Forwarded-*`, `X-Real-Ip` and `Forwarded` are removed unless they come from a trusted proxy.
- Headers that differ only in `-` and `_` are treated as the same when they are removed or replaced.
- Only the protocol switch to WebSocket is forwarded. With h2c, a client could send requests without a check.
- Values from requests cannot change the structure of NATS subjects, paths or JSON structures.
- Bodies that are compressed or too large make a rule fail instead of looking empty.
- Rules are checked when the configuration is read, so a mistake is not found only with a request.
- A request with a rollback is refused if the rollback cannot be stored.
- TLS 1.2 or later, and optional client certificates.

## Known risks

- A path such as `/admin;x` is not the same as `/admin` for Kontrol, but it is for some Java servers. Protect everything with a route for `/`, and only open single paths.
- There is no limit for bodies and for requests at the same time by default. Use `maxBodyBytes` and `maxRequests`.
- Rate limits and the cache are separate in every pod unless `shared` is used. If the store is not available, shared limits count in every pod again.
- The store contains headers, tokens and responses. They are only encrypted with `encryptionKey`, which uses XChaCha20-Poly1305.
- Texts that are used as JSON or HTML are not escaped. Use a structure for JSON.
- A rollback can run more than once. With `store: {type: memory}`, rollbacks are lost if the process is killed.
- The admin port has no authentication.
- The log contains paths, but not queries, headers or bodies, unless a `log` filter writes them.

## Development practices

Pull requests are tested with the race detector, vetted, and scanned with `govulncheck` and CodeQL. The rules and the configuration are fuzzed. Dependabot proposes updates. CI actions are pinned to commits. Releases have a signed provenance attestation.

## Security issues

See [SECURITY.md](../SECURITY.md).
