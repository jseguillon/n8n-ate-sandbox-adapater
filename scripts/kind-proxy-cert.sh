#!/usr/bin/env bash
# Provision an isolated CA for the Kind example. Keep the CA private key in cert-manager.
set -euo pipefail
: "${KUBECONFIG:?}" "${KIND_CLUSTER:?}" "${SERVICE_NS:?}"
k() { kubectl --context "kind-$KIND_CLUSTER" "$@"; }
if [[ -z $(k get crd certificates.cert-manager.io --ignore-not-found -o name) ]]; then
	manifest=$(mktemp)
	trap 'rm -f "$manifest"' EXIT
	curl -fsSL https://github.com/cert-manager/cert-manager/releases/download/v1.22.0/cert-manager.yaml -o "$manifest"
	echo "31988d40b809e2a07393c3fbcb954601bc262fb50e2c6bfb394f8acf57a348fd  $manifest" | sha256sum --check
	k apply --server-side -f "$manifest"
	for deployment in cert-manager cert-manager-webhook cert-manager-cainjector; do
		k -n cert-manager rollout status "deployment/$deployment" --timeout=240s
	done
fi
objects=$(envsubst <docs/examples/substrate-remote/proxy-certificate.yaml)
for attempt in {1..30}; do
	if k -n "$SERVICE_NS" apply -f - <<<"$objects"; then break; fi
	if ((attempt == 30)); then exit 1; fi
	sleep 2
done
k -n "$SERVICE_NS" wait --for=condition=Ready certificate/substrate-proxy-server certificate/substrate-adapter-grpc certificate/substrate-runner-client --timeout=180s
k -n "$SERVICE_NS" get secret substrate-proxy-root -o jsonpath='{.data.tls\.crt}' | base64 -d |
	k -n "$SERVICE_NS" create configmap substrate-proxy-trust --from-file=ca.crt=/dev/stdin --dry-run=client -o yaml |
	k -n "$SERVICE_NS" apply -f -
