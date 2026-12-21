# Agent Substrate adapter for n8n Sandbox Service

This Go adapter implements the remote workspace lifecycle over authenticated gRPC. Each workspace maps to one Actor. The unmodified remote runner sends HTTPS requests to the adapter's [daemon proxy](#daemon-proxy). The adapter presents its projected PodIdentity certificate to the ATE router over mTLS.

## Implementation plan

Checked items are available on `main`.

- [x] **Proof of concept.** Run stock n8n with a custom Sandbox Service build that supports mTLS from the remote runner to the ATE router and workspace stop and resume.
- [ ] **Unmodified upstream Sandbox Service.** Use an upstream release with the remote runner image, daemon mTLS and stop/start support. Validate the same Kind deployment without a custom merge.
- [ ] **Adapter scalability.** Allow independent workspaces to suspend and resume concurrently while protecting each workspace and enforcing capacity within one adapter process.
- [ ] **mTLS from the remote runner to the adapter.** Verify the runner’s client certificate and exact DNS identity on the gRPC connection. Keep bearer authentication enabled.
- [ ] **Remote runner configuration.** Document the gRPC address, shared token and TLS environment variables for both sides in one place.
- [ ] **Adapter metrics.** Expose Prometheus metrics for adapter lock waits, local rejections, workspace bindings and the Go process.

## Install with Helm

See the [Helm chart](charts/substrate-adapter/README.md) for standalone installation. Kind uses cert-manager for the runner-facing certificates. Only the adapter mounts ATE credentials in proxy mode. The remote runner still requires a shared bearer token.

For a separate full-stack Kind deployment with Helm 3.19.4, run the following command using the prerequisites below.

```sh
./scripts/deploy-kind.sh --helm
```

This creates `n8n-ate-proxy-helm` with stock n8n, Sandbox Service, the remote runner and ATE. Helm manages only the adapter. The test uses local port 18185 and shares the registry on port 5001 under a separate image path. To access this instance alongside the manifest deployment, use a separate shell.

```sh
export KUBECONFIG=$(mktemp)
kind get kubeconfig --name n8n-ate-proxy-helm > "$KUBECONFIG"
helm status substrate-remote-adapter -n sandbox-system
kubectl -n sandbox-system port-forward deployment/n8n 5679:5678
```

Open http://localhost:5679. Rerunning the script rebuilds the adapter and runner. A runner restart can delete workspaces. To upgrade only the adapter, use Helm with the current release values.

## Use the adapter with an existing cluster

Use a Sandbox Service remote runner with start/stop and endpoint header support. See [the tested revision](sandbox-service.rev) and [the checkout script](scripts/checkout-service.sh) for the exact protocol version.

Build the adapter from this branch and publish it to your internal registry. The previous main image lacks the proxy.

```sh
docker build -f Dockerfile.substrate-adapter -t "${ADAPTER_IMAGE:?Set ADAPTER_IMAGE to your registry and tag}" .
docker push "$ADAPTER_IMAGE"
```

