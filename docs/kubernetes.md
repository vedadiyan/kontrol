# Kubernetes

The files in [examples/kubernetes](../examples/kubernetes) run Kontrol next to an application:

    docker build -t kontrol:latest .
    kubectl apply -k examples/kubernetes

## How requests get to Kontrol

The Service points to the port of Kontrol, and Kontrol forwards to the application on `127.0.0.1`. The application should only listen on `127.0.0.1`. Otherwise, other pods can go around Kontrol, and a NetworkPolicy as in the example has to prevent that. Kontrol does not redirect traffic with iptables.

## Sidecar

The example uses an init container with `restartPolicy: Always`, which needs Kubernetes 1.29. It starts before the application and ends after it. With an older version, add Kontrol as a normal container.

The application should wait a few seconds after its pod is deleted, because other nodes still send requests. The `preStop` hook does that. Kontrol ends after the application, so `shutdown.delay` can be 0. If Kontrol is a normal container, keep the default.

`terminationGracePeriodSeconds` must be longer than the pause, the time that the application needs, and `shutdown.timeout` together. Otherwise, another pod has to finish rollbacks, after `rollback.lease`, or they are lost if there is no store outside of the pod.

## Configuration

Mount the ConfigMap as a directory. With `subPath`, Kubernetes does not update the file. A change arrives after about a minute and is used without a restart.

`.proto` files can be in the same ConfigMap. Its keys cannot contain a `/`, so set the path of files that are imported from another directory:

```yaml
volumes:
  - name: config
    configMap:
      name: kontrol
      items:
        - {key: kontrol.yaml, path: kontrol.yaml}
        - {key: orders.proto, path: orders.proto}
        - {key: types.proto, path: common/types.proto}
```

Passwords belong in a Secret. Use them with `$(NAME)` from the environment, or with `$(file:/path)`.

## Store

Rollbacks, shared rate limits, a shared cache and idempotency keys need NATS with JetStream or Redis. All pods of an application use the same `prefix`, and other applications another one. Kontrol also starts if the store is not available. Then only requests that need it are refused.

To list rollbacks that were given up:

    kubectl exec deploy/app -c kontrol -- /kontrol -rollbacks

## Client addresses

Behind an ingress controller, `client.ip` is the address of the controller until its network is in `trustedProxies`. Only list networks in which nobody else can send requests, because their `X-Forwarded-For` is believed.

## Probes and metrics

`/livez`, `/readyz` and `/metrics` are on the admin port. Do not expose it outside the cluster. Kontrol is ready when it accepts requests. The application needs its own probes.

| Metric | Labels |
|---|---|
| `kontrol_requests_total` | `route`, `method`, `status` |
| `kontrol_request_duration_seconds` | `route` |
| `kontrol_requests_in_flight` | |
| `kontrol_filter_failures_total` | `route`, `filter` |
| `kontrol_rollbacks_total` | `route`, `filter`, `result` |
| `kontrol_config_reloads_total` | `result` |

`result` of a rollback is `success`, `retry` or `failure`. Useful alerts are `kontrol_rollbacks_total{result="failure"}` and `kontrol_config_reloads_total{result="failure"}`.
