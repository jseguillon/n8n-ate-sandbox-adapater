# Agent Substrate adapter for n8n Sandbox Service

This Go adapter implements the remote workspace lifecycle over authenticated gRPC. Each workspace maps to one Actor. The remote runner sends HTTPS requests directly to the ATE router with its projected client certificate and the adapter's `ate-target-actor` header. The adapter has no workspace HTTP listener.

## Implementation plan

Checked items are implemented in this branch.

- [x] **Proof of concept.** Run stock n8n with a custom Sandbox Service build that supports mTLS from the remote runner to the ATE router and workspace stop and resume.
- [x] **Unmodified upstream Sandbox Service.** Use the released API and remote runner with daemon mTLS and workspace stop/start.
- [ ] **Adapter scalability.** Allow independent workspaces to suspend and resume concurrently while protecting each workspace and enforcing capacity within one adapter process.
- [ ] **mTLS from the remote runner to the adapter.** Verify the runner’s client certificate on the gRPC connection using a CA independent of ATE. Keep bearer authentication enabled.
- [ ] **Remote runner configuration.** Document the gRPC address, shared token and TLS environment variables for both sides in one place.
- [ ] **Adapter metrics.** Expose Prometheus metrics for adapter lock waits, local rejections, workspace bindings and the Go process.

