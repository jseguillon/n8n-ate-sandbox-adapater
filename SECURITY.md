# Workspace isolation

## Configure the shared egress gateway

Apply the n8n blocked ranges to the ATE Envoy gateway for **every** workspace. Keep this filter in place for both offline and public access. Offline Actors also have an empty egress policy. Public Actors can use HTTP on port 80 and TLS passthrough on port 443.

The [Remote Runtime contract](internal/pb/remoteruntime.pb.go) requires public access to exclude every requested CIDR. The adapter neither reads the live gateway configuration nor applies `blocked_cidrs` per request. A successful response can leave a requested destination reachable if the operator has omitted it from Envoy.

1. Review the [runner's IPv4 exclusions](https://github.com/n8n-io/n8n-sandbox-service/blob/service/v1.20.0/internal/runner/runtime/netpolicy/private_ranges.go) for every deployed runner version. Block their union and any additional internal networks, including node, Pod and Service ranges.
2. Enforce the exclusions for IP literals and resolved addresses on both HTTP and TLS paths. Cover IPv4-mapped IPv6 addresses, disable IPv6 egress and prevent direct routes around the gateway.
3. Before admitting workspaces and after upgrades, test with a controlled internal endpoint by address and DNS name. Verify that both modes deny access. Verify that only public workspaces can reach an allowed external endpoint.

The [Kind installer](scripts/configure-egress.py) uses the [example ranges](docs/examples/kind/substrate/blocked-cidrs.txt) in the shared Envoy DNS cache and restricts lookups to IPv4. Use a dedicated ATE deployment because this affects all Actors on the gateway. Review [Substrate issue 4338](https://github.com/agent-substrate/substrate/issues/4338) on default address filtering and [issue 1736](https://github.com/agent-substrate/substrate/issues/1736) on CIDR exclusions.

## Set resource limits

Set CPU and memory in the [ActorTemplate](docs/examples/kind/substrate/actor-template.yaml). The adapter cannot enforce a process count per Actor. If workloads require distinct resource limits or network exclusions, isolate them in deployments with suitable controls. See [request limitations](README.md#limitations).

## Verify the workspace runtime

Pin a trusted workspace image by digest in the ActorTemplate and restrict who can edit it. The runner setting cannot prevent a different image from running.

The adapter checks the template's daemon command, health probe and capability settings. Operators must verify the effective UID and GID (1000), `no-new-privileges`, and write access to `/home/user`, `/work`, `/tmp` and `/dev/shm` inside the workspace. The daemon relies on network isolation. Restrict router access to the runner identity and prevent direct access from other workloads.
