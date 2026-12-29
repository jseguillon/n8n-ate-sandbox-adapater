# Agent Substrate adapter for n8n Sandbox Service

This Go adapter implements the remote workspace lifecycle over authenticated gRPC. Each workspace maps to one Actor. The remote runner sends HTTPS requests directly to the ATE router with its projected client certificate and the adapter's `ate-target-actor` header. The adapter has no workspace HTTP listener.

## Implementation plan

Checked items are implemented in this branch.

- [x] **Proof of concept.** Run stock n8n with a custom Sandbox Service build that supports mTLS from the remote runner to the ATE router and workspace stop and resume.
- [x] **Unmodified upstream Sandbox Service.** Use the released API and remote runner with daemon mTLS and workspace stop/start.
- [ ] **Adapter scalability.** Allow independent workspaces to suspend and resume concurrently while protecting each workspace within one adapter process.
- [ ] **mTLS from the remote runner to the adapter.** Verify the runner’s client certificate on the gRPC connection using a CA independent of ATE. Keep bearer authentication enabled.
- [ ] **Remote runner configuration.** Document the gRPC address, shared token and TLS environment variables for both sides in one place.
- [ ] **Adapter metrics.** Expose Prometheus metrics for adapter lock waits, local rejections, workspace bindings and the Go process.