The Kind deployment uses [Sandbox Service 1.20.0](https://github.com/n8n-io/n8n-sandbox-service/releases/tag/service/v1.20.0). The runner presents its projected ATE client credential directly to the router. Both `SANDBOX_RUNNER_REMOTE_DAEMON_CERT_FILE` and `SANDBOX_RUNNER_REMOTE_DAEMON_KEY_FILE` point to `/ate/bundle.pem`. Set `SANDBOX_RUNNER_REMOTE_DAEMON_CA_FILE` to `/ate/ca.crt`.

## Install with Helm

See the [Helm chart](charts/substrate-adapter/README.md) for standalone installation. It uses ATE's projected Service DNS certificate, trust bundle and ServiceAccount token. The remote runner still requires a shared bearer token.

For a separate full-stack Kind deployment with Helm 3.19.4, run the following command using the prerequisites below.

```sh
./scripts/deploy-kind.sh --helm
```

This creates `n8n-ate-helm` with stock n8n, Sandbox Service, the remote runner and ATE. Helm manages the Sandbox Service API and the adapter. The test uses local port 18081 and shares the registry on port 5001 under a separate image path. To access this instance alongside the manifest deployment, use a separate shell.

```sh
export KUBECONFIG=$(mktemp)
kind get kubeconfig --name n8n-ate-helm > "$KUBECONFIG"
helm status sandbox -n sandbox-system
helm status substrate-remote-adapter -n sandbox-system
kubectl -n sandbox-system port-forward deployment/n8n 5679:5678
```

Open http://localhost:5679. Rerunning the script rebuilds the adapter. A runner restart can delete workspaces. To upgrade only the adapter, use Helm with the current release values.

## Use the adapter with an existing cluster

Use a Sandbox Service remote runner with daemon mTLS and start/stop support.

Pull the adapter from a successful main build using the full Git commit SHA of that run.

```sh
export ADAPTER_IMAGE="ghcr.io/jseguillon/n8n-ate-sandbox-adapater:${COMMIT_SHA:?Set COMMIT_SHA to the published revision}"
docker pull "$ADAPTER_IMAGE"
```

1. Configure [destination filtering](#workspace-network-access) before connecting the runner. Provision an ATE WorkerPool and Atespace. Configure the [access policy](docs/examples/substrate-remote/access-policy.yaml) for the adapter ServiceAccount.
2. Create the [ActorTemplate](docs/examples/substrate-remote/actor-template.yaml) with the worker selector and the same workspace image digest used by the runner. Wait for its golden tag.
3. Configure the [adapter](docs/examples/substrate-remote/workloads.yaml) and [runner](docs/examples/substrate-remote/runner.yaml) with the identities, Secrets and resource limits described below. Set the adapter image to the published revision. The examples use shell variable substitution.
4. Connect the runner to your Sandbox Service API. The [Kind values](docs/examples/substrate-remote/sandbox-service-values.yaml) show the auth and TLS Secret keys expected by the official chart. They disable API persistence for testing.

## Try the full stack on Kind

Use a Linux Docker host with Go 1.27.5, Git, Make, Helm 3, Kind, kubectl, crane, jq or gojq, envsubst, OpenSSL, Python 3 and curl. Allow privileged Kind nodes and reserve ports 5001 and 18080. Kubernetes pulls the API and remote runner directly from Docker Hub by digest. Docker builds the adapter and derived workspace locally. It installs ATE v1.0.1 and stock n8n 3.5.4.

```sh
make test
./scripts/deploy-kind.sh
```

Both Kind variants install the API with the [official Helm chart 0.19.11](https://github.com/n8n-io/n8n-sandbox-service/tree/service/v1.20.0/charts/n8n-sandbox-service). The chart's built-in runner uses Docker-in-Docker, so `dataPlane.mode: external` leaves the [remote runner](docs/examples/substrate-remote/runner.yaml) in a separate StatefulSet with its ATE credentials. The `--helm` flag selects Helm for the adapter as well.

`make sandbox-service-chart DESTDIR="$work"` downloads the release archive, verifies its SHA-256 and extracts only the chart and upstream mTLS helper into an existing temporary directory. See the [remote adapter guide](https://github.com/n8n-io/n8n-sandbox-service/blob/service/v1.20.0/docs/remote-runtime-adapter-guide.md) for the protocol.

Keep the API, runner and workspace base on the same release. Use a fresh cluster for upgrades. The Kind test rejects an existing deployment if its API or runner image reference differs from the release pins.

[Dockerfile.workspace](Dockerfile.workspace) pins the official n8n sandbox image by digest and installs workflow SDK 1.5.2 for n8n 3.5.4. Match the SDK version when updating n8n. On a fresh install the script pushes the derived image to the Kind registry and passes its digest as `SANDBOX_IMAGE` to both the ActorTemplate and the runner. If you call `deploy-substrate-remote-kind.sh` directly, supply that same digest-pinned image reference.

The Kind test checks offline DNS, public HTTPS and private IP denial. It installs the deployed Assistant manifest in an offline Actor, writes different files in two isolated workspaces, streams execution output, waits for an idle suspend and verifies the Actor UID and file after resume. Test workspaces are left to suspend naturally. A repeat run on an existing Kind deployment reuses the platform, API and workspace image and rebuilds the adapter. Restarting the runner can delete its old workspaces.

Open http://localhost:5678 after running these commands in a separate shell.

```sh
export KUBECONFIG=$(mktemp)
kind get kubeconfig --name n8n-ate > "$KUBECONFIG"
kubectl -n sandbox-system port-forward deployment/n8n 5678:5678
```

Use `kubectl -n sandbox-system get pods` and `kubectl -n sandbox-system logs sts/substrate-remote-runner` to diagnose registration. For failed creates check the adapter logs, the WorkerPool in sandbox-workers, the template image digest and the router client identity. For an incomplete install inspect the cluster before removing it and retrying.

To delete a cluster and its data, use `kind delete cluster --name n8n-ate` or `kind delete cluster --name n8n-ate-helm`. Keep the shared registry while either cluster uses it. The n8n database is ephemeral.

## Deployment contract

See the [runner manifest](docs/examples/substrate-remote/runner.yaml) and [adapter manifest](docs/examples/substrate-remote/workloads.yaml). Give the adapter ServiceAccount editor access only in its own Atespace. Mount the ATE API trust bundle and projected token, a gRPC server certificate and the shared adapter token. Allow only the runner identity at router ingress. Match runner ID, CPU, memory and image digest to the adapter and template. The generated Go bindings in internal/pb come from the pinned service protocol.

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

## Golden snapshots and workspace persistence

Choose `snapshotConfig.preferredFidelity` in the [ActorTemplate](docs/examples/substrate-remote/actor-template.yaml) before creating it. The adapter reads the template on every `GetInfo`. No separate Helm or runner setting is needed. Use a fresh cluster for each Kind test. The Kind example defaults to ROOTFS and the test checks a background process as well as file persistence.

| ActorTemplate preference | Runner `stop_keeps` | Expected after a successful full restore |
| --- | --- | --- |
| `SNAPSHOT_FIDELITY_ROOTFS` | `FILES` | Files survive a cold boot |
| `SNAPSHOT_FIDELITY_MEMORY` | `MEMORY` | Files and processes survive |

The adapter requires a ready golden snapshot tag. The Kind installer waits up to five minutes for the template controller. A missing tag makes the adapter temporarily unavailable. A failed build or disabled golden snapshots prevent readiness. Individual workspace suspensions still use synchronous durability.

### What survived a resume

The template sets a target. ATE can save fewer layers or restore fewer than it saved. The adapter confirms durable storage at stop. At start it selects the latest local or completed checkpoint and uses the returned Actor's worker assignment to infer `kept`. An active workspace still on its original golden tag has never stopped and reports `MEMORY`. A repeated start after a restore uses the Actor-owned snapshot again.

- A ROOTFS checkpoint or a MEMORY checkpoint assigned to an incompatible runtime yields `FILES`. If the runner expected memory, the triggering request can receive HTTP 409 `sandbox_restarted`. Reinitialize any required processes before retrying.
- ATE can restore only volumes when the template UID changes. The workspace lives on the root filesystem. A volumes-only restore yields `NOTHING` and the runner can discard the sandbox. The adapter rejects VOLUMES as a template preference.
- ATE v1.0.1 does not expose the effective restore fidelity. A compatible runtime is evidence for a memory restore, not proof. An unreported downgrade can escape detection. See [ATE issue 4523](https://github.com/agent-substrate/substrate/issues/4523). Keep the runner and its existing workspaces on the same persistence policy during migration.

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

The router uses port 80 and the ActorTemplate adds `NET_BIND_SERVICE`. Suspension waits for durable storage. See [persistence and fallback](#golden-snapshots-and-workspace-persistence). Code sandboxes and shared volumes are unsupported. The Kind example gives n8n an administrative API credential over internal HTTP. Review credential scope, network access and storage before sharing a deployment.

## GitHub Actions

Push to main or dispatch the workflow to run Go checks and install the adapter with Helm in a disposable Kind cluster. After **Go checks** and **Kind tests** succeed on main, the separate **Publish adapter** workflow publishes only the tested adapter as `ghcr.io/jseguillon/n8n-ate-sandbox-adapater:<commit-sha>`. The workflow verifies the published digest. Enable package write access for GitHub Actions.
