#!/usr/bin/env bash
# The upstream chart uses the Kind issuer for all API and runner certificates.
set -euo pipefail
context="kind-${KIND_CLUSTER:?}"
k() { kubectl --kubeconfig "${KUBECONFIG:?}" --context "$context" -n "${SERVICE_NS:?}" "$@"; }

helm upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager \
	--version v1.22.0 --kube-context "$context" --namespace cert-manager --create-namespace \
	--set crds.enabled=true --wait --timeout 5m

k apply -f docs/examples/substrate-remote/kind-certificates.yaml
certificates=(issuer/sandbox-ca)
if [[ ${deploy_mode:-manifest} == manifest ]]; then
	# Helm installations of the adapter use ATE's projected Service DNS certificate.
	k apply -f - <<YAML
apiVersion: cert-manager.io/v1
kind: Certificate
metadata:
  name: substrate-remote-adapter
spec:
  secretName: substrate-remote-tls
  issuerRef:
    name: sandbox-ca
  dnsNames: [substrate-remote-adapter.$SERVICE_NS.svc]
  usages: [server auth]
YAML
	certificates+=(certificate/substrate-remote-adapter)
fi
k wait --for=condition=Ready --timeout=180s "${certificates[@]}"
