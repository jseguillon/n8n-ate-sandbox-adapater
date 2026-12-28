#!/usr/bin/env bash
# Deploy to a new cluster or the cluster just prepared by the Kind test.
set -euo pipefail

if ! command -v kind >/dev/null; then
	echo 'Kind (kind) is not on PATH. Install it: https://kind.sigs.k8s.io/docs/user/quick-start/#installation' >&2
	exit 1
fi

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"
: "${KIND_CLUSTER:=substrate-remote}"
: "${SERVICE_NS:=sandbox-system}"
: "${ATESPACE:=substrate-remote}"
: "${ACTOR_TEMPLATE:=substrate-remote-golden-rootfs}"
: "${ATE_WORKLOAD:=substrate-remote}"
: "${SANDBOX_IMAGE:?Set SANDBOX_IMAGE to the workspace image digest used by the ActorTemplate}"
: "${ROUTER_ORIGIN:=https://atenet-router.ate-system.svc:443}"
: "${ATE_API_ENDPOINT:=api.ate-system.svc:443}"
: "${ATE_TOKEN_AUDIENCE:=api.ate-system.svc}"
: "${RUNNER_ID:=sandbox-sysbox-runner-0}"
: "${ADAPTER_IMAGE:=n8n-substrate-adapter:kind}"
[[ $SANDBOX_IMAGE =~ @sha256:[a-f0-9]{64}$ ]] || {
	echo "SANDBOX_IMAGE must be pinned by digest" >&2
	exit 1
}
[[ $ROUTER_ORIGIN =~ ^https://[a-zA-Z0-9.-]+:[0-9]+$ ]] || {
	echo "Set an HTTPS router origin and explicit HTTPS port" >&2
	exit 1
}

export SERVICE_NS ATESPACE ACTOR_TEMPLATE ATE_WORKLOAD SANDBOX_IMAGE ROUTER_ORIGIN
export ATE_API_ENDPOINT ATE_TOKEN_AUDIENCE RUNNER_ID ADAPTER_IMAGE
for tool in kubectl helm docker envsubst make; do
	command -v "$tool" >/dev/null || {
		echo "Missing required tool: $tool" >&2
		exit 1
	}
done

if ! kind_clusters=$(kind get clusters); then
	echo 'Could not list Kind clusters. Check that the Docker daemon is running and accessible.' >&2
	exit 1
fi

# Use credentials from Kind without switching the user's current context.
kubeconfig_dir=$(mktemp -d)
trap 'rm -rf -- "$kubeconfig_dir"' EXIT
kubeconfig="$kubeconfig_dir/config"
if grep -Fxq -- "$KIND_CLUSTER" <<<"$kind_clusters"; then
	[[ ${1:-} == --prepared ]] || {
		echo "Kind cluster $KIND_CLUSTER already exists. Use a fresh cluster." >&2
		exit 1
	}
	cp "${KUBECONFIG:?Missing prepared Kind kubeconfig}" "$kubeconfig"
elif [[ ${1:-} == --prepared ]]; then
	echo "Prepared Kind cluster $KIND_CLUSTER is missing." >&2
	exit 1
else
	printf 'Creating Kind cluster %s\n' "$KIND_CLUSTER"
	kind create cluster --name "$KIND_CLUSTER" --kubeconfig "$kubeconfig" --wait 120s --config - <<'YAML'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
featureGates:
  ClusterTrustBundle: true
  ClusterTrustBundleProjection: true
  PodCertificateRequest: true
runtimeConfig:
  certificates.k8s.io/v1beta1: "true"
YAML
fi

export KIND_CLUSTER KUBECONFIG="$kubeconfig"
context="kind-$KIND_CLUSTER"
assets=docs/examples/substrate-remote
namespace=$(kubectl --context "$context" get namespace --ignore-not-found "$SERVICE_NS" \
	-o 'go-template={{.metadata.name}}{{with index .metadata.labels "n8n.io/substrate-remote-setup"}} {{.}}{{end}}')
case "$namespace" in
'' | "$SERVICE_NS pending" | "$SERVICE_NS platform-ready")
	bash scripts/bootstrap-substrate-remote-kind.sh
	;;
esac
kubectl --context "$context" -n "$SERVICE_NS" get secret substrate-remote-auth substrate-remote-api-env -o name >/dev/null

helm upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager \
	--version v1.22.0 --kube-context "$context" \
	--namespace cert-manager --create-namespace --set crds.enabled=true --wait --timeout 5m
kubectl --context "$context" -n "$SERVICE_NS" apply -f "$assets/kind-certificates.yaml"
kubectl --context "$context" -n "$SERVICE_NS" wait --for=condition=Ready --timeout=180s issuer/sandbox-ca

envsubst <"$assets/n8n-sandbox-service-values.yaml" >"$kubeconfig_dir/service-values.yaml"
# Limit the short retention window to a disposable GitHub-hosted cluster.
if [[ ${RUNNER_ENVIRONMENT:-} == github-hosted && $KIND_CLUSTER == n8n-remote-* ]]; then
	cat >"$kubeconfig_dir/idle-test.yaml" <<YAML
api:
  config:
    idleDeleteAfter: 75s
    idleDeleteSafetyBuffer: 5s
YAML
else
	echo '{}' >"$kubeconfig_dir/idle-test.yaml"
fi
helm upgrade --install sandbox oci://ghcr.io/n8n-io/n8n-sandbox-service/n8n-sandbox-service \
	--version 0.19.11 --kube-context "$context" \
	--namespace "$SERVICE_NS" -f "$kubeconfig_dir/service-values.yaml" -f "$kubeconfig_dir/idle-test.yaml" --wait --timeout 3m

python3 scripts/configure-egress.py
make substrate-adapter-image ADAPTER_IMAGE="$ADAPTER_IMAGE"
kind load docker-image --name "$KIND_CLUSTER" "$ADAPTER_IMAGE"

helm upgrade --install substrate-remote-adapter charts/substrate-adapter \
	--kube-context "$context" --namespace "$SERVICE_NS" \
	--set-string image.repository="${ADAPTER_IMAGE%:*}" --set-string image.tag="${ADAPTER_IMAGE##*:}" \
	--set-string runner.id="$RUNNER_ID" --set-string ate.atespace="$ATESPACE" \
	--set-string ate.actorTemplate="$ACTOR_TEMPLATE" --set-string ate.apiEndpoint="$ATE_API_ENDPOINT" \
	--set-string ate.tokenAudience="$ATE_TOKEN_AUDIENCE" --set-string ate.routerOrigin="$ROUTER_ORIGIN" \
	--wait --timeout 3m
kubectl --context "$context" -n "$SERVICE_NS" rollout status deployment/substrate-remote-adapter --timeout=120s

kubectl --context "$context" -n "$SERVICE_NS" apply -f "$assets/runner-service-account.yaml"
kubectl --context "$context" -n "$SERVICE_NS" patch statefulset sandbox-sysbox-runner \
	--type=strategic --patch-file "$assets/runner-patch.yaml"
kubectl --context "$context" -n "$SERVICE_NS" scale statefulset sandbox-sysbox-runner --current-replicas=0 --replicas=1
kubectl --context "$context" -n "$SERVICE_NS" rollout status statefulset/sandbox-sysbox-runner --timeout=180s
