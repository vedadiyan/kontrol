# Configuration

The configuration is a YAML file. Fields that are not known are errors, and so are mistakes in rules, so `kontrol -config file.yaml -check` finds them before a rollout.

## Settings

All of them except `routes` are optional. The values shown are the defaults.

```yaml
listen:
  address: ":8080"
  readHeaderTimeout: 10s
  idleTimeout: 2m
  maxHeaderBytes: 0        # 0 is the default of Go, 1 MiB
  maxBodyBytes: 0          # 0 is no limit
  maxRequests: 0           # requests at the same time, 0 is no limit
  tls:                     # HTTPS is off without this
    cert: /certs/tls.crt
    key: /certs/tls.key
    clientCa: /certs/ca.crt  # every client then needs a certificate
admin:
  address: ":9901"         # /livez, /readyz and /metrics
log:
  level: info              # debug, info, warn or error
  format: json             # json or text
  access: true             # an entry for every request
trustedProxies: []         # networks whose X-Forwarded headers are used
bufferBytes: 1048576       # bodies up to this size can be read, changed or repeated
cacheBytes: 67108864       # size of the cache
store:                     # there is none without this
  url: nats://nats:4222    # NATS with JetStream, or redis://redis:6379
  type: jetstream          # jetstream, redis or memory. The default depends on the URL
  user: ""                 # also password, token, credentials and tls
  prefix: kontrol          # applications with the same prefix share their data
  replicas: 1              # NATS servers that store the data. Use 3 in a cluster
  encryptionKey: ""        # 32 bytes in base64. Encrypts the data with ChaCha20
rollback:
  attempts: 5              # attempts in a row
  interval: 200ms          # doubles after every attempt
  lease: 30s               # another pod takes over after this time
  maxAge: 24h              # a rollback is given up after this time
shutdown:
  delay: 5s                # requests are still accepted after SIGTERM
  timeout: 20s
reload: 10s                # time between checks for a new file, 0 is off
proto: []                  # .proto files with the messages that are used
middleware: []             # filters that run before the flow of every route
flows: {}                  # flows that several routes use
routes: []
```

`$(NAME)` is replaced with an environment variable and `$(file:/path)` with the content of a file. Write `$$(` for a literal `$(`. This happens when the file is read. `${...}` contains a rule and is evaluated for every request. Write `$${` for a literal `${`.

A new file is used without a restart for `routes`, `middleware`, `flows`, `trustedProxies`, `proto`, `bufferBytes` and `rollback`, except `rollback.lease`. The same happens after a change of a `.proto` file. If something is invalid, the old configuration stays in use, and `kontrol_config_reloads_total{result="failure"}` increases. Rate limits start again after a change.

## Routes

```yaml
routes:
  - name: orders                 # for logs and metrics
    match: ["GET /orders/{id}", "POST /orders"]
    flow: [...]
```

