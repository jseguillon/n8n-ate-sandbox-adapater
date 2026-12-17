#!/usr/bin/env bash
# Permit an explicit zero PID limit in the disposable lab, not in the upstream patch.
set -euo pipefail
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
source_dir=$(bash "$root/scripts/prepare-sandbox-service.sh")
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
git -C "$source_dir" archive HEAD | tar -xf - -C "$work"
(
	cd "$work"
	git apply "$root/patches/lab-allow-unset-pids-limit.patch"
)
docker build -f "$work/Dockerfile.runner-remote" -t "${1:?Runner image tag required}" "$work"
