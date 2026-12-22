#!/usr/bin/env bash
# Build the upstream remote runner without a local daemon TLS patch.
set -euo pipefail
target=${1:?destination}
rev=$(cat sandbox-service.rev)
git init -q "$target"
git -C "$target" fetch --depth 1 https://github.com/n8n-io/n8n-sandbox-service.git "$rev"
git -C "$target" checkout --detach "$rev"