`match` uses the [patterns of Go](https://pkg.go.dev/net/http#hdr-Patterns-ServeMux): an optional method and host, and a path. `/orders/` also matches everything below it, `{id}` is a segment, and the most specific pattern wins. Two patterns that overlap without one being more specific are an error. A request without a route gets status 404.

Paths that could be read in different ways, such as `/a/../b`, `/a//b` or `/a%2Fb`, get status 400.

## Flows

A flow is a list of filters. Each one runs after the one before it has succeeded.

```yaml
- type: http
  id: auth                 # the default is the type
  when: "http.method(request) != 'GET'"  # otherwise, the filter is skipped
  url: http://auth/check
  onFail: [...]            # a flow for a failure
```

If a filter fails and has no `onFail`, the flow ends and the client gets a status that fits. If the flow in `onFail` creates no response, for example because it only writes a log entry, the client also gets that status.

## Calling services

`http`, `nats`, `websocket` and `grpc` call a service. The answer is only for the filters after them, as `response` or `service('id')`, and the client never gets it as the result. For the target of a request, use `proxy`, or `forward: true` with the other three. The body and the path of the request are then sent, and the client gets the answer.

These fields are the same for all of them and for `proxy`:

| Field | Meaning |
|---|---|
| `timeout` | time for the answer, `15s` by default. For HTTP, the body can take longer |
| `method` | replaces the method |
| `sendBody` | sends the body of the request |
| `body` | sends this body instead. A structure becomes JSON |
| `headers` | replaces headers for this call only |
| `request` | the protobuf type of the body for the service, see [Protobuf](#protobuf) |
| `response` | the protobuf type of the answer |
| `encoding` | the format of the service if `request` or `response` is set: `protobuf` (default) or `json` |
| `ignoreUnknown` | leaves out JSON fields that `request` does not have. Without it, they are an error |
| `failOn` | statuses that are a failure, such as `[404, 5xx]`. The default is everything except 2xx, and `[502, 503, 504]` for a target |
| `succeedOn` | statuses that are a success, such as `[2xx, 404]`. All others are a failure. Use it instead of `failOn` |
| `mapStatus` | statuses to use instead of the ones of the answer, for successes and failures |
| `vars` | variables to set after a success |
| `rollback` | a flow that undoes the call |
| `rollbackUnknown` | also uses the rollback if there was no answer |
| `circuitBreaker` | `{failures: 5, pause: 30s}` stops calls for 30 seconds after 5 failures in a row |
| `tls` | `ca`, `cert`, `key` and `serverName` |

If a call fails with a 4xx answer that nothing handles, the client gets that answer. Every other failure becomes 502, 503 or 504, without details. A success keeps its status. `succeedOn` and `mapStatus` change this:

```yaml
- type: http
  url: http://auth/check
  succeedOn: [2xx, 404]    # 404 is a success here
  mapStatus:
    2xx: 201               # the status after a success
    404: 200
    401: 401               # a single status is preferred to a class
    4xx: 403
    5xx: 503
    none: 503              # there was no answer
```

After a success, the answer has the new status and keeps its body, also for the rules after it. This works in the same way for `http`, `proxy`, `nats`, `websocket` and `grpc`.

After a failure, the client gets the new status without the body of the answer, unless the status stays the same. It must be 400 or more: a failure that looks like a success would hide that rollbacks have run. If the client should get a success, add the status to `succeedOn`. For another body, use `inject` in `onFail`.

The headers of the request are sent too, with `X-Forwarded-Method` and `X-Forwarded-Uri` for calls that are not forwarded.

### http and proxy

```yaml
- type: http
  url: http://auth/check
  preserveHost: false      # true by default for proxy
  http2: false             # only HTTP/2, also without TLS, which gRPC needs
```

For `proxy`, the path and the query of the request are added to the URL. Streams, WebSocket and gRPC are forwarded as they are.

### nats

```yaml
- type: nats
  url: nats://a:4222,nats://b:4222
  subject: "auth.check.${param('tenant')}"
  mode: request            # request, publish or jetstream
  user: kontrol            # or token, or credentials with the path of a file
  password: $(NATS_PASSWORD)
```

`publish` does not wait, and `jetstream` waits until the message is stored. Both answer with status 202. With `forward: true`, `subject` can be left out: `/users/42` then becomes `users.42`. A value from a request must be a single token of the subject, so a client cannot reach other subjects.

The method and the query are sent as `X-Method` and `X-Q`, and the status is read from `X-Status`, so services that use [vapor](https://github.com/vedadiyan/vapor) work without changes. A reply without it has status 200.

### websocket

```yaml
- type: websocket
  url: ws://auth/check
  format: raw              # raw or vapor
```

This sends one message and waits for one answer, on a new connection each time. With `raw`, the body is the message, and the answer has status 200. With `vapor`, messages also have a `subject`, headers and a status. Connections of clients are forwarded with `proxy`.

### grpc

```yaml
- type: grpc
  address: auth:9090
  call: auth.v1.Auth/Check
  proto: /etc/kontrol/auth.proto
  body: {token: "${header('Authorization')}"}
```

This calls a unary method. With `proto`, or if the setting `proto` contains the service, bodies are converted between JSON and protobuf, so `request` and `response` are not needed. The client gets JSON. If no `.proto` file is configured, bodies are sent as they are. Headers are sent as metadata. An error becomes the HTTP status that belongs to its code, with `{"code": ..., "message": ...}` as the body. Set `tls: {}` for an encrypted connection.

## Protobuf

Kontrol reads `.proto` files itself, without generated code. Imports are found as in [protov](https://github.com/vedadiyan/protov): relative to the directory of the file, or to the closest directory above it with an empty file named `.root`.

```yaml
proto: [/etc/kontrol/stock.proto]
routes:
  - match: POST /reservations
    flow:
      - type: nats
        forward: true
        url: nats://nats:4222
        subject: stock.reserve
        request: stock.v1.Reserve
        response: stock.v1.Reserved
```

Here, the service only knows protobuf, but clients can use JSON:

- `request` converts the body to the format of the service. It works with `forward: true`, `sendBody` and `body`. A body that does not fit the type gets status 400, also if it has an unknown field, and a body that is neither JSON nor protobuf gets 415.
- `response` tells Kontrol what the answer is. With `forward: true` or `proxy`, the client gets the format in its `Accept` header, or else the one of its request. Only a successful answer is converted.

With `encoding: json`, it is the other way around: the service only knows JSON, but clients can also use protobuf.

| Client | Service | Settings |
|---|---|---|
| JSON | protobuf | `request`, `response` |
| protobuf or gRPC | JSON | `request`, `response`, `encoding: json` |
| protobuf or gRPC | protobuf | `request`, `response` |
| JSON, protobuf or gRPC | gRPC | the step `grpc` with `proto` |

### Different structures

Often, the JSON of clients has other names than the message, or more fields. If the names are the same and there are only more fields, `ignoreUnknown: true` is enough. Otherwise, write the message as `body`:

```yaml
- match: POST /orders
  flow:
    - type: vars
      set:
        order: "${message(request)}"       # reads the body only once
        states: {open: STATE_OPEN, paid: STATE_PAID}
    - type: nats
      forward: true
      url: nats://nats:4222
      subject: orders.create
      request: orders.v1.Order
      response: orders.v1.Order
      body:
        order_id: "${vars.order.reference}"          # another name
        state: "${vars.states[vars.order.status]}"   # another value
        address: {city: "${vars.order.shipping.city}"}
        source: web                                  # a fixed value
        items:                                       # a list with other items
          $each: "${vars.order.lines}"
          $as: line
          $where: "line.amount > 0"
          $value: {sku: "${line.product.code}", quantity: "${line.amount}"}
    - type: transform                                # the way back
      response:
        body:
          id: "${message(response).orderId}"
          products: {$each: "${message(response).items}", $value: "${item.sku}"}
```

`$each` creates a list from another one. `$value` is evaluated for every item, whose name is `item` or the one in `$as`. `$where` is a rule that selects items, and can be left out. Lists can be inside each other if they have different names. `$each` works in every structure, also without protobuf.

A field that is missing in the JSON is `null`, and then it is not set in the message. Use `util.default(value, 'x')` for another value.

Names and enum values in `body` are compared with the `.proto` file at the start, so `-check` finds a wrong one. Fields can be written as `order_id` or `orderId`.

### Rules

To read a protobuf body in a rule, use `message`. It returns the fields and works in the same way for JSON:

```yaml
- match: POST /orders
  request: orders.v1.Order                # the type of the body of clients
  flow:
    - {type: inspector, rule: "message(request).items[0].quantity < 100", status: 422}
    - type: nats
      id: stock
      url: nats://nats:4222
      subject: stock.reserve
      body: {items: "${message(request).items}"}
      request: stock.v1.Reserve
      response: stock.v1.Reserved
      vars: {token: "${message(response).rollbackToken}"}
```

`inject` and the `request` and `response` of `transform` have a field `message` with the type of their `body`. A request then becomes protobuf, and a response gets the format of the client.

Values are the ones of the JSON format of protobuf:

- Names are in the form `userId` for `user_id`.
- Enums are their names, bytes are base64, and a `Timestamp` is a text.
- A message in which two fields of the same `oneof` are set is an error. Groups are not supported.
- Fields without a value have their default. Messages and `optional` fields that are not set are missing.
- Rules calculate with numbers that are exact up to 2^53. A larger integer is a text in rules, so that an ID never changes.

`transform.fields` only works with JSON.

## Other filters

| Type | Fields | What it does |
|---|---|---|
| `inspector` | `rule`, `status` (403) | fails if the rule is not true, or cannot be evaluated |
| `transform` | `request`, `response` | changes the request or the latest response |
| `inject` | `status`, `body`, `message`, `headers`, `trailers` | creates a response from the latest one |
| `vars` | `set` | sets variables. One without a value is a failure |
| `parallel` | `flows` | runs flows at the same time, and fails if one of them fails |
| `background` | `flow` | runs a flow without waiting for it |
| `flow` | `use` | runs a flow of `flows` |
| `log` | `message`, `level` | writes a log entry |
| `term` | | ends the flow, so that the client gets the latest response |
| `retry` | `max` (2), `interval` (100ms), `maxInterval` (2s), `methods` | only in `onFail`: runs the failed filter again |
| `fail` | | only in `onFail`: ends the flow with the failure |
| `rollback` | | undoes all steps now, although the client gets a success |

`retry` only repeats methods that are safe to repeat, unless `methods` lists others.

## Middleware

These filters can be used in every flow, but most of them belong in `middleware`:

```yaml
middleware:
  - {type: requestId}
  - {type: secureHeaders}
  - {type: cors, origins: ["https://app.example.com"]}
  - {type: rateLimit, requests: 100, shared: true}
```

A route with `skipMiddleware: true` leaves them out. Requests without a route do not get to them.

| Type | Fields | What it does |
|---|---|---|
| `bodyLimit` | `max` | fails with status 413 if the body has more bytes |
| `cache` | `action` (`get` or `set`), `key`, `ttl` (1m), `shared` | reads or stores a response. `get` fails if there is none |
| `compress` | | compresses text and JSON with gzip |
| `concurrency` | `max`, `wait` (0s) | fails with status 503 if more requests are after it at the same time |
| `cors` | `origins`, `methods`, `headers`, `expose`, `credentials`, `maxAge` (10m) | answers preflight requests, and allows other websites to read responses. `https://*.example.com` stands for all subdomains |
| `csrf` | `origins` | fails with status 403 if another website lets a browser change something |
| `idempotency` | `header` (`Idempotency-Key`), `scope`, `required`, `ttl` (24h), `lock` (1m) | handles a request with a key only once. Needs a store |
| `ipFilter` | `allow`, `deny` | fails with status 403 depending on `client.ip` |
| `rateLimit` | `requests`, `per` (1s), `burst`, `key` (`${client.ip}`), `maxKeys`, `shared` | fails with status 429 |
| `requestId` | `header` (`X-Request-Id`), `trust` | gives a request an ID for services, the client and the log, and a `traceparent` |
| `secureHeaders` | `set` | adds headers such as `Strict-Transport-Security` and `X-Frame-Options`. An empty value leaves one out |
| `timeout` | `after` | fails with status 504 if the filters after it take longer |
| `validate` | `schema` or `file` | fails with status 400 if the body does not follow a JSON schema |

With `shared: true`, all pods use the same cache or count together, which needs a store. Shared rate limits use fixed intervals and have no `burst`. If the store is not available, a shared cache is empty, and each pod counts for itself. For many requests per second, Redis suits shared limits better than JetStream.

A `cache` key has to contain everything that the response depends on, such as the user. Responses with cookies, `private` or `no-store` are not stored.

`idempotency` belongs after the authentication. The keys of different users are separated by `scope`, which is `${header('Authorization')}` by default. A repeated request gets the first response with `Idempotent-Replayed: true`, status 409 while the first one is still running, or status 422 if it has different content. After a failure with status 500 or more, it is handled again. `lock` has to be longer than the longest request.

### transform

```yaml
- type: transform
  request:
    method: PUT
    path: "/v2/users/${param('id')}"
    query: {page: "1", debug: ""}         # an empty value removes a parameter
    headers:
      remove: [X-Internal-*]
      set: {X-User: "${vars.user}"}
      add: {X-Tag: a}
    fields:                               # changes parts of a JSON body
      rename: {old: new.name}
      remove: [password, items.secret]    # in a list, from every item
      set: {source: kontrol}
  response:
    status: 200
    body: {id: "${json.parse(http.body(response)).order.id}", ok: true}
```

`body` replaces the whole body and `fields` changes parts of it, so only one of them can be used. In a structure, a text that is only one expression keeps its type: `"${1 + 1}"` is the number 2. Prefer a structure over a text for JSON, because values are then encoded correctly.

Removing or setting `X-User` also removes `X_User`, because many applications treat both as the same header.

## Sagas

```yaml
- type: http
  id: payment
  url: http://payment/charge
  body: {amount: "${vars.amount}", key: "${vars.key}"}
  vars: {payment: "${json.parse(http.body(response)).token}"}
  rollbackUnknown: true
  rollback:
    - {type: http, method: POST, url: http://payment/refund, body: {token: "${vars.payment}", key: "${vars.key}"}}
```

The rollbacks run if the request ends with a failure or with a status of 400 or more, or if the client has disconnected before the end. They run in the reverse order, in the background, and each one is tried until it succeeds or `rollback.maxAge` is over. One that fails for good does not stop the others. In a rollback, `response` is the answer of the service that is undone, and all `vars` are available.

If an `onFail` flow recovers from a failure, so that the client gets a success, nothing is undone. Use the filter `rollback` to undo the steps anyway.

### How rollbacks are stored

Rollbacks need a `store`. The id of a filter with a rollback must be unique in its route.

1. Before the first service with a rollback is called, a record is stored. If that is not possible, the request gets status 503, and nothing has happened yet.
2. After each step, the record gets what its rollback needs: the used `vars` and answers, and the request without its body.
3. After a success, the record is removed, and only then the client gets the response. If that is not possible, everything is rolled back, and the client gets status 503.
4. A pod renews the lease of its records. If it is killed, the lease ends, and another pod runs the rollbacks.

A rollback that still fails after `attempts` is tried again later by any pod, with pauses between 10 seconds and 5 minutes. After `maxAge`, it is given up, logged as an error and kept in the store:

    kontrol -config kontrol.yaml -rollbacks     # lists them
    kontrol -config kontrol.yaml -retry all     # or one id: tries them again

The records contain headers and tokens. Protect the store, or set `encryptionKey`.

With NATS, use `replicas: 3` in a cluster. With Redis, turn on `appendonly`, and do not use a server that removes keys when its memory is full. A Redis replica can miss the latest changes after a failover, so JetStream is the safer choice. The account needs the permission to create buckets that start with the prefix.

With `store: {type: memory}`, rollbacks are only kept in the process and are lost if it is killed. A shutdown waits for them, up to `shutdown.timeout`.

### What services have to do

- A service must accept the same rollback more than once, because an answer can be lost.
- A service must accept a rollback for something that it has not done, if `rollbackUnknown` is used.
- After a timeout, it is not known whether the service has done its work, and there is no token. Create a key with `uuid()` in `vars` first, send it with the call, and use it in the rollback with `rollbackUnknown: true`.
- If a configuration no longer contains a route or a filter for which there are records, their rollbacks cannot run. Remove them only after `rollback.maxAge`, or when there are none left.

## Rules

Rules are [ExQL](https://github.com/vedadiyan/exql) expressions. They have `and`, `or`, `not`, `in`, `==`, `!=`, `<`, `<=`, `>`, `>=`, arithmetic, lists and the libraries of ExQL.

| Name | Meaning |
|---|---|
| `request`, `response` | arguments for the functions in `http`, such as `http.method(request)` |
| `service('id')` | the answer of the service that the filter with this id has called |
| `vars` | variables, such as `vars.order` |
| `client.ip` | address of the client |
| `client.subject`, `client.names` | name, and DNS names and URIs, of the client certificate |
| `error` | the failure, in `onFail` |
| `header('X')`, `query('x')`, `cookie('x')`, `param('id')` | a value of the request, or an empty text |
| `body()` | the body as text |
| `message(request)` | the fields of the body, which is JSON or [protobuf](#protobuf). It also works with `response` and `service('id')` |
| `uuid()` | a random ID |

`and` has a higher priority than `or`, and `not` has a lower one than comparisons: `not a == b` means `not (a == b)`.

Rules are checked when Kontrol starts and when the configuration changes. Unknown names, unknown functions and characters such as `&&` are errors.

A text and a number are never equal, so `query('n') == 1` is always false. A comparison such as `<` with a value that has no order, for example `vars.missing < 5`, makes the rule fail.

In texts, `\'`, `\"`, `\\`, `\n`, `\r` and `\t` are escapes. Other backslashes stay as they are, so `'^\d+$'` works.

A rule about a body that is compressed or larger than `bufferBytes` fails, so a client cannot hide something in it.