1. Configure [destination filtering](#workspace-network-access) before connecting the runner. Provision an ATE WorkerPool and Atespace. Configure the [access policy](docs/examples/substrate-remote/access-policy.yaml) for the adapter ServiceAccount.
2. Create the [ActorTemplate](docs/examples/substrate-remote/actor-template.yaml) with the worker selector and the same workspace image digest used by the runner. Wait for its golden tag.
3. Configure the [adapter](docs/examples/substrate-remote/workloads.yaml) and [runner](docs/examples/substrate-remote/runner.yaml) with the identities, Secrets and resource limits described below. Set the adapter image to the published revision. The examples use shell variable substitution.
4. Connect the runner to your Sandbox Service API. The [example API manifest](docs/examples/substrate-remote/sandbox-api.yaml) uses `SANDBOX_API_IMAGE` and expects API configuration and TLS Secrets.

## Try the full stack on Kind

Use a Linux Docker host with Go 1.27.5, Git, Make, Kind, kubectl, crane, jq or gojq, envsubst, OpenSSL, Python 3 and curl. Allow privileged Kind nodes and reserve ports 5001 and 18186. The script builds the API and remote runner from the service checkout and the adapter and workspace from this repository. It installs ATE v1.0.1 and stock n8n 3.5.4.

```sh
make test
./scripts/deploy-kind.sh
```

The script fetches the [pinned upstream revision](sandbox-service.rev) of [PR 525](https://github.com/n8n-io/n8n-sandbox-service/pull/525). Alternatively set `SERVICE_DIR` to a clean checkout at that exact commit.

[Dockerfile.workspace](Dockerfile.workspace) pins the official n8n sandbox image by digest and installs workflow SDK 1.5.2 for n8n 3.5.4. Match the SDK version when updating n8n. On a fresh install the script pushes the derived image to the Kind registry and passes its digest as `SANDBOX_IMAGE` to both the ActorTemplate and the runner. If you call `deploy-substrate-remote-kind.sh` directly, supply that same digest-pinned image reference.

The Kind test checks offline DNS, public HTTPS and private IP denial. It installs the deployed Assistant manifest in an offline Actor, writes different files in two isolated workspaces, streams execution output, waits for an idle suspend and verifies the Actor UID and file after resume. Local test workspaces remain available for automatic suspension. A repeat run on an existing Kind deployment reuses the platform, API and workspace image and rebuilds the adapter and runner. Restarting the runner can delete its old workspaces.

Open http://localhost:5678 after running these commands in a separate shell.

```sh
export KUBECONFIG=$(mktemp)
kind get kubeconfig --name n8n-ate-proxy > "$KUBECONFIG"
kubectl -n sandbox-system port-forward deployment/n8n 5678:5678
```

Use `kubectl -n sandbox-system get pods` and `kubectl -n sandbox-system logs sts/substrate-remote-runner` to diagnose registration. For failed creates check the adapter logs, the WorkerPool in sandbox-workers, the template image digest and the router client identity. For an incomplete install inspect the cluster before removing it and retrying.

To delete a cluster and its data, use `kind delete cluster --name n8n-ate-proxy` or `kind delete cluster --name n8n-ate-proxy-helm`. Keep the shared registry while either cluster uses it. The n8n database is ephemeral.

## Deployment contract

See the [runner manifest](docs/examples/substrate-remote/runner.yaml) and [adapter manifest](docs/examples/substrate-remote/workloads.yaml). Give the adapter ServiceAccount editor access only in its own Atespace. Mount the ATE API trust bundle and projected token, a gRPC server certificate and the shared adapter token. Allow only the adapter identity at router ingress. Match runner ID, CPU, memory and image digest to the adapter and template. The generated Go bindings in internal/pb come from the pinned service protocol.

### Remote runner authentication

Both ends of the gRPC link use the same raw token. The runner adds the `Bearer ` prefix to each call over TLS. Store only the value in the Secret.

| Connection | Remote runner | Adapter |
| --- | --- | --- |
| gRPC address | `SANDBOX_RUNNER_REMOTE_ADAPTER_ADDR=substrate-remote-adapter.sandbox-system.svc:9443` | `SUBSTRATE_ADAPTER_LISTEN_ADDR=:9443` (default) |
| gRPC trust | `SANDBOX_RUNNER_REMOTE_ADAPTER_CA_FILE=/proxy-ca/ca.crt` | `SUBSTRATE_ADAPTER_TLS_CERT_FILE` and `SUBSTRATE_ADAPTER_TLS_KEY_FILE` serve the Service DNS certificate |
| gRPC client | `SANDBOX_RUNNER_REMOTE_ADAPTER_CERT_FILE=/grpc-client/tls.crt` and `SANDBOX_RUNNER_REMOTE_ADAPTER_KEY_FILE=/grpc-client/tls.key` | `SUBSTRATE_ADAPTER_CLIENT_CA_FILE` and `SUBSTRATE_ADAPTER_RUNNER_DNS_NAME` verify the runner |
| gRPC token | `SANDBOX_RUNNER_REMOTE_ADAPTER_TOKEN` | `SUBSTRATE_ADAPTER_TOKEN` |
| Proxy route signing | Receives signed headers only | `SUBSTRATE_DAEMON_PROXY_HMAC_KEY` |

In addition to the certificates, Kind creates two independent credentials. For a fresh standalone install, generate them in the target namespace before installing the chart.

```sh
openssl rand -hex 32 | tr -d '\n' | kubectl -n sandbox-system create secret generic substrate-remote-auth --from-file=token=/dev/stdin
openssl rand -hex 32 | tr -d '\n' | kubectl -n sandbox-system create secret generic substrate-proxy-hmac --from-file=key=/dev/stdin
```

The [Helm chart](charts/substrate-adapter/README.md) references the first Secret through `auth.existingSecret` and `auth.tokenKey`. Proxy mode also requires `daemonProxy.hmac.existingSecret` and `daemonProxy.hmac.key`. Keep the second Secret accessible only to the adapter. Direct mode needs only the gRPC token. The adapter rejects a missing, short or reused signing key.

**Rotation.** The pinned runner reads the token at startup. Updating the Secret alone cannot refresh it. Coordinate gRPC token changes on both sides with workspace owners because runner restarts can delete workspaces. Rotating only the signing key requires restarting the adapter. Previously cached signatures become invalid until the runner obtains fresh endpoints. The 15-minute TTL applies only to route signatures.

## Daemon proxy

The Kind scripts enable proxy mode. The [Helm chart](charts/substrate-adapter/README.md) keeps direct mode as its default for existing installations.

1. The runner connects to the adapter on gRPC port 9443 using mTLS and the shared token.
2. On creation and resume the adapter returns `SUBSTRATE_DAEMON_PROXY_ORIGIN`, for example `https://substrate-remote-adapter.sandbox-system.svc:8443`. The runner trusts the Service certificate through `SSL_CERT_FILE`. It sends `ate-target-actor` and `X-N8n-Actor-Authorization` on daemon requests including health checks.
3. The adapter verifies the HMAC bound to the endpoint and Actor. It forwards the routing header and content type to the fixed HTTPS `SUBSTRATE_ROUTER_ORIGIN`. The signature stays inside the runner-to-adapter connection. Keep endpoint headers secret. The signature covers its expiry and is reusable until then.
4. The adapter reads the projected PodIdentity bundle from `SUBSTRATE_ROUTER_CLIENT_BUNDLE` on each new upstream TLS handshake. Allow `spiffe://cluster.local/ns/sandbox-system/sa/substrate-remote-adapter` at ATE ingress for the example deployment. Limit access to the adapter ports to trusted runners.

### Transport and signature lifetime

Kind installs cert-manager v1.22.0 by default. A [namespaced issuer](docs/examples/substrate-remote/proxy-certificate.yaml) issues three distinct certificates for the gRPC server, runner client and HTTPS proxy. The runner mounts its client key pair and the public root at `/proxy-ca/ca.crt`. ATE signs none of these. See the [Helm setup](charts/substrate-adapter/README.md#runner-mtls) for operator-provided credentials and migration.

For a **fresh** HTTP test cluster, run `DAEMON_PROXY_TLS_ENABLED=false ./scripts/deploy-kind.sh --helm`. This advertises HTTP on port 8080. The gRPC endpoint still uses cert-manager and mTLS. Protect this path with a mesh or use an isolated test network. Plain HTTP exposes commands, files and replayable route credentials. The adapter still requires a valid HMAC and uses mTLS to the router.

**The default signature lifetime is 15 minutes.** Set `DAEMON_PROXY_SIGNATURE_TTL` in the Helm Kind script or `SUBSTRATE_DAEMON_PROXY_SIGNATURE_TTL` on the adapter. Each request is checked when it starts. Existing streams can finish. The pinned runner caches headers until suspension, so new requests on a continuously active workspace can fail with HTTP 403 at the proxy after expiry. Choose a lifetime longer than the expected active session. Resume provides new headers. Old signatures without an expiry are rejected.

Keep `SUBSTRATE_DAEMON_PROXY_ORIGIN` unset for direct routing with a runner that can present its own mTLS certificate. Use a fresh deployment when changing modes because runners cache endpoints.

## Idle suspension

The Sandbox Service API chooses when to suspend an idle general workspace. Both Kind variants shorten the API timers for integration tests. They set `SANDBOX_API_IDLE_STOP_AFTER=18s`, `SANDBOX_API_ACTIVITY_WRITE_INTERVAL=1s` and `SANDBOX_API_IDLE_SWEEP_INTERVAL=2s`. The API allows two write intervals for activity updates and checks every two seconds. Expect a stop request about 20–22 seconds after the last activity, plus checkpoint time. The upstream API defaults to one hour of idle time.

The runner forwards StopSandbox. The adapter immediately requests synchronous suspension from ATE and waits for durable storage. Configure the idle window on the Sandbox Service API. The adapter chart has no idle timeout.

## Workspace capacity

The Kind example allows 16 workspaces. Suspended workspaces still count toward this limit. If n8n reports no available runners, check `GET /admin/runners` for `capacity_used` and `capacity_total`. Adjust `SUBSTRATE_ADAPTER_CAPACITY` on the adapter to change the limit without restarting the runner. Worker resources determine how many workspaces can run concurrently.

If ATE reports `no worker has room for the actor`, check the WorkerPool separately. Fresh local Kind deployments use three workers, each requesting 1 CPU and 4 GiB of memory with a 3 CPU limit. Set `ATE_WORKER_COUNT` before first deployment on smaller hosts. CI uses one worker. To add capacity to an existing installation without restarting the runner, increase the WorkerPool replica count.

```sh
kubectl -n sandbox-workers patch workerpool ci-n8n-workspaces --type=merge -p '{"spec":{"replicas":3}}'
kubectl -n sandbox-workers get workerpool
```

## Golden ROOTFS snapshots

The adapter requires a ROOTFS ActorTemplate with a ready golden snapshot tag. The Kind installer waits up to five minutes for the template controller. A missing tag makes the adapter temporarily unavailable. A failed build or disabled golden snapshots prevent readiness. Individual workspace suspensions still use synchronous durability.

When switching an existing deployment to a new template with the same image and limits, set `SUBSTRATE_PREVIOUS_ACTOR_TEMPLATE` to the original name before starting the adapter. Keep it set to retain the original Actor name prefix. Existing Actors keep their template. New Actors use the golden template. Update the adapter alone to avoid runner cleanup.

## Workspace network access

The runner selects a native ATE policy when creating each workspace. There is no adapter override.

| Sandbox Service request | Actor policy |
| --- | --- |
| `none` | Empty rules. External DNS and outbound connections are denied. |
| `public` | HTTP on port 80 and TLS passthrough on port 443 for public destinations. |

Stock n8n 3.5.4 Assistant requests `public` even for local commands. Existing offline Actors stay offline. Start a new workspace for Internet access. The adapter rejects a different mode on retry and checks the stored policy before resume.

**Destination filtering is required.** ATE hostname rules alone cannot enforce the runner's [blocked ranges](internal/substrateadapter/blocked-cidrs.txt). The [Kind installer](scripts/configure-egress.py) restricts the existing ATE v1.0.1 Envoy DNS cache to IPv4 and adds the exclusions to its resolved address filter for both protocols. This affects every Actor using that ATE deployment. Use a dedicated cluster.

On other installations, enforce equivalent exclusions for resolved addresses and IP literals, disable IPv6 egress and verify the restrictions after ATE upgrades. The adapter rejects unknown requested ranges but cannot inspect the live network configuration. Do not deploy with an unrestricted default gateway.

## Compatibility

The router uses port 80 and the ActorTemplate adds `NET_BIND_SERVICE`. Suspending a running Actor waits for its ROOTFS snapshot to reach durable storage. Resume preserves files only. Code sandboxes and shared volumes are unsupported. The Kind example gives n8n an administrative API credential over internal HTTP. Review credential scope, network access and storage before sharing a deployment.

## GitHub Actions

Push to main or dispatch the workflow to run Go checks and install the adapter with Helm in a disposable Kind cluster. After **Go checks** and **Kind tests** succeed on main, the separate **Publish adapter** workflow publishes only the tested adapter as `ghcr.io/jseguillon/n8n-ate-sandbox-adapater:<commit-sha>`. The workflow verifies the published digest. Enable package write access for GitHub Actions.
