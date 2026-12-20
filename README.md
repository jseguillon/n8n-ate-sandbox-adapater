# Agent Substrate adapter for n8n Sandbox Service

This Go adapter implements the remote workspace lifecycle over authenticated gRPC. Each workspace maps to one Actor. The remote runner sends HTTPS requests directly to the ATE router with its projected client certificate and the adapter's `ate-target-actor` header. The adapter has no workspace HTTP listener.

## Install with Helm

See the [Helm chart](charts/substrate-adapter/README.md) for standalone installation. It uses ATE's projected Service DNS certificate, trust bundle and ServiceAccount token. The remote runner still requires a shared bearer token.

For a separate full-stack Kind deployment with Helm 3.19.4, run the following command using the prerequisites below.

```sh
./scripts/deploy-kind.sh --helm
```

This creates `n8n-ate-helm` with stock n8n, Sandbox Service, the remote runner and ATE. Helm manages only the adapter. The test uses local port 18081 and shares the registry on port 5001 under a separate image path. To access this instance alongside the manifest deployment, use a separate shell.

```sh
export KUBECONFIG=$(mktemp)
kind get kubeconfig --name n8n-ate-helm > "$KUBECONFIG"
helm status substrate-remote-adapter -n sandbox-system
kubectl -n sandbox-system port-forward deployment/n8n 5679:5678
```

Open http://localhost:5679. Rerunning the script rebuilds the adapter and runner. A runner restart can delete workspaces. To upgrade only the adapter, use Helm with the current release values.

## Use the adapter with an existing cluster

Use a Sandbox Service remote runner with daemon mTLS and start/stop support. See [the tested revision](sandbox-service.rev) and [the checkout script](scripts/checkout-service.sh) for the exact protocol version.

Pull the adapter from a successful main build using the full Git commit SHA of that run.

```sh
export ADAPTER_IMAGE="ghcr.io/jseguillon/n8n-ate-sandbox-adapater:${COMMIT_SHA:?Set COMMIT_SHA to the published revision}"
docker pull "$ADAPTER_IMAGE"
```

