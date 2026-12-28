#!/usr/bin/env bash
# Provision the dependencies for the Kind deployment.
set -euo pipefail
umask 077

context="kind-${KIND_CLUSTER:?}"
: "${KUBECONFIG:?Use the kubeconfig from the Kind deploy script}"
assets=docs/examples/substrate-remote
worker_ns=sandbox-workers
setup_label=n8n.io/substrate-remote-setup
ate_version=v1.0.1
ate_revision=20778a6dbb01f13024642851bb592bf67c9fec05
ate_images=ghcr.io/agent-substrate/substrate
k() { kubectl --kubeconfig "$KUBECONFIG" --context "$context" "$@"; }
ate() { "$work/kubectl-ate" --kubeconfig "$KUBECONFIG" --context "$context" "$@"; }

install_certificates() {
	local resources=(issuer/sandbox-ca)
	helm upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager \
		--version v1.22.0 --kube-context "$context" --namespace cert-manager --create-namespace \
		--set crds.enabled=true --wait --timeout 5m

	k -n "$SERVICE_NS" apply -f "$assets/kind-certificates.yaml"
	# The Helm adapter uses the projected ATE Service DNS certificate.
	if [[ ${deploy_mode:-manifest} == manifest ]]; then
		envsubst <"$assets/adapter-certificate.yaml" | k -n "$SERVICE_NS" apply -f -
		resources+=(certificate/substrate-remote-adapter)
	fi
	k -n "$SERVICE_NS" wait --for=condition=Ready --timeout=180s "${resources[@]}"
}

# The end-to-end test provisions its own workers and API.
if [[ ${1:-} == --certificates-only ]]; then
	install_certificates
	exit 0
fi

for tool in helm make git go openssl crane python3; do
	command -v "$tool" >/dev/null || {
		printf 'Missing tool for Kind setup: %s\n' "$tool" >&2
		exit 1
	}
done

if [[ $SERVICE_NS == ate-system || $SERVICE_NS == "$worker_ns" ]]; then
	echo 'Set SERVICE_NS to a namespace separate from Substrate and its workers.' >&2
	exit 1
fi
namespace=$(k get namespace --ignore-not-found "$SERVICE_NS" \
	-o 'go-template={{.metadata.name}}{{with index .metadata.labels "n8n.io/substrate-remote-setup"}} {{.}}{{end}}')
case "$namespace" in
'')
	namespaces=$(k get namespaces -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}')
	while IFS= read -r name; do
		case "$name" in
		'' | default | kube-node-lease | kube-public | kube-system | local-path-storage) ;;
		*)
			printf 'Automatic setup requires an empty Kind cluster; found namespace %s.\n' "$name" >&2
			exit 1
			;;
		esac
	done <<<"$namespaces"
	default_workloads=$(k -n default get pods,deployments,statefulsets,daemonsets,jobs,cronjobs -o name)
	if [[ -n $default_workloads ]]; then
		echo 'Automatic setup requires an empty Kind cluster; found workloads in default.' >&2
		exit 1
	fi
	k create namespace "$SERVICE_NS" --dry-run=client -o yaml |
		k label --local -f - "$setup_label=pending" ate.dev/api-access=true -o yaml |
		k create -f -
	;;
"$SERVICE_NS pending" | "$SERVICE_NS platform-ready") ;;
*)
	echo 'Refusing to bootstrap over an existing namespace.' >&2
	exit 1
	;;
esac

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
git -c advice.detachedHead=false clone -q --depth 1 --branch "$ate_version" \
	https://github.com/agent-substrate/substrate.git "$work/substrate"
if [[ $(git -C "$work/substrate" rev-parse HEAD) != "$ate_revision" ]]; then
	echo "Unexpected Substrate revision for $ate_version" >&2
	exit 1
fi
(
	cd "$work/substrate"
	go build -o "$work/kubectl-ate" ./cmd/kubectl-ate
	if [[ $namespace != "$SERVICE_NS platform-ready" ]]; then
		# gVisor uses the Kind nodes' proxy ARP/NDP for pod routing.
		nodes=$(kind get nodes --name "$KIND_CLUSTER")
		while IFS= read -r node; do
			docker exec "$node" sysctl net.ipv4.conf.all.proxy_arp=1
			docker exec "$node" sysctl -e net.ipv6.conf.all.proxy_ndp=1
		done <<<"$nodes"
		go run ./cmd/ate-setup --no-dev-env --kubeconfig "$KUBECONFIG" --context "$context" \
			deploy ate-system --kind --kind-cluster-name "$KIND_CLUSTER" --namespace ate-system \
			--image-repo "$ate_images" --image-tag "$ate_version" --sandbox-classes=gvisor \
			--credential-provider='{"enabled":false}' \
			--ingress-allowed-spiffe-ids="spiffe://cluster.local/ns/$SERVICE_NS/sa/substrate-remote-runner" \
			--rollout-timeout 8m
		k -n ate-system wait --for=condition=complete job/rustfs-bucket-init --timeout=3m
		k label namespace "$SERVICE_NS" "$setup_label=platform-ready" --overwrite
	fi
)

