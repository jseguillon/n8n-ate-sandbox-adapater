#!/usr/bin/env bash
# Create a disposable Kind cluster if needed and deploy the remote-runtime workloads.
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
: "${RUNNER_REGISTRATION_SECRET:=substrate-remote-runner-registration}"
: "${RUNNER_TLS_SECRET:=substrate-remote-runner-tls}"
: "${ATE_API_ENDPOINT:=api.ate-system.svc:443}"
: "${ATE_TOKEN_AUDIENCE:=api.ate-system.svc}"
: "${RUNNER_ID:=substrate-remote-runner-0}"
: "${ADAPTER_IMAGE:=n8n-substrate-adapter:kind}"
: "${RUNNER_IMAGE:=n8n-runner-remote:kind}"
: "${KIND_IMAGE_REGISTRY:=}"
: "${deploy_mode:=manifest}"
: "${image_path:=n8n-ci}"
if [[ $deploy_mode == helm && -z $KIND_IMAGE_REGISTRY ]]; then
	echo 'Use deploy-kind.sh --helm with the Kind image registry' >&2
	exit 1
fi
[[ $SANDBOX_IMAGE =~ @sha256:[a-f0-9]{64}$ ]] || {
	echo "SANDBOX_IMAGE must be pinned by digest" >&2
	exit 1
}
[[ $ROUTER_ORIGIN =~ ^https://[a-zA-Z0-9.-]+:[0-9]+$ ]] || {
	echo "Set an HTTPS router origin and explicit HTTPS port" >&2
	exit 1
}

export SERVICE_NS ATESPACE ACTOR_TEMPLATE ATE_WORKLOAD SANDBOX_IMAGE ROUTER_ORIGIN
export RUNNER_REGISTRATION_SECRET RUNNER_TLS_SECRET ATE_API_ENDPOINT ATE_TOKEN_AUDIENCE RUNNER_ID ADAPTER_IMAGE RUNNER_IMAGE
for tool in kubectl docker envsubst make; do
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
	kind get kubeconfig --name "$KIND_CLUSTER" >"$kubeconfig"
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

kubectl_cmd=(kubectl --kubeconfig "$kubeconfig" --context "kind-$KIND_CLUSTER")
assets=docs/examples/substrate-remote
namespace=$("${kubectl_cmd[@]}" get namespace --ignore-not-found "$SERVICE_NS" \
	-o 'go-template={{.metadata.name}}{{with index .metadata.labels "n8n.io/substrate-remote-setup"}} {{.}}{{end}}')
case "$namespace" in
'' | "$SERVICE_NS pending" | "$SERVICE_NS platform-ready")
	KUBECONFIG="$kubeconfig" KIND_CLUSTER="$KIND_CLUSTER" KIND_IMAGE_REGISTRY="$KIND_IMAGE_REGISTRY" \
		bash scripts/bootstrap-substrate-remote-kind.sh
	;;
esac
# Keep the signing key stable across upgrades without changing the runner credentials.
if [[ -z $("${kubectl_cmd[@]}" -n "$SERVICE_NS" get secret substrate-proxy-hmac --ignore-not-found -o name) ]]; then
	openssl rand -hex 32 | tr -d '\n' |
		"${kubectl_cmd[@]}" -n "$SERVICE_NS" create secret generic substrate-proxy-hmac --from-file=key=/dev/stdin
fi
secrets=(substrate-proxy-hmac substrate-remote-auth "$RUNNER_REGISTRATION_SECRET" "$RUNNER_TLS_SECRET")
if [[ $deploy_mode == manifest ]]; then secrets+=(substrate-remote-tls); fi
for secret in "${secrets[@]}"; do
	if ! "${kubectl_cmd[@]}" -n "$SERVICE_NS" get secret "$secret" -o name >/dev/null; then
		printf 'Cannot read Secret %s in %s on kind-%s. See README.md for Kind setup.\n' \
			"$secret" "$SERVICE_NS" "$KIND_CLUSTER" >&2
		exit 1
	fi
