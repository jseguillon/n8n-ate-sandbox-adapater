#!/usr/bin/env bash
# Keep the release, OCI indexes and TLS helper in sync.
service_version=1.20.0
export SANDBOX_API_IMAGE="docker.io/n8nio/n8n-sandbox-service-api:${service_version}@sha256:7a94255f7438e3ad012284336d19ee37e376c049b099136976d4e00134dd7cf7"
export RUNNER_IMAGE="docker.io/n8nio/n8n-sandbox-service-runner-remote:${service_version}@sha256:00803aef11df074df627fe0320db29a8c7ebaefd2f1f6fbf26db03b6302478e8"

bootstrap_service_tls() {
	local dir=$1
	shift
	local helper="$dir/bootstrap-mtls.sh"
	curl -fsSL --retry 3 "https://raw.githubusercontent.com/n8n-io/n8n-sandbox-service/service/v$service_version/scripts/bootstrap-mtls.sh" -o "$helper"
	echo "f16924065adf674798fbc66bc46bc62cf4b59a385dcd7c04e61a67ff5375cb41  $helper" | sha256sum --check
	bash "$helper" --out-dir "$dir/tls" "$@"
}
