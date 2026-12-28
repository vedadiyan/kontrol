# Architecture

    client -> Kontrol -> application (same pod)
                 |
                 +-> auth, stock, payment ... (HTTP, NATS, WebSocket, gRPC)

| Package | Task |
|---|---|
| `main`, `internal/app` | command, start, reload, admin port |
| `internal/config` | reads YAML, checks it and builds the filters |
| `internal/server` | receives requests, finds the route, sends the response, records metrics |
| `internal/pipeline` | filters, responses, bodies, variables and rollbacks |
| `internal/protobuf` | reads `.proto` files and converts between protobuf, JSON and rules, with [Protolizer](https://github.com/vedadiyan/protolizer) |
| `internal/rule` | checks and evaluates ExQL |
| `internal/filters/*` | one package for each filter |
| `internal/store/*` | storage in JetStream, Redis and memory, and encryption |

## Filters

A filter has one method, `Do`. It does its work and then calls the filter for success or the one for failure, so its result is the result of the whole flow after it. That makes a retry simple: it calls `Do` of the failed filter again. Filters have no state for a request, because they are shared by all requests. What belongs to a request is in `pipeline.State`.

Responses are kept in a chain. The answer of a service that is only meant for other filters is marked as internal, and `pipeline.Answer` never returns it to a client.

## Bodies

Bodies are streamed. The configuration is known at the start, so Kontrol knows for each route whether a body is needed more than once. Only then, up to `bufferBytes` are kept in memory while it is sent.

## Rollbacks

After a success, a service filter adds its rollback to the saga of the request. At the end, also after a panic, the server checks whether the request was successful. If not, the rollbacks run in the background, independent of the connection of the client. A shutdown waits for them.

A saga is a record in the journal of the store. Every change needs the latest revision of the record, so two pods can never both believe that they own it. The record contains a random owner. If a change fails because of its revision, the owner shows whether only an answer was lost, or another pod has taken over. In the latter case, the pod only undoes the steps that are not in the record.

The lease is separate from the record, because it only decides when another pod tries to take over. The revision decides whether it succeeds. So clocks that differ or a pod that stops for a while cannot lead to a success that is undone.

A step is written after the service has answered. If the pod is killed exactly between these two moments, the record does not contain the step. With `rollbackUnknown`, the step is written before the call, so there is no such gap.

## Reload

The file is read periodically, because Kubernetes replaces a ConfigMap through links. A new configuration is built completely before it replaces the old one at once. Running requests continue with the old one, whose connections are closed after the last of them.

## Adding a filter

1. Create a package in `internal/filters` that embeds the wrappers of `internal/pipeline`.
2. Add its settings and a function to `internal/config/filters.go`.
3. If it needs the final response, use `State.Finally`. If it holds something until the response was sent, use `State.Defer`.
4. If it calls a service, implement `service.Caller`. Variables, rollbacks and failures then work without more code.
