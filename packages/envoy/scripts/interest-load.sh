#!/usr/bin/env bash
# Measure what a consumer delete costs publishers under limits and under interest retention
# (internal/bus/testdata/interest-load). Run it with agent-infra's legion-remote-test
# (legion/remote-test): --script packages/envoy/scripts/interest-load.sh, which sets
# LEGION_TEST_NATS_URL to the test hub. Arguments go to the program: -stored, -consumers, -rate
# and -for.
set -euo pipefail
: "${LEGION_TEST_NATS_URL:?the test hub is required}"
root=$(git rev-parse --show-toplevel)
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
(cd "$root/packages/envoy" && go build -o "$scratch/interest-load" ./internal/bus/testdata/interest-load)
"$scratch/interest-load" "$@"
