#!/usr/bin/env bash
# Measure what interest retention and limits retention with per-message TTLs on CI copies cost
# the notification stream's publishers, on a three-server cluster the program runs itself, shaped
# like the hub (internal/bus/testdata/interest-load says how). Run it with agent-infra's
# legion-remote-test (legion/remote-test): --script packages/envoy/scripts/interest-load.sh, with
# --mem 14Gi and --work-disk 40Gi for the defaults. Arguments go to the program: -stored,
# -consumers, -active, -payload, -rates, -for, -delete-every (0 deletes nothing), -retentions and
# -seed.
set -euo pipefail
root=$(git rev-parse --show-toplevel)
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
(cd "$root/packages/envoy" && go build -o "$scratch/interest-load" ./internal/bus/testdata/interest-load)
"$scratch/interest-load" "$@"
