#!/usr/bin/env bash
set -euo pipefail
exec bash "$(dirname "$0")/e2e-substrate-remote-kind.sh" --local "$@"
