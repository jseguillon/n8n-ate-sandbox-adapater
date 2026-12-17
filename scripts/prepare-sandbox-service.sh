#!/usr/bin/env bash
# Materialize the exact runner revision and its generated wire contract.
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
revision=$(<"$root/sandbox-service.rev")
[[ $revision =~ ^[0-9a-f]{40}$ ]] || {
	echo 'Invalid sandbox-service.rev' >&2
	exit 1
}
scratch="$root/.cache"
checkout="$scratch/sandbox-service-$revision"
mkdir -p "$scratch"
if [[ ! -d $checkout ]]; then
	tmp=$(mktemp -d "$scratch/sandbox-service.XXXXXX")
	trap 'rm -rf -- "$tmp"' EXIT
	git -C "$tmp" init -q
	git -C "$tmp" fetch -q --depth=1 https://github.com/jseguillon/n8n-sandbox-service-substrate.git "$revision"
	git -C "$tmp" -c advice.detachedHead=false checkout -q --detach FETCH_HEAD
	mv -T -- "$tmp" "$checkout"
fi
[[ $(git -C "$checkout" rev-parse HEAD) == "$revision" ]] || {
	echo 'Unexpected runner revision' >&2
	exit 1
}
bindings="$root/internal/remoteruntime/pb"
mkdir -p "$bindings"
for file in remoteruntime.pb.go remoteruntime_grpc.pb.go; do
	git -C "$checkout" show "$revision:internal/runner/runtime/remote/pb/$file" >"$bindings/$file"
done
printf '%s\n' "$checkout"
