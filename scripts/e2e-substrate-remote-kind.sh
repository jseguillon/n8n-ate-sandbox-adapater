#!/usr/bin/env bash
# End-to-end smoke on an ephemeral GitHub-hosted CI runner; never use a local kubeconfig.
set -euo pipefail
umask 077

[[ ${1:-} == --local ]] || [[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]] || {
	echo 'This test requires an ephemeral GitHub-hosted Actions runner.' >&2
	exit 1
}
local_run=false
if [[ ${1:-} == --local ]]; then
	local_run=true
	shift
fi
if (($#)); then
	echo "Usage: deploy-kind.sh" >&2
	exit 2
fi
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"
helm lint --strict charts/substrate-adapter
work=$(mktemp -d)
if ! command -v jq >/dev/null; then
	gojq_path=$(command -v gojq || printf '%s/bin/gojq' "$(go env GOPATH)")
	if [[ ! -x $gojq_path ]]; then
		echo "Install jq or gojq before running the Kind tests" >&2
		exit 1
	fi
	ln -s "$gojq_path" "$work/jq"
	export PATH="$work:$PATH"
fi
artifacts="${RUNNER_TEMP:-$work}/substrate-kind-diagnostics"
mkdir -p "$artifacts"
export KUBECONFIG="$work/kubeconfig"
if $local_run; then
	export KIND_CLUSTER=n8n-ate-helm
	api_port=18081
	worker_count=${ATE_WORKER_COUNT:-3}
else
	api_port=18080
	worker_count=1
	export KIND_CLUSTER="n8n-remote-${GITHUB_RUN_ID}-${GITHUB_RUN_ATTEMPT}"
fi
[[ $worker_count =~ ^[1-9][0-9]*$ ]] || {
	echo "ATE_WORKER_COUNT must be a positive integer" >&2
	exit 1
}
export SERVICE_NS=sandbox-system ATESPACE=n8n-workspaces ACTOR_TEMPLATE=n8n-golden-rootfs ATE_WORKLOAD=n8n-workspaces
export ATE_API_ENDPOINT=api.ate-system.svc:443 ATE_TOKEN_AUDIENCE=api.ate-system.svc
export ROUTER_ORIGIN=https://atenet-router.ate-system.svc:443
runner_count=1
if ! $local_run; then runner_count=2; fi
ate_version=v1.0.1
ate_images=ghcr.io/agent-substrate/substrate
worker_ns=sandbox-workers

context="kind-$KIND_CLUSTER"
forward_pid=

k() { kubectl --context "$context" "$@"; }
ate() { "$work/kubectl-ate" --kubeconfig "$KUBECONFIG" --context "$context" "$@"; }
cleanup() {
	local code=$?
	trap - EXIT
	if ! collect_diagnostics "$code"; then
		echo 'Diagnostic sanitization failed; omitting the archive.' >&2
		rm -rf -- "$artifacts"
	fi
	if [[ -n $forward_pid ]]; then kill "$forward_pid" 2>/dev/null || true; fi
	if [[ -s $KUBECONFIG ]]; then
		if ((code != 0)); then
			k get pods -A -o wide || true
			k -n "$SERVICE_NS" logs deployment/substrate-remote-adapter --tail=80 || true
			kubectl --context "$context" -n "$SERVICE_NS" logs statefulset/sandbox-sysbox-runner --tail=80 || true
			k -n ate-system get svc,pods -o wide || true
		fi
		$local_run || kind delete cluster --name "$KIND_CLUSTER" --kubeconfig "$KUBECONFIG" || true
	fi
	rm -rf -- "$work"
	exit "$code"
}
trap cleanup EXIT
# Record only disposable CI diagnostics, not the kubeconfig, Secret manifests or TLS files.
collect_diagnostics() {
	local code=$1
	printf 'exit_code=%s\n' "$code" >"$artifacts/result.txt"
	if [[ -s $KUBECONFIG ]]; then
		timeout 90s kind export logs "$artifacts/kind" --name "$KIND_CLUSTER" >"$artifacts/kind-export.log" 2>&1 || true
		k get pods -A -o wide >"$artifacts/pods.txt" 2>&1 || true
		k get events -A --sort-by=.metadata.creationTimestamp >"$artifacts/events.txt" 2>&1 || true
		for workload in deployment/sandbox-api deployment/substrate-remote-adapter statefulset/sandbox-sysbox-runner; do
			k -n "$SERVICE_NS" logs "$workload" --all-containers=true --timestamps >"$artifacts/${workload#*/}.log" 2>&1 || true
		done
		k -n ate-system logs deployment/atenet-router --all-containers=true --timestamps >"$artifacts/atenet-router.log" 2>&1 || true
	fi
	cp -- "$work/port-forward.log" "$artifacts/port-forward.log" 2>/dev/null || true
	# Do not pass keys as process arguments or leave a copy in the artifact.
	CI_EPHEMERAL_SECRETS="${api_key:-} ${runner_key:-} ${registration:-} ${adapter_key:-}" python3 - "$artifacts" <<'PY'
import os
from pathlib import Path
import re
import sys

secrets = [x.encode() for x in os.environ.get("CI_EPHEMERAL_SECRETS", "").split() if x]
for path in Path(sys.argv[1]).rglob("*"):
    if path.is_symlink():
        path.unlink()
        continue
    if not path.is_file():
        continue
    if path.suffix not in {".log", ".txt", ".json", ".ndjson"}:
        path.unlink()
        continue
    data = path.read_bytes()
    for secret in secrets:
        data = data.replace(secret, b"[REDACTED]")
    data = re.sub(rb"-----BEGIN [^-\r\n]*PRIVATE KEY-----.*?-----END [^-\r\n]*PRIVATE KEY-----", b"[REDACTED PRIVATE KEY]", data, flags=re.S)
    data = re.sub(rb"eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+", b"[REDACTED JWT]", data)
    path.write_bytes(data)
PY
}

wait_for() {
	local label=$1 limit=$2 deadline=$((SECONDS + $2))
	shift 2
	until "$@"; do
		if ((SECONDS >= deadline)); then
			echo "Timed out after ${limit}s: $label" >&2
			exit 1
		fi
		sleep 2
	done
}

kind_clusters=$(kind get clusters)
if grep -Fxq -- "$KIND_CLUSTER" <<<"$kind_clusters"; then
	echo "Kind cluster $KIND_CLUSTER already exists. Use a fresh cluster." >&2
	exit 1
fi

echo '::group::Bootstrap Kind and ATE'
git clone -q --depth 1 --branch "$ate_version" https://github.com/agent-substrate/substrate.git "$work/substrate"
(
	cd "$work/substrate"
	# Only the workspace needs a registry. Atelet expects the Docker
	# network alias kind-registry:5000 and has its own workspace image cache.
	# Reserve the alias and check the host port before ATE can replace a
	# registry with a different port mapping.
	if docker inspect kind-registry >/dev/null 2>&1; then
		echo "Existing kind-registry conflicts with ATE" >&2
		exit 1
	fi
	if docker inspect n8n-ate-registry >/dev/null 2>&1 && ! docker port n8n-ate-registry 5000/tcp | grep -Fxq '127.0.0.1:5001'; then
		echo 'Existing n8n-ate-registry must be running on port 5001' >&2
		exit 1
	fi
	sed -i 's/reg_name="kind-registry"/reg_name="n8n-ate-registry"/;s/docker network connect "kind"/docker network connect --alias kind-registry "kind"/' hack/create-kind-cluster.sh
	KIND_CLUSTER_NAME="$KIND_CLUSTER" KIND_REGISTRY_PORT=5001 IP_FAMILY=ipv4 bash hack/create-kind-cluster.sh
	go build -o "$work/kubectl-ate" ./cmd/kubectl-ate
	go run ./cmd/ate-setup --no-dev-env --kubeconfig "$KUBECONFIG" --context "$context" \
		deploy ate-system --kind --kind-cluster-name "$KIND_CLUSTER" --namespace ate-system \
		--image-repo "$ate_images" --image-tag "$ate_version" --sandbox-classes=gvisor \
		--credential-provider='{"enabled":false}' \
		--ingress-allowed-spiffe-ids="spiffe://cluster.local/ns/$SERVICE_NS/sa/substrate-remote-runner" \
		--rollout-timeout 8m
)
kubectl --context "$context" -n ate-system wait --for=condition=complete job/rustfs-bucket-init --timeout=3m
kubectl --context "$context" create namespace "$SERVICE_NS"
kubectl --context "$context" label namespace "$SERVICE_NS" ate.dev/api-access=true
kubectl --context "$context" create namespace "$worker_ns"
kubectl --context "$context" label namespace "$worker_ns" pod-security.kubernetes.io/enforce=privileged
worker_image="$ate_images/ateworker-gvisor:$ate_version"
worker_digest=$(docker buildx imagetools inspect --raw "$worker_image" | sha256sum | cut -d" " -f1)
export WORKER_IMAGE="$worker_image@sha256:$worker_digest"
export WORKER_REPLICAS="$worker_count" WORKER_CPU_LIMIT=3
export WORKER_NODE_SELECTOR='{kubernetes.io/arch: amd64}'
envsubst <docs/examples/kind/substrate/worker-pool.yaml |
	kubectl --context "$context" -n "$worker_ns" create -f -
ate create atespace "$ATESPACE"
envsubst <docs/examples/kind/substrate/access-policy.yaml | ate create access-policy --atespace "$ATESPACE" --filename -
echo '::endgroup::'

echo '::group::Build the workspace image and create Sandbox Service secrets'
image="localhost:5001/n8n-helm/workspace:smoke"
docker build -f Dockerfile.workspace -t "$image" .
docker push "$image"
export SANDBOX_IMAGE
workspace_digest=$(docker buildx imagetools inspect --raw "$image" | sha256sum | cut -d" " -f1)
SANDBOX_IMAGE="$image@sha256:$workspace_digest"
api_key=$(openssl rand -hex 32)
runner_key=$(openssl rand -hex 32)
registration=$(openssl rand -hex 32)
adapter_key=$(openssl rand -hex 32)
printf '%s' "$adapter_key" | kubectl --context "$context" -n "$SERVICE_NS" create secret generic substrate-remote-auth --from-file=token=/dev/stdin
cat >"$work/api.env" <<ENV
SANDBOX_API_KEYS=$api_key
SANDBOX_API_RUNNER_API_KEY=$runner_key
SANDBOX_API_RUNNER_REGISTRATION_TOKEN=$registration
ENV
kubectl --context "$context" -n "$SERVICE_NS" create secret generic substrate-remote-api-env --from-env-file="$work/api.env"
echo '::endgroup::'

worker_ready() {
	ate get workers --namespace "$worker_ns" --selector "workload=$ATE_WORKLOAD" -o json |
		jq -e --argjson count "$worker_count" '[.workers[]? | select(.status.state == "WORKER_STATE_ACTIVE")] | length >= $count' >/dev/null
}
wait_for 'gVisor worker' 240 worker_ready
python3 scripts/configure-egress.py
if ! ate --preview get actor-template "$ACTOR_TEMPLATE" --atespace "$ATESPACE" >/dev/null 2>&1; then
	envsubst <docs/examples/kind/substrate/actor-template.yaml | ate --preview create actor-template --filename -
fi
golden_ready() {
	local snapshot
	snapshot=$(ate --preview get actor-template "$ACTOR_TEMPLATE" --atespace "$ATESPACE" -o json) || return 1
	if jq -e '.status.goldenSnapshotStatus.errorMessage | length > 0' <<<"$snapshot" >/dev/null; then
		echo "Golden snapshot build failed" >&2
		exit 1
	fi
	jq -e '.status.goldenSnapshotStatus.goldenTag.name | length > 0' <<<"$snapshot" >/dev/null
}
wait_for 'golden ROOTFS snapshot' 300 golden_ready
# Use the same Kind CLI that created the nodes. Older releases cannot
# import images into nodes with containerd config version 4.
kind_bin=$(cd "$work/substrate" && hack/run-tool.sh --print-bin-path kind)
PATH="${kind_bin%/*}:$PATH" bash scripts/deploy-substrate-remote-kind.sh --prepared
openssl rand -hex 32 | tr -d '\n' | kubectl --context "$context" -n "$SERVICE_NS" create secret generic n8n-encryption --from-file=N8N_ENCRYPTION_KEY=/dev/stdin
helm install n8n oci://ghcr.io/n8n-io/n8n-helm-chart/n8n --version 2.1.0 \
	--kube-context "$context" --namespace "$SERVICE_NS" \
	-f docs/examples/kind/n8n/values.yaml --wait --timeout 5m
if ((runner_count > 1)); then
	kubectl --context "$context" -n "$SERVICE_NS" scale statefulset sandbox-sysbox-runner --replicas="$runner_count"
	# The API can register a runner before Kubernetes publishes its pod DNS record.
	kubectl --context "$context" -n "$SERVICE_NS" rollout status statefulset/sandbox-sysbox-runner --timeout=180s
fi
k -n "$SERVICE_NS" port-forward --address 127.0.0.1 service/sandbox-api "$api_port:8080" >"$work/port-forward.log" 2>&1 &
forward_pid=$!
api_url=http://127.0.0.1:$api_port
printf 'X-Api-Key: %s\n' "$api_key" >"$work/api-header"
api() { curl --noproxy '*' -fsS --max-time 180 -H @"$work/api-header" "$@"; }
runner_ready() {
	api "$api_url/admin/runners" 2>/dev/null |
		jq -e --argjson count "$runner_count" '[.runners[]? | select(.healthy and (.cordoned | not) and .capacity_total == 0)] | length == $count' >/dev/null
}
wait_for 'healthy runners with capacity_total=0' 100 runner_ready
echo 'PASS: all runners report capacity_total=0' | tee -a "$artifacts/steps.txt"

echo '::group::Verify per-Actor routing over ATE mTLS'
request() {
	local step=$1 status curl_rc=0
	shift
	printf '==> %s\n' "$step" >&2
	status=$(curl --noproxy '*' -sS --max-time 180 -H @"$work/api-header" \
		-o "$artifacts/$step.log" -w '%{http_code}' "$@") || curl_rc=$?
	printf '%s: HTTP %s, curl exit %s\n' "$step" "$status" "$curl_rc" | tee -a "$artifacts/steps.txt" >&2
	if ((curl_rc != 0)) || [[ ! $status =~ ^2[0-9][0-9]$ ]]; then
		echo "::error::HTTP request failed at $step; see the Kind diagnostics artifact." >&2
		return 1
	fi
}
assert_equal() {
	local step=$1 expected=$2 actual=$3
	if [[ $actual != "$expected" ]]; then
		printf '::error::%s: expected %q, got %q\n' "$step" "$expected" "$actual" >&2
		return 1
	fi
	printf 'PASS: %s\n' "$step"
}
create() {
	local side=$1 egress=$2
	request "create-$side" -H 'Content-Type: application/json' --data "$(jq -cn --arg egress "$egress" '{egress:$egress}')" "$api_url/sandboxes"
	jq -er --arg egress "$egress" 'select(.egress==$egress) | .id | select(type=="string" and length>0)' "$artifacts/create-$side.log" ||
		{
			echo "::error::Unexpected create response for $side" >&2
			return 1
		}
}
# The n8n Assistant asks for public egress even for local commands.
# Wait for the first heartbeat so the API selects the less loaded runner.
used_runners() {
	api "$api_url/admin/runners" | jq -e --argjson count "$1" '[.runners[]? | select(.capacity_used == 1)] | length == $count' >/dev/null
}
left=$(create left none)
if ((runner_count > 1)); then wait_for 'first runner reports one sandbox' 45 used_runners 1; fi
right=$(create right public)
if ((runner_count > 1)); then
	wait_for 'one sandbox per runner' 45 used_runners 2
	kubectl --context "$context" -n "$SERVICE_NS" rollout restart deployment/substrate-remote-adapter
	kubectl --context "$context" -n "$SERVICE_NS" rollout status deployment/substrate-remote-adapter --timeout=120s
	# Wait for fresh heartbeats so cached counts cannot satisfy this check.
	restarted_at=$(date +%s)
	inventory_recovered() {
		api "$api_url/admin/runners" | jq -e --argjson since "$restarted_at" '[.runners[] | select(.healthy and .last_seen > $since and .capacity_total == 0 and .capacity_used == 1)] | length == 2' >/dev/null
	}
	wait_for 'both runners report their sandbox after adapter restart' 90 inventory_recovered
	# A fresh capacity report can precede Kubernetes readiness on the runner HTTP port.
	kubectl --context "$context" -n "$SERVICE_NS" rollout status statefulset/sandbox-sysbox-runner --timeout=120s
	echo 'PASS: both runners report one sandbox after adapter restart' | tee -a "$artifacts/steps.txt"
fi
[[ $left != "$right" ]] || {
	echo '::error::Expected distinct workspace IDs'
	exit 1
}
check_egress() {
	local label=$1 id=$2 script=$3
	request "$label" -H 'Content-Type: application/json' --data "$(jq -cn --arg command "node -e '$script'" '{command:$command,timeout_ms:15000}')" "$api_url/sandboxes/$id/executions"
	jq -es 'any(.[]; .type == "exit" and .exit_code == 0)' "$artifacts/$label.log" >/dev/null
}
check_egress offline-dns "$left" 'require("dns").resolve4("example.com", err => process.exit(err?.code === "ENOTFOUND" ? 0 : 1))'
check_egress public-web "$right" 'Promise.all([fetch("https://registry.npmjs.org/-/ping"),fetch("http://10.0.0.1")]).then(([web,privateIP]) => process.exit(web.ok && privateIP.status === 403 ? 0 : 1))'
# Use the manifest shipped by the deployed Assistant, including its SDK pin.
kubectl --context "$context" -n "$SERVICE_NS" exec deployment/n8n-main -- sh -c 'cd /usr/local/lib/node_modules/n8n && node -p "require(\"./node_modules/@n8n/instance-ai/dist/workspace/sandbox-setup.js\").PACKAGE_JSON"' >"$work/package.json"
request assistant-manifest -X PUT -H 'Content-Type: application/octet-stream' --data-binary "@$work/package.json" "$api_url/sandboxes/$left/files?path=/home/user/workspace/package.json"
request assistant-install -H 'Content-Type: application/json' --data '{"command":"cd /home/user/workspace && npm install --ignore-scripts --no-audit --no-fund --prefer-online && npm ls @n8n/workflow-sdk --depth=0","timeout_ms":20000}' "$api_url/sandboxes/$left/executions"
jq -es 'any(.[]; .type == "exit" and .exit_code == 0)' "$artifacts/assistant-install.log" >/dev/null
path=/home/user/remote-smoke.txt
left_marker="left-$left"
right_marker="right-$right"
write() {
	request "write-$1" -X PUT -H 'Content-Type: application/octet-stream' --data-binary "$3" "$api_url/sandboxes/$2/files?path=$path"
}
read_file() { api "$api_url/sandboxes/$1/files/content?path=$path"; }
check_file() {
	local label=$1 id=$2 expected=$3
	request "$label" "$api_url/sandboxes/$id/files/content?path=$path"
	assert_equal "$label" "$expected" "$(cat "$artifacts/$label.log")"
}
write left "$left" "$left_marker"
write right "$right" "$right_marker"
check_file read-left "$left" "$left_marker"
check_file read-right "$right" "$right_marker"
request exec-left -H 'Content-Type: application/json' --data '{"command":"cat /home/user/remote-smoke.txt","timeout_ms":10000}' \
	"$api_url/sandboxes/$left/executions"
mv "$artifacts/exec-left.log" "$artifacts/exec-left.ndjson"
jq -c '{type,seq,exit_code,data}' "$artifacts/exec-left.ndjson"
# The execution stream frames stdout as lines, even for files without a final newline.
jq -es --arg marker "$left_marker" '([.[] | select(.type == "stdout") | .data] | join("") | rtrimstr("\n")) == $marker and any(.[]; .type == "exit" and .exit_code == 0)' \
	"$artifacts/exec-left.ndjson" >/dev/null ||
	{
		echo '::error::Streamed exec did not return the expected marker and exit code; see exec-left.ndjson.'
		exit 1
	}
echo 'PASS: streamed exec for the left workspace'
# Find the Actor by UUID regardless of which runner handled creation.
left_actor=$(ate get actors --atespace "$ATESPACE" -o json |
	jq -er --arg prefix "off-${left//-/}-" '[.actors[].metadata.name | select(startswith($prefix))] | select(length == 1) | .[0]')
actor() { ate get actor "$left_actor" --atespace "$ATESPACE" -o json; }
actor >"$artifacts/actor-before.json"
left_uid=$(jq -er '.metadata.uid | select(length > 0)' "$artifacts/actor-before.json")
left_suspended() {
	# Reading the right workspace keeps it active while waiting for the left one.
	[[ $(read_file "$right") == "$right_marker" ]] || return 1
	api "$api_url/sandboxes/$left" >"$artifacts/left-status.json" &&
		jq -e '.status == "stopped"' "$artifacts/left-status.json" >/dev/null &&
		actor >"$artifacts/actor-suspended.json" &&
		jq -e --arg uid "$left_uid" '.metadata.uid == $uid and .status.state == "ACTOR_STATE_SUSPENDED"' "$artifacts/actor-suspended.json" >/dev/null
}
wait_for 'left workspace SUSPENDED via the sandbox idle sweeper' 120 left_suspended
echo 'PASS: original Actor reached SUSPENDED'
# Create another workspace while the first one is suspended.
third=$(create third public)
request exec-third -H 'Content-Type: application/json' --data '{"command":"ls","timeout_ms":10000}' "$api_url/sandboxes/$third/executions"
jq -es 'any(.[]; .type == "exit" and .exit_code == 0)' "$artifacts/exec-third.log" >/dev/null
check_file read-left-after-resume "$left" "$left_marker"
actor >"$artifacts/actor-after-resume.json"
jq -e --arg uid "$left_uid" '.metadata.uid == $uid and .status.state == "ACTOR_STATE_RUNNING"' "$artifacts/actor-after-resume.json" >/dev/null ||
	{
		echo '::error::Resumed workspace does not have the original running Actor'
		exit 1
	}
check_file read-right-after-resume "$right" "$right_marker"

echo 'PASS: isolated workspace routing, streamed exec, suspend/resume with the same Actor and file.'
echo '::endgroup::'

# Three one-CPU Actors fill the single three-CPU worker used in CI.
if ((worker_count == 1)); then
	echo '::group::Verify WorkerPool saturation and recovery'
	ate get actors --atespace "$ATESPACE" -o json >"$artifacts/actors-before-overflow.json"
	jq -e '[.actors[] | select(.status.state == "ACTOR_STATE_RUNNING")] | length == 3' \
		"$artifacts/actors-before-overflow.json" >/dev/null

	status=$(curl --noproxy '*' -sS --max-time 180 -H @"$work/api-header" \
		-H 'Content-Type: application/json' --data '{"egress":"none"}' \
		-o "$artifacts/worker-full.json" -w '%{http_code}' "$api_url/sandboxes")
	assert_equal 'worker-full HTTP status' 500 "$status"
	jq -e '.code == 500 and (.error | contains("ResourceExhausted") and contains("no worker has room for the actor"))' \
		"$artifacts/worker-full.json" >/dev/null || {
		echo '::error::Expected an ATE placement error. See worker-full.json.'
		exit 1
	}
	echo 'PASS: full WorkerPool returns HTTP 500 with ATE ResourceExhausted' | tee -a "$artifacts/steps.txt"

	routing_workspaces_stopped() {
		local id
		for id in "$left" "$right" "$third"; do
			api "$api_url/sandboxes/$id" | jq -e '.status == "stopped"' >/dev/null || return 1
		done
	}
	wait_for 'idle suspension of the three routing workspaces' 180 routing_workspaces_stopped
	kubectl --context "$context" -n "$SERVICE_NS" rollout status statefulset/sandbox-sysbox-runner --timeout=120s
	wait_for 'healthy runners after suspension' 100 runner_ready
	recovered=$(create after-suspension none)
	request exec-after-suspension -H 'Content-Type: application/json' --data '{"command":"true","timeout_ms":10000}' \
		"$api_url/sandboxes/$recovered/executions"
	jq -es 'any(.[]; .type == "exit" and .exit_code == 0)' "$artifacts/exec-after-suspension.log" >/dev/null
	echo 'PASS: new workspace runs commands after idle suspension frees worker resources' | tee -a "$artifacts/steps.txt"
	echo '::endgroup::'
fi
