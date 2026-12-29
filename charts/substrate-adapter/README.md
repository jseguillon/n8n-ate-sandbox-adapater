# Agent Substrate adapter for n8n Sandbox Service

This chart installs one gRPC adapter, its ClusterIP Service on port 9443 and an optional ServiceAccount. The Helm release name is the Service name. Runners in the same trust domain can share a release. The adapter serializes workspace changes in memory, so upgrades use the Recreate strategy.

## Prerequisites

- Kubernetes with PodCertificateRequest, ClusterTrustBundle and ClusterTrustBundleProjection enabled, plus the Agent Substrate certificate controller. The Kind example uses ATE v1.0.1.
- A dedicated Atespace, a WorkerPool and a ready golden ROOTFS ActorTemplate. Match the runner's workspace image digest, CPU and memory. Grant the editor role in that Atespace to `user:system:serviceaccount:<namespace>:<serviceAccount>`. Enable ATE API access in the namespace and allow the runner at router ingress.
- Enforce [destination filtering](https://github.com/jseguillon/n8n-ate-sandbox-adapater#workspace-network-access) before connecting a runner. The chart leaves shared ATE configuration to the operator.
- A Secret containing the same bearer token as the remote runner. Use at least 32 characters without surrounding whitespace. Keep the token out of Helm values.

## Install

Use a fresh release name. Reusing resources managed outside Helm can disrupt an active runner. The example uses the same identities as the repository's Kind setup.

```sh
kubectl create namespace sandbox-system
kubectl label namespace sandbox-system ate.dev/api-access=true
openssl rand -hex 32 | tr -d '\n' | kubectl -n sandbox-system create secret generic substrate-remote-auth --from-file=token=/dev/stdin
helm upgrade --install substrate-remote-adapter ./charts/substrate-adapter \
  --namespace sandbox-system --wait --timeout 3m \
  --set-string ate.atespace=n8n-workspaces \
  --set-string ate.actorTemplate=n8n-golden-rootfs
```

Skip creation of resources you already provisioned. The [values](values.yaml) support existing identities through `serviceAccount.create=false` and `serviceAccount.name`, private registries through `imagePullSecrets`, and an immutable image through `image.digest`. The default tag is the tested commit in Chart.yaml.

The adapter always reports `capacity_total: 0`. Set `runner.config.capacityTotal` in the Sandbox Service chart to limit workspaces per runner. The Kind example uses `"0"` for unlimited admission. ATE worker resources still limit concurrent execution.

## Identity and rotation

Kubernetes projects three credentials into the adapter's read-only identity volume.

| Projection | Path | Purpose |
| --- | --- | --- |
| serviceAccountToken | /ate/token | Authenticate to the ATE API. The adapter reads it on each RPC. |
| clusterTrustBundle | /ate/ca.crt | Verify the ATE API using the live Service DNS roots. |
| podCertificate | /ate/serving.pem | Serve TLS 1.3 to the runner. The adapter reads the combined certificate and private key on each new TLS handshake. |

The runner must verify the Service DNS name against the same Service DNS trust bundle. Its separate PodIdentity certificate authenticates it to the router. No private key or server certificate goes into Helm values. Restart the adapter after changing the shared token or ATE trust roots. Coordinate runner restarts with workspace owners.

| Runner variable | Value for the example |
| --- | --- |
| SANDBOX_RUNNER_REMOTE_ADAPTER_ADDR | substrate-remote-adapter.sandbox-system.svc:9443 |
| SANDBOX_RUNNER_REMOTE_ADAPTER_CA_FILE | /ate/ca.crt from the projected Service DNS trust bundle |
| SANDBOX_RUNNER_REMOTE_ADAPTER_TOKEN | secretKeyRef to substrate-remote-auth, key token |

## Verify

```sh
helm lint --strict charts/substrate-adapter
helm status substrate-remote-adapter -n sandbox-system
kubectl -n sandbox-system get pods -l app.kubernetes.io/instance=substrate-remote-adapter
kubectl -n sandbox-system get podcertificaterequests
```

The readiness probe checks the TCP listener. Verify the runner is healthy in Sandbox Service and execute a command to check ATE access. For a full install and integration test in a separate Kind cluster, run `./scripts/deploy-kind.sh` from the repository root.

## External PostgreSQL

Leave `postgres.existingSecret` empty for name-based discovery. For a fresh
Atespace, follow the [mapping store setup](../../docs/postgres/README.md)
and set this value to the name of a Secret with a `url` key. Select an
adapter image built with PostgreSQL support. The chart installs no database.