1. Configure [destination filtering](#workspace-network-access) before connecting the runner. Provision an ATE WorkerPool and Atespace. Configure the [access policy](docs/examples/substrate-remote/access-policy.yaml) for the adapter ServiceAccount.
2. Create the [ActorTemplate](docs/examples/substrate-remote/actor-template.yaml) with the worker selector and the same workspace image digest used by the runner. Wait for its golden tag.
3. Configure the [adapter](docs/examples/substrate-remote/workloads.yaml) and [runner](docs/examples/substrate-remote/runner.yaml) with the identities, Secrets and resource limits described below. Set the adapter image to the published revision. The examples use shell variable substitution.
4. Connect the runner to your Sandbox Service API. The [example API manifest](docs/examples/substrate-remote/sandbox-api.yaml) uses `SANDBOX_API_IMAGE` and expects API configuration and TLS Secrets.

## Try the full stack on Kind

Use a Linux Docker host with Go 1.27.5, Git, Make, Kind, kubectl, crane, jq or gojq, envsubst, OpenSSL, Python 3 and curl. Allow privileged Kind nodes and reserve ports 5001 and 18080. The script builds the API and remote runner from the service checkout and the adapter and workspace from this repository. It installs ATE v1.0.1 and stock n8n 3.5.4.

```sh
make test
./scripts/deploy-kind.sh
```

The script uses the sibling n8n-sandbox-service-substrate checkout at the commit in sandbox-service.rev. Set SERVICE_DIR to select another checkout. Without a checkout it reconstructs the pinned merge from the two public parent commits and checks the Git tree.

[Dockerfile.workspace](Dockerfile.workspace) pins the official n8n sandbox image by digest and installs workflow SDK 1.5.2 for n8n 3.5.4. Match the SDK version when updating n8n. On a fresh install the script pushes the derived image to the Kind registry and passes its digest as `SANDBOX_IMAGE` to both the ActorTemplate and the runner. If you call `deploy-substrate-remote-kind.sh` directly, supply that same digest-pinned image reference.

The Kind test checks offline DNS, public HTTPS and private IP denial. It installs the deployed Assistant manifest in an offline Actor, writes different files in two isolated workspaces, streams execution output, waits for an idle suspend and verifies the Actor UID and file after resume. It deletes its workspaces. A repeat run on an existing Kind deployment reuses the platform, API and workspace image and rebuilds the adapter and runner. Restarting the runner can delete its old workspaces.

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

## Golden ROOTFS snapshots

The adapter requires a ROOTFS ActorTemplate with a ready golden snapshot tag. The Kind installer waits up to five minutes for the template controller. A missing tag makes the adapter temporarily unavailable. A failed build or disabled golden snapshots prevent readiness. Individual workspace suspensions still use synchronous durability.

When switching an existing deployment to a new template with the same image and limits, set `SUBSTRATE_PREVIOUS_ACTOR_TEMPLATE` to the original name before starting the adapter. Keep it set to retain the original Actor name prefix. Existing Actors keep their template. New Actors use the golden template. Update the adapter alone to avoid runner cleanup.

## Workspace network access

The runner selects a native ATE policy when creating each workspace. The adapter honors the runner's mode. Set `SUBSTRATE_ADAPTER_PUBLIC_HOSTS` to a comma-separated list such as `registry.npmjs.org,*.example.org` to restrict both HTTP and TLS. The default `*` allows every public hostname. A leading wildcard matches one DNS label. Policy changes apply to new Actors. A stored policy mismatch blocks resume.

| Sandbox Service request | Actor policy |
| --- | --- |
| `none` | Empty rules. External DNS and outbound connections are denied. |
| `public` | HTTP on port 80 and TLS passthrough on port 443 for public destinations. |

Stock n8n 3.5.4 Assistant requests `public` even for local commands. Existing offline Actors stay offline. Start a new workspace for Internet access. The adapter rejects a different mode on retry and checks the stored policy before resume.

**Destination filtering is required.** ATE hostname rules alone cannot enforce the runner's [blocked ranges](internal/substrateadapter/blocked-cidrs.txt). The [Kind installer](scripts/configure-egress.py) restricts the existing ATE v1.0.1 Envoy DNS cache to IPv4 and adds the exclusions to its resolved address filter for both protocols. This affects every Actor using that ATE deployment. Use a dedicated cluster.

On other installations, enforce equivalent exclusions for resolved addresses and IP literals, disable IPv6 egress and verify the restrictions after ATE upgrades. The adapter rejects unknown requested ranges but cannot inspect the live network configuration. Do not deploy with an unrestricted default gateway.

### Experimental n8n Agents workspace forks

On a dedicated, single-tenant n8n 3.5.4 installation, run `bash scripts/e2e-substrate-remote-kind.sh --local --fork` to create or reuse the disposable `n8n-ate-fork` cluster. Its registry uses port 5002 and its API test uses port 18082. This leaves the cluster running. Redeployment may restart the runner and discard workspaces. Use only disposable data.

The [test overlay](docs/examples/substrate-remote/fork-test.yaml) sets `SUBSTRATE_ADAPTER_AGENT_FORKS=true` and supplies `N8N_SANDBOX_SERVICE_URL` and `N8N_SANDBOX_SERVICE_API_KEY` for cleanup. Keep this option off on shared runners. Only trusted n8n may create sandboxes. A caller who can choose UUIDs can request a related workspace, and the runner does not send tenant or principal identity. Use one adapter, one runner, a dedicated Atespace and one tenant. Reserve private tag names matching `fork-<40 lowercase hex digits>` for this adapter.

1. When n8n requests a new workspace, the adapter looks for the other mode's UUID on that runner. n8n uses the base UUID for public and UUIDv5 of that UUID with the name `egress:none` for offline.
2. The adapter suspends the source synchronously, creates an Atespace-only tag and seeds the new Actor from it. ROOTFS transfers files, including sensitive data. Granting Internet access makes those files accessible to network-enabled code.
3. The adapter installs and reads back the new policy before resume. Once the API has registered the destination, the adapter checks the tenant, mode, source snapshot and destination policy and deletes the old sandbox through Sandbox Service. Cleanup retries every two seconds. Unused private fork tags are collected every 30 seconds after the source disappears and no Actor references the tag.

Allow one spare slot. Finish commands and wait for deletion before switching back. Concurrent switches and writes are unsupported. A failed fork can leave the source suspended. Two pre-existing independent workspaces are left separate because the API can return the existing destination without calling the adapter. A same-ID mode change remains invalid.

The [Node test](scripts/test-agent-fork.cjs) uses the installed n8n agent resolver and workspace ID code with a temporary identity, then calls Sandbox Service directly from the pod. It checks three switches, marker continuity, allowed and blocked HTTPS destinations and removal of the previous ID. It does not exercise browser controls or persist an agent in the n8n database.

## Compatibility

The router uses port 80 and the ActorTemplate adds `NET_BIND_SERVICE`. Suspending a running Actor waits for its ROOTFS snapshot to reach durable storage. Resume preserves files only. Code sandboxes and shared volumes are unsupported. The Kind example gives n8n an administrative API credential over internal HTTP. Review credential scope, network access and storage before sharing a deployment.

## GitHub Actions

Push to main or dispatch the workflow to run Go checks and install the adapter with Helm in a disposable Kind cluster. After **Go checks** and **Kind tests** succeed on main, the separate **Publish adapter** workflow publishes only the tested adapter as `ghcr.io/jseguillon/n8n-ate-sandbox-adapater:<commit-sha>`. The workflow verifies the published digest. Enable package write access for GitHub Actions.