The Kind deployment uses [Sandbox Service 1.20.0](https://github.com/n8n-io/n8n-sandbox-service/releases/tag/service/v1.20.0). The runner presents its projected ATE client credential directly to the router. Both `SANDBOX_RUNNER_REMOTE_DAEMON_CERT_FILE` and `SANDBOX_RUNNER_REMOTE_DAEMON_KEY_FILE` point to `/ate/bundle.pem`. Set `SANDBOX_RUNNER_REMOTE_DAEMON_CA_FILE` to `/ate/ca.crt`.

## Install with Helm

See the [Helm chart](charts/substrate-adapter/README.md) for standalone installation. It uses ATE's projected Service DNS certificate, trust bundle and ServiceAccount token. The remote runner still requires a shared bearer token.

For the full stack, see [Try the full stack on Kind](#try-the-full-stack-on-kind).

## Use the adapter with an existing cluster

Use a Sandbox Service remote runner with daemon mTLS and start/stop support.

Pull the adapter from a successful main build using the full Git commit SHA of that run.

```sh
export ADAPTER_IMAGE="ghcr.io/jseguillon/n8n-ate-sandbox-adapater:${COMMIT_SHA:?Set COMMIT_SHA to the published revision}"
docker pull "$ADAPTER_IMAGE"
```

1. Configure [destination filtering](#workspace-network-access) before connecting the runner. Provision an ATE [WorkerPool](docs/examples/kind/substrate/worker-pool.yaml) and Atespace. Configure the [access policy](docs/examples/kind/substrate/access-policy.yaml) for the adapter ServiceAccount.
2. Create the [ActorTemplate](docs/examples/kind/substrate/actor-template.yaml) with the worker selector and your chosen workspace image pinned by digest. Wait for its golden tag.
3. Configure the [adapter](charts/substrate-adapter/README.md) and [runner values](docs/examples/kind/n8n-sandbox-service/values.yaml) with the identities, Secrets and resource limits described below. Set the adapter image to the published revision. The examples use shell variable substitution.
4. Connect the runner to your Sandbox Service API. The [Kind values](docs/examples/kind/n8n-sandbox-service/values.yaml) show the auth Secret keys and cert-manager Issuer expected by the official chart. They disable API persistence for testing.

## Try the full stack on Kind

Use a Linux Docker host with Go 1.27.5, Git, Make, Helm 3, Kind 0.33.0, kubectl, Docker Buildx, sha256sum, jq or gojq, envsubst, OpenSSL, Python 3 and curl. Allow privileged Kind nodes and reserve ports 5001 and 18081. The installer deploys ATE v1.0.1 and stock n8n 3.5.4.

### Local Docker registry

The Kind installer uses **one extra Docker container outside Kubernetes**. The [ATE cluster creation script](https://github.com/agent-substrate/substrate/blob/v1.0.1/hack/create-kind-cluster.sh#L54-L71) starts or reuses `registry:3`. Our installer names it `n8n-ate-registry`. It can remain running after you delete a Kind cluster.

- `kind load docker-image` imports the adapter directly into the nodes. Only the workspace is pushed to `localhost:5001`.
- On the Kind network, `kind-registry:5000` is the [address atelet expects](https://github.com/agent-substrate/substrate/blob/v1.0.1/manifests/ate-install/kind/atelet/kustomization.yaml#L34). The name is an alias for the same container. Atelet pulls workspace images into its own cache, so `kind load docker-image` alone cannot supply them.
- Kubernetes pulls the Sandbox Service API and remote runner directly from Docker Hub by release tag.

The installer stops if an object named `kind-registry` already exists or if the existing registry lacks the expected port mapping. This prevents the upstream script from replacing a registry with a different port.

### Run the Kind test

```sh
make test
./scripts/deploy-kind.sh
```

The Kind installer creates `n8n-ate-helm` and installs the API and remote runner with the [official Sandbox Service chart 0.19.11](https://github.com/n8n-io/n8n-sandbox-service/tree/service/v1.20.0/charts/n8n-sandbox-service). The chart requests all four API and runner certificates from the [Kind cert-manager issuer](docs/examples/kind/certs/sandbox-ca.yaml). The adapter chart uses the ATE projected Service DNS certificate.

The [values](docs/examples/kind/n8n-sandbox-service/values.yaml) select the official remote runner image, disable Sysbox scheduling and runtime settings, and project the ATE credentials. The chart names the StatefulSet `sandbox-sysbox-runner`. The registration test checks the number of healthy runners.

Chart 0.19.11 lacks runner ServiceAccount and security context values. The installer starts with zero runner replicas, creates the [ServiceAccount](docs/examples/kind/n8n-sandbox-service/runner-service-account.yaml) authorized by ATE, applies [runner-patch.yaml](docs/examples/kind/n8n-sandbox-service/runner-patch.yaml) with `kubectl patch`, then scales to one. The patch and scale are outside Helm. Recheck both before upgrading a live release. Restarting a runner can delete workspaces.

Helm pulls `oci://ghcr.io/n8n-io/n8n-sandbox-service/n8n-sandbox-service` directly from GHCR. No Sandbox Service checkout or build is required. See the [remote adapter guide](https://github.com/n8n-io/n8n-sandbox-service/blob/service/v1.20.0/docs/remote-runtime-adapter-guide.md) for the protocol.

Keep the API, runner and workspace base on the same release. Use a fresh cluster for upgrades. The installer exits if the target Kind cluster already exists.

[Dockerfile.workspace](Dockerfile.workspace) pins the official n8n sandbox image by digest and installs workflow SDK 1.5.2 for n8n 3.5.4. Match the SDK version when updating n8n. On a fresh install the script pushes the derived image to the Kind registry and passes its digest as `SANDBOX_IMAGE` to both the ActorTemplate and the runner. If you call `deploy-substrate-remote-kind.sh` directly, supply that same digest-pinned image reference.

The Kind test checks offline DNS, public HTTPS and private IP denial. It installs the deployed Assistant manifest in an offline Actor, writes different files in two isolated workspaces, streams execution output, waits for an idle suspend and verifies the Actor UID and file after resume. Test workspaces are left to suspend naturally. Restarting the runner can delete its workspaces.

The [official n8n chart 2.1.0](https://github.com/n8n-io/n8n-hosting/tree/v2.1.0/charts/n8n) uses [these Kind values](docs/examples/kind/n8n/values.yaml) for a single n8n 3.5.4 pod. SQLite uses a 1 GiB PVC. Keep the `n8n-encryption` Secret with the database. The sandbox API key comes from the existing Sandbox Service Secret.

Open http://localhost:5678 after running these commands in a separate shell.

```sh
export KUBECONFIG=$(mktemp)
kind get kubeconfig --name n8n-ate-helm > "$KUBECONFIG"
helm status sandbox -n sandbox-system
helm status substrate-remote-adapter -n sandbox-system
helm status n8n -n sandbox-system
kubectl -n sandbox-system port-forward deployment/n8n-main 5678:5678
```

Use `kubectl -n sandbox-system get pods` and `kubectl -n sandbox-system logs sts/sandbox-sysbox-runner` to diagnose registration. For failed creates check the adapter logs, the WorkerPool in sandbox-workers, the template image digest and the router client identity. For an incomplete install inspect the cluster before removing it and retrying.

To delete a cluster and its data, use `kind delete cluster --name n8n-ate-helm`. Keep the registry while another cluster uses it. Deleting the Kind cluster also removes its local SQLite storage.

## Shared runners

Use a dedicated Atespace for each adapter. Several n8n runners can share the adapter. Each runner keeps its own in-memory inventory.

- **Create.** Sandbox Service supplies the sandbox UUID. The adapter names the Actor using the egress prefix (`off-` or `web-`), the UUID without dashes and the creating runner's `runner_id` if supplied. The name is visible in ATE and routing headers.
- **List.** Each runner requests its own sandboxes for capacity reporting and startup cleanup. The adapter matches every requested label. An empty filter lists all recognized workspaces in the Atespace.
- **Get, start, stop and delete.** For authenticated calls, the adapter looks up the sandbox by UUID in its Atespace. It does not check the calling runner's ID or the Actor's template.
- **Execute commands.** The runner sends commands directly to the ATE router using the `ate-target-actor` header supplied by the adapter.

For example, if runner 0 creates a sandbox and runner 1 has no local record of it, runner 1 returns `ErrSandboxNotFound` when asked to wake it. The request never reaches the adapter.

The shared adapter cannot find Actors whose names contain a runner-specific hash. Keep these Actors in a separate Atespace and leave their adapter running until Sandbox Service has deleted all corresponding sandboxes. Suspended sandboxes still need that adapter to resume.

## Limitations

### Workspace image and environment

The operator selects the workspace image in the [ActorTemplate](docs/examples/kind/substrate/actor-template.yaml). The n8n runner still requires `SANDBOX_RUNNER_REMOTE_SANDBOX_IMAGE` in `name@sha256:<digest>` form. The adapter ignores the image reference and digest in `CreateSandbox`. Changing the runner setting alone has no effect on the image ATE starts.

The [n8n contract](https://github.com/n8n-io/n8n-sandbox-service/blob/service/v1.20.0/proto/remoteruntime/v1/remoteruntime.proto) requires the requested digest. Operators who need that guarantee must pin the same image on both sides. Kind uses the [derived workspace image](Dockerfile.workspace) for both.

A custom image must provide a compatible sandbox daemon. Every requested `env` entry must already have the same value in the template. The adapter rejects other entries with `InvalidArgument`.

### Resources and network access

A successful `CreateSandbox` call does not confirm that the deployment enforces every requested limit.

| Request field | Effective control |
| --- | --- |
| `cpu_percent`, `memory_bytes` | The [ActorTemplate](docs/examples/kind/substrate/actor-template.yaml) sets CPU and memory. The adapter ignores per-sandbox values. |
| `pids_limit` | The adapter cannot enforce a per-sandbox process limit. |
| `blocked_cidrs` | The operator configures a shared [Envoy destination filter](SECURITY.md). The adapter ignores the requested list. |
| `disk_bytes` | The adapter accepts only zero, which means no disk limit. |

### Disk usage

The pinned Substrate release enforces **no per-Actor disk quota** on the writable root filesystem. A single workspace can fill the node's disk and disrupt every other Actor on that node.

Track [Substrate issue #3602](https://github.com/agent-substrate/substrate/issues/3602) and upgrade as soon as a release supports this quota on gVisor. Verify that writes to the workspace root filesystem stop at the configured limit, including after resume. The [proposed DurableDir limit](https://github.com/agent-substrate/substrate/pull/4717) covers only those volumes. The example workspace writes directly to the root filesystem.

### Inventory labels

Labels are key-value pairs used by `ListSandboxes`. The n8n 1.20.0 remote runner sends only `runner_id` for inventory and cleanup. The adapter recovers it from the Actor name. Extra labels such as `project=alpha` live only in the replica that created the Actor. After a restart or on another replica, a filter on that label misses the sandbox even though its UUID still works.

The runner deletes its own sandboxes at shutdown and startup. Give each runner a stable, unique ID. Two runners with the same ID can delete each other's workspaces.

**Runner IDs are limited to 26 characters.** The Sandbox Service chart uses the full pod name, including the StatefulSet ordinal. For example, `sandbox-sysbox-runner-0` uses 23 characters. Allow room for the highest ordinal you plan to run.

ATE limits Actor names to 63 characters. The four-character prefix, 32 hexadecimal UUID digits and one separator use 37 characters. The adapter applies the remaining 26-character limit to both public and offline workspaces.

Runner IDs (`runner_id`) must contain only lowercase ASCII letters, digits and hyphens. They must start and end with a letter or digit. The adapter rejects invalid or oversized IDs with gRPC `InvalidArgument` before creating the Actor.

### Concurrent operations and resume status

- **Independent workspaces can block each other.** Each adapter process uses one lock for all creates, starts, stops and deletes. A slow snapshot can delay a different workspace. The lock does not coordinate replicas.
- **`StartSandbox` always reports `kept=FILES`.** After a ROOTFS restore, only files are guaranteed. For a running sandbox that has never stopped, n8n expects `MEMORY`. The response cannot distinguish these cases.

## Deployment contract

See the [runner values](docs/examples/kind/n8n-sandbox-service/values.yaml) and [adapter chart](charts/substrate-adapter/README.md). Give the adapter ServiceAccount editor access only in its own Atespace. Mount the ATE API trust bundle and projected token, a gRPC server certificate and the shared adapter token. Allow only the runner identity at router ingress. The generated Go bindings in internal/pb come from the pinned service protocol.

## Idle suspension

The Sandbox Service API chooses when to suspend an idle general workspace. The Kind test shortens the API timers for integration tests. It sets `SANDBOX_API_IDLE_STOP_AFTER=18s`, `SANDBOX_API_ACTIVITY_WRITE_INTERVAL=1s` and `SANDBOX_API_IDLE_SWEEP_INTERVAL=2s`. The API allows two write intervals for activity updates and checks every two seconds. Expect a stop request about 20–22 seconds after the last activity, plus checkpoint time. The upstream API defaults to one hour of idle time.

The runner forwards StopSandbox. The adapter immediately requests synchronous suspension from ATE and waits for durable storage. Configure the idle window on the Sandbox Service API. The adapter chart has no idle timeout.

## Workspace capacity

The adapter always reports `capacity_total: 0` and applies no workspace quota. Kind sets `runner.config.capacityTotal` to `"0"` in the Sandbox Service chart, so runners also accept workspaces without a fixed limit. Each runner reports its own `capacity_used`, including suspended workspaces. Check both fields with `GET /admin/runners`.

ATE places running Actors on workers. The adapter forwards ATE errors, including `ResourceExhausted`, with their original message. Placement can fail after ATE creates the Actor. The n8n `CAPACITY_EXHAUSTED` response would incorrectly imply that nothing was created.

If ATE reports `no worker has room for the actor`, check the WorkerPool separately. Fresh local Kind deployments use three workers, each requesting 1 CPU and 4 GiB of memory with a 3 CPU limit. Set `ATE_WORKER_COUNT` before first deployment on smaller hosts. CI uses one worker. To add capacity to an existing installation without restarting the runner, increase the WorkerPool replica count.

With one worker (`ATE_WORKER_COUNT=1`), the Kind test fills all three CPUs and checks that Sandbox Service returns HTTP 500 with the ATE `ResourceExhausted` message. After idle suspension, the test creates another workspace and runs a command in it.

```sh
kubectl -n sandbox-workers patch workerpool n8n-workspaces --type=merge -p '{"spec":{"replicas":3}}'
kubectl -n sandbox-workers get workerpool
```

## Golden ROOTFS snapshots

The adapter requires a ROOTFS ActorTemplate with a ready golden snapshot tag. The Kind installer waits up to five minutes for the template controller. A missing tag makes the adapter temporarily unavailable. A failed build or disabled golden snapshots prevent readiness. Individual workspace suspensions still use synchronous durability.

The configured ActorTemplate applies to new Actors. Existing Actors keep their template and remain accessible by UUID. Update the adapter alone to avoid runner cleanup.

## Workspace network access

The operator must [configure Envoy destination filtering](SECURITY.md) for the entire ATE deployment. Both modes share the same blocked IP ranges. The runner selects an additional Actor policy at creation.

| Sandbox Service request | Actor policy |
| --- | --- |
| `none` | Empty rules. External DNS and outbound connections are denied. |
| `public` | HTTP on port 80 and TLS passthrough on port 443, subject to the shared filter. |

Stock n8n 3.5.4 Assistant requests `public` even for local commands. Existing offline Actors stay offline. Start a new workspace for Internet access. The adapter rejects a different mode on retry and checks the stored policy before resume.

## Compatibility

The adapter supports workspace sandboxes without volume mounts. It does not implement `PutVolume` or code sandboxes. See the [n8n adapter guide](https://github.com/n8n-io/n8n-sandbox-service/blob/service/v1.20.0/docs/remote-runtime-adapter-guide.md) for the contract.

The template starts `sandbox-daemon` on port 80 with `NET_BIND_SERVICE`. This differs from the stock image command on port 8081 and the capability-free profile. Review the [isolation requirements](SECURITY.md).

The Kind example gives n8n an administrative API credential over internal HTTP. Review credential scope, network access and storage before sharing a deployment.

## GitHub Actions

Push to main or dispatch the workflow to run Go checks and install the adapter with Helm in a disposable Kind cluster. After **Go checks** and **Kind tests** succeed on main, the separate **Publish adapter** workflow publishes only the tested adapter as `ghcr.io/jseguillon/n8n-ate-sandbox-adapater:<commit-sha>`. The workflow verifies the published digest. Enable package write access for GitHub Actions.