k create namespace "$worker_ns" --dry-run=client -o yaml |
	k label --local -f - pod-security.kubernetes.io/enforce=privileged -o yaml |
	k apply --server-side -f -
worker_pool=$(k -n "$worker_ns" get workerpool "$ATE_WORKLOAD" --ignore-not-found -o name)
if [[ -z $worker_pool ]]; then
	worker_image="$ate_images/ateworker-gvisor:$ate_version"
	worker_image="$worker_image@$(crane digest "$worker_image")"
	k -n "$worker_ns" create -f - <<YAML
apiVersion: ate.dev/v1
kind: WorkerPool
metadata:
  name: "$ATE_WORKLOAD"
  labels: {workload: "$ATE_WORKLOAD"}
spec:
  replicas: 1
  workerImage: "$worker_image"
  sandboxClasses: [{name: gvisor}]
  template:
    resources:
      requests: {cpu: "1", memory: 4Gi}
      limits: {cpu: "4", memory: 4Gi}
YAML
fi
if ! ate get atespace "$ATESPACE" >/dev/null 2>&1; then
	ate create atespace "$ATESPACE"
fi
policy=$(ate get access-policy --atespace "$ATESPACE" -o json)
if [[ -z $policy ]]; then
	envsubst <"$assets/access-policy.yaml" | ate create access-policy --atespace "$ATESPACE" --filename -
fi
if ! ate --preview get actor-template "$ACTOR_TEMPLATE" --atespace "$ATESPACE" >/dev/null 2>&1; then
	envsubst <"$assets/actor-template.yaml" | ate --preview create actor-template --filename -
fi

install_certificates
required_secrets=(substrate-remote-auth substrate-remote-api-env)
existing_secrets=$(k -n "$SERVICE_NS" get secret "${required_secrets[@]}" --ignore-not-found -o name)
if [[ $(printf '%s\n' "$existing_secrets" | grep -c '^secret/' || true) != "${#required_secrets[@]}" ]]; then

	api_key=$(openssl rand -hex 32)
	runner_key=$(openssl rand -hex 32)
	registration=$(openssl rand -hex 32)
	adapter_token=$(openssl rand -hex 32)
	printf '%s' "$adapter_token" >"$work/adapter-token"
	cat >"$work/api.env" <<ENV
SANDBOX_API_KEYS=$api_key
SANDBOX_API_RUNNER_API_KEY=$runner_key
SANDBOX_API_RUNNER_REGISTRATION_TOKEN=$registration
ENV
	install_secret() {
		k -n "$SERVICE_NS" create secret generic "$@" --dry-run=client -o yaml |
			k -n "$SERVICE_NS" apply --server-side -f -
	}
	install_secret substrate-remote-auth --from-file=token="$work/adapter-token"
	install_secret substrate-remote-api-env --from-env-file="$work/api.env"
fi

export ADAPTER_CA_FILE=/ate/adapter-ca.crt
if [[ ${deploy_mode:-manifest} == helm ]]; then ADAPTER_CA_FILE=/ate/ca.crt; fi
envsubst <"$assets/sandbox-service-values.yaml" >"$work/service-values.yaml"
helm upgrade --install sandbox oci://ghcr.io/n8n-io/n8n-sandbox-service/n8n-sandbox-service --version 0.19.11 --kube-context "$context" -n "$SERVICE_NS" \
	-f "$work/service-values.yaml" --wait --timeout 3m

worker_ready() {
	local workers
	workers=$(ate get workers --namespace "$worker_ns" --selector "workload=$ATE_WORKLOAD" -o json) || return 1
	printf '%s\n' "$workers" |
		python3 -c 'import json, sys; sys.exit(not any(w.get("status", {}).get("state") == "WORKER_STATE_ACTIVE" for w in json.load(sys.stdin).get("workers", [])))'
}
deadline=$((SECONDS + 240))
until worker_ready; do
	if ((SECONDS >= deadline)); then
		echo 'Timed out waiting for the gVisor worker to register.' >&2
		exit 1
	fi
	sleep 2
done
k label namespace "$SERVICE_NS" "$setup_label=ready" --overwrite