done

KUBECONFIG="$kubeconfig" KIND_CLUSTER="$KIND_CLUSTER" python3 scripts/configure-egress.py
make substrate-remote-images ADAPTER_IMAGE="$ADAPTER_IMAGE" RUNNER_IMAGE="$RUNNER_IMAGE"
if [[ -n $KIND_IMAGE_REGISTRY ]]; then
	# Use the cluster registry mirror when kind load cannot read containerd.
	command -v crane >/dev/null || {
		echo "Missing required tool: crane" >&2
		exit 1
	}
	adapter_ref="$KIND_IMAGE_REGISTRY/$image_path/substrate-adapter:kind"
	runner_ref="$KIND_IMAGE_REGISTRY/$image_path/runner-remote:kind"
	docker tag "$ADAPTER_IMAGE" "$adapter_ref"
	docker tag "$RUNNER_IMAGE" "$runner_ref"
	docker push "$adapter_ref"
	docker push "$runner_ref"
	ADAPTER_IMAGE="$adapter_ref@$(crane digest "$adapter_ref")"
	RUNNER_IMAGE="$runner_ref@$(crane digest "$runner_ref")"
else
	kind load docker-image --name "$KIND_CLUSTER" "$ADAPTER_IMAGE" "$RUNNER_IMAGE"
fi

proxy_tls=${DAEMON_PROXY_TLS_ENABLED:-true}
proxy_secret=
case "$proxy_tls" in
true)
	KUBECONFIG="$kubeconfig" KIND_CLUSTER="$KIND_CLUSTER" bash scripts/kind-proxy-cert.sh
	proxy_secret=substrate-proxy-tls
	;;
false)
	if [[ $deploy_mode != helm ]]; then
		echo "Use --helm for a plain HTTP daemon proxy" >&2
		exit 1
	fi
	;;
*)
	echo "DAEMON_PROXY_TLS_ENABLED must be true or false" >&2
	exit 1
	;;
esac

if [[ $deploy_mode == helm ]]; then
	helm upgrade --install substrate-remote-adapter charts/substrate-adapter \
		--kubeconfig "$kubeconfig" --kube-context "kind-$KIND_CLUSTER" --namespace "$SERVICE_NS" \
		--set-string image.repository="${adapter_ref%:*}" --set-string image.digest="${ADAPTER_IMAGE##*@}" \
		--set daemonProxy.enabled=true --set daemonProxy.tls.enabled="$proxy_tls" \
		--set-string daemonProxy.tls.existingSecret="$proxy_secret" \
		--set-string daemonProxy.signatureTTL="${DAEMON_PROXY_SIGNATURE_TTL:-15m}" \
		--set-string runner.id="$RUNNER_ID" --set-string ate.atespace="$ATESPACE" \
		--set-string ate.actorTemplate="$ACTOR_TEMPLATE" --set-string ate.apiEndpoint="$ATE_API_ENDPOINT" \
		--set-string ate.tokenAudience="$ATE_TOKEN_AUDIENCE" --set-string ate.routerOrigin="$ROUTER_ORIGIN" \
		--wait --timeout 3m
	envsubst <"$assets/runner.yaml" >"$kubeconfig_dir/runner.yaml"
	cp "$assets/helm-runner/kustomization.yaml" "$kubeconfig_dir/"
	"${kubectl_cmd[@]}" -n "$SERVICE_NS" apply -k "$kubeconfig_dir"
else
	envsubst <"$assets/workloads.yaml" | "${kubectl_cmd[@]}" -n "$SERVICE_NS" apply -f -
	envsubst <"$assets/runner.yaml" | "${kubectl_cmd[@]}" -n "$SERVICE_NS" apply -f -
fi
"${kubectl_cmd[@]}" -n "$SERVICE_NS" rollout status deployment/substrate-remote-adapter --timeout=120s
"${kubectl_cmd[@]}" -n "$SERVICE_NS" rollout status statefulset/substrate-remote-runner --timeout=120s
