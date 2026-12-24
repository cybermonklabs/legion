#!/usr/bin/env bash
set -euo pipefail
root=$(git rev-parse --show-toplevel)
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
(cd "$root/packages/envoy" && go build $(scripts/nats-server-stamp.sh) -o "$scratch/interestload" ./loadtest/interestload)
"$scratch/interestload" "$@"
