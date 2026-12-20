# Agent Substrate adapter for n8n Sandbox Service

This chart installs one gRPC adapter, its ClusterIP Service on port 9443 and an optional ServiceAccount. The Helm release name is the Service name. Use one release per remote runner. The adapter serializes workspace changes in memory, so upgrades use the Recreate strategy.

## Prerequisites

- Kubernetes with PodCertificateRequest, ClusterTrustBundle and ClusterTrustBundleProjection enabled, plus the Agent Substrate certificate controller. The Kind example uses ATE v1.0.1.
- An Atespace, a WorkerPool and a ready golden ROOTFS ActorTemplate. Match the runner's workspace image digest, CPU and memory. Grant the editor role in that Atespace to `user:system:serviceaccount:<namespace>:<serviceAccount>`. Enable ATE API access in the namespace and allow the runner at router ingress.
- Enforce [destination filtering](https://github.com/jseguillon/n8n-ate-sandbox-adapater#workspace-network-access) before connecting a runner. The chart leaves shared ATE configuration to the operator.
- A Secret containing the same bearer token as the remote runner. Use at least 32 characters without surrounding whitespace. Keep the token out of Helm values.

## Install

Use a fresh release name. Installing over objects managed by the manifest script can disrupt the existing runner. The example uses the same identities as the repository's Kind setup.

```sh
kubectl create namespace sandbox-system
kubectl label namespace sandbox-system ate.dev/api-access=true
openssl rand -hex 32 | tr -d '\n' | kubectl -n sandbox-system create secret generic substrate-remote-auth --from-file=token=/dev/stdin
helm upgrade --install substrate-remote-adapter ./charts/substrate-adapter \
  --namespace sandbox-system --wait --timeout 3m \
  --set-string ate.atespace=ci-workspaces \
  --set-string ate.actorTemplate=ci-golden-rootfs \
  --set-string runner.id=substrate-remote-runner-0
```

Skip creation of resources you already provisioned. The [values](values.yaml) support existing identities through `serviceAccount.create=false` and `serviceAccount.name`, private registries through `imagePullSecrets`, and an immutable image through `image.digest`. The default tag is the tested commit in Chart.yaml. Keep `runner.capacity` aligned with the runner. Set `ate.previousActorTemplate` only during a [template migration](https://github.com/jseguillon/n8n-ate-sandbox-adapater#golden-rootfs-snapshots).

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

## Require runner mTLS

The Helm Kind installation enables runner mTLS. Standalone installs keep server TLS and bearer authentication by default. To require a client certificate, set `runner.mtls.enabled=true` and supply an explicit `image.digest` or `image.tag` built with runner mTLS support. The pinned default image predates the feature. An older image can ignore the new environment variables. Verify client rejection before admitting traffic.

1. Project a PodIdentity credential for the runner with signer `podidentity.podcert.ate.dev/identity`. Set both `SANDBOX_RUNNER_REMOTE_ADAPTER_CERT_FILE` and `SANDBOX_RUNNER_REMOTE_ADAPTER_KEY_FILE` to its PEM bundle. Kind reuses `/ate/bundle.pem`. Keep the Service DNS CA file and shared bearer token configured.
2. Set `runner.mtls.namespace` (defaults to the release namespace), `runner.mtls.serviceAccount` and `runner.mtls.trustDomain` to match the runner identity. Enable mTLS on the adapter after the runner is configured. Plan any runner replacement around workspace retention.
3. Check that the runner registers and that a client without a certificate cannot complete an RPC. A certificate for another ServiceAccount must also fail.

The adapter requires a chain trusted by the projected PodIdentity roots and a single URI SAN equal to the expected SPIFFE ID. The Kind runner SPIFFE ID is `spiffe://cluster.local/ns/sandbox-system/sa/substrate-remote-runner`. Use a dedicated runner ServiceAccount. The adapter loads client trust roots at startup. Restart it after replacing those roots.

Outside Helm set `SUBSTRATE_ADAPTER_CLIENT_CA_FILE` and `SUBSTRATE_ADAPTER_RUNNER_SPIFFE_ID` together. Omitting both keeps server TLS plus the bearer token. Partial configuration fails at startup.

## Verify

```sh
helm lint --strict charts/substrate-adapter
helm status substrate-remote-adapter -n sandbox-system
kubectl -n sandbox-system get pods -l app.kubernetes.io/instance=substrate-remote-adapter
kubectl -n sandbox-system get podcertificaterequests
```

The readiness probe checks the TCP listener. Verify the runner is healthy in Sandbox Service and execute a command to check ATE access. For a full install and integration test in a separate Kind cluster, run `./scripts/deploy-kind.sh --helm` from the repository root.
