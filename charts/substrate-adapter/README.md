# Agent Substrate adapter for n8n Sandbox Service

This chart installs one gRPC adapter, its ClusterIP Service on port 9443 and an optional ServiceAccount. The Helm release name is the Service name. Use one release per remote runner. The adapter serializes workspace changes in memory, so upgrades use the Recreate strategy.

## Prerequisites

- Kubernetes with PodCertificateRequest, ClusterTrustBundle and ClusterTrustBundleProjection enabled, plus the Agent Substrate certificate controller. The Kind example uses ATE v1.0.1.
- An Atespace, a WorkerPool and a ready golden ROOTFS ActorTemplate. Match the runner's workspace image digest, CPU and memory. Grant the editor role in that Atespace to `user:system:serviceaccount:<namespace>:<serviceAccount>`. Enable ATE API access in the namespace and allow the adapter ServiceAccount at router ingress in proxy mode.
- Enforce [destination filtering](https://github.com/jseguillon/n8n-ate-sandbox-adapater#workspace-network-access) before connecting a runner. The chart leaves shared ATE configuration to the operator.
- A Secret containing the same bearer token as the remote runner. Use at least 32 characters without surrounding whitespace. Keep the token out of Helm values.

## Install

Proxy mode adds HTTPS port 8443 to the Service. Build the image from this branch and set `ADAPTER_REPOSITORY` and `ADAPTER_TAG` to its location. The default chart image predates the proxy. For direct mode omit `daemonProxy.enabled` and authorize the mTLS-capable runner at ATE ingress instead.

Use a fresh release name. Installing over objects managed by the manifest script can disrupt the existing runner. The example uses the same identities as the repository's Kind setup.

```sh
kubectl create namespace sandbox-system
kubectl label namespace sandbox-system ate.dev/api-access=true
openssl rand -hex 32 | tr -d '\n' | kubectl -n sandbox-system create secret generic substrate-remote-auth --from-file=token=/dev/stdin
openssl rand -hex 32 | tr -d '\n' | kubectl -n sandbox-system create secret generic substrate-proxy-hmac --from-file=key=/dev/stdin
helm upgrade --install substrate-remote-adapter ./charts/substrate-adapter \
  --namespace sandbox-system --wait --timeout 3m \
  --set-string ate.atespace=ci-workspaces \
  --set-string ate.actorTemplate=ci-golden-rootfs \
  --set daemonProxy.enabled=true \
  --set-string image.repository="$ADAPTER_REPOSITORY" --set-string image.tag="$ADAPTER_TAG" \
  --set-string runner.id=substrate-remote-runner-0
```

Skip creation of resources you already provisioned. The [values](values.yaml) support existing identities through `serviceAccount.create=false` and `serviceAccount.name`, private registries through `imagePullSecrets`, and an immutable image through `image.digest`. The default tag is the tested commit in Chart.yaml. Keep `runner.capacity` aligned with the runner. Set `ate.previousActorTemplate` only during a [template migration](https://github.com/jseguillon/n8n-ate-sandbox-adapater#golden-rootfs-snapshots).

## Daemon proxy options

```yaml
daemonProxy:
  enabled: true
  signatureTTL: 15m
  hmac:
    existingSecret: substrate-proxy-hmac
    key: key
  tls:
    enabled: true
    existingSecret: ""  # Reuse the projected Service DNS certificate
```

| Mode | Configuration | Runner trust |
| --- | --- | --- |
| HTTPS with ATE | Keep the values above | Projected Service DNS CA |
| HTTPS with custom PKI | Set `daemonProxy.tls.existingSecret` to a Secret in the release namespace | CA that issued the proxy certificate |
| HTTP on 8080 | Set `daemonProxy.tls.enabled=false` and leave `existingSecret` empty | No application TLS on this hop |

For custom PKI, create a standard TLS Secret with `kubectl create secret tls proxy-server -n sandbox-system --cert=chain.pem --key=key.pem` or point a cert-manager Certificate at the same Secret name. Include the Service DNS name `<release>.<namespace>.svc` in the certificate. The chart mounts `tls.crt` and `tls.key` read-only. The adapter reloads them on new TLS handshakes. Set `SSL_CERT_FILE` on the runner to the **public** CA bundle and coordinate runner updates when rotating roots. The chart installs no issuer or mesh.

HTTP can run behind an Istio sidecar enforcing mTLS or on an isolated test network. Without transport encryption, commands and credentials are visible in transit. HMAC always authenticates the route, including the origin and expiry. It does not sign the body or prevent replay within the validity period. The gRPC listener and outbound ATE mTLS stay enabled in every proxy mode.

Use a positive whole-second duration such as `30s`, `15m` or `2h`. The upstream runner caches the endpoint and does not refresh on expiry. Active sessions longer than the TTL can lose access until suspension and resume. Existing streams continue.

### Signing key

Use two independent Secrets as shown above. The runner and adapter share `substrate-remote-auth/token` for gRPC. Only the adapter receives `substrate-proxy-hmac/key` as `SUBSTRATE_DAEMON_PROXY_HMAC_KEY` in proxy mode. The value must have at least 32 bytes, no surrounding whitespace and differ from the gRPC token. Keep key material out of Helm values. Create this additional Secret before upgrading an existing proxy. Cached signatures made with the old key will fail until the runner receives fresh endpoints. See [rotation details](../../README.md#remote-runner-authentication).

## Identity and rotation

Kubernetes projects credentials into the adapter's read-only identity volume.

| Projection | Path | Purpose |
| --- | --- | --- |
| serviceAccountToken | /ate/token | Authenticate to the ATE API. The adapter reads it on each RPC. |
| clusterTrustBundle | /ate/ca.crt | Verify the ATE API using the live Service DNS roots. |
| podCertificate | /ate/serving.pem | Serve TLS 1.3 to the runner. The adapter reads the combined certificate and private key on each new TLS handshake. |

The runner verifies the gRPC Service DNS name against the projected trust bundle. In proxy mode the adapter uses the additional projected `/ate/router.pem` PodIdentity bundle for outbound mTLS. The runner needs only the trust bundle on this path. No private key or server certificate goes into Helm values. Restart the adapter after changing the shared token or ATE trust roots. Coordinate runner restarts with workspace owners.

| Runner variable | Value for the example |
| --- | --- |
| SSL_CERT_FILE | /ate/ca.crt for the projected certificate or /proxy-ca/ca.crt in the Kind example |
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

The readiness probe checks the TCP listener. Verify the runner is healthy in Sandbox Service and execute a command to check ATE access. For a full install and integration test in a separate Kind cluster, run `./scripts/deploy-kind.sh --helm` from the repository root.
