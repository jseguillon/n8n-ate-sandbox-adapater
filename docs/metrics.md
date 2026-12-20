# Adapter metrics

Metrics are off by default. Use an adapter image built with metrics support. The chart's default image predates this feature, so set `image.tag` or `image.digest` explicitly. Add `--set metrics.enabled=true` to the Helm installation. This adds an HTTP port named `metrics` on the pod and ClusterIP Service. For a standalone binary, set `SUBSTRATE_ADAPTER_METRICS_LISTEN_ADDR=127.0.0.1:9092` for local collection.

Scrape each pod on port 9092 at `/metrics`. Restrict access to your monitoring system with network policy. This listener serves plain HTTP without authentication, independently of gRPC on 9443. Keep it internal. To check a release locally, run the following commands in separate terminals.

```sh
kubectl -n sandbox-system port-forward service/substrate-remote-adapter 9092:9092
curl -fsS http://127.0.0.1:9092/metrics
```

## Interpretation

| Series | Meaning |
| --- | --- |
| `sandbox_adapter_lock_wait_seconds` | Histogram of acquisition time, including uncontended attempts. `lock="workspace"` serializes mutations on one UUID. `lock="admission"` serializes the capacity check and allocation across workspaces. Timing ends before the protected work begins. `outcome` is `acquired` or `canceled` (including deadlines). |
| `sandbox_adapter_rejections_total` | Counter of selected local checks that reject a request. `reason="capacity"` means the adapter reached its own limit. An ATE worker placement failure does not increment it. |
| `sandbox_adapter_workspace_bindings_total` | Successful CreateSandbox responses by Actor `origin` (new or existing) and `egress` (none or public). Retries count, so this cannot measure unique workspaces. |
| `go_*`, `process_*` | Standard Prometheus Go and process collectors for the adapter, including goroutines, heap, GC, CPU and resident memory on Linux. |

Rejection reasons are `capacity`, `template`, `request_shape`, `image`, `environment`, `resources`, `egress_request`, `egress_change`, `policy_drift`, `ownership` and `crashed_actor`. Template checks include readiness probes from GetInfo. Policy drift means observed rules differ from the workspace mode.

Adapter series appear after their first observation. Labels never contain UUIDs, Actor names, tokens or error text. Scraping makes no calls to ATE. Use Sandbox Service for end-to-end container operations and [ATE's metric registry](https://github.com/agent-substrate/substrate/blob/v1.0.1/docs/metrics/registry/metrics.yaml) for scheduling, checkpoints and restores.

## PromQL

Compare p95 acquisition time by pod and lock over ten minutes.

```promql
histogram_quantile(0.95, sum by (instance, lock, le) (
  rate(sandbox_adapter_lock_wait_seconds_bucket{outcome="acquired"}[10m])
))
```

Identify which local checks blocked requests in the last hour.

```promql
sum by (reason) (increase(sandbox_adapter_rejections_total[1h]))
```
