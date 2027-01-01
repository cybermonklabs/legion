#!/usr/bin/env bash
# people-losshub-under.sh FAULT TEST: one test of a loss at the hub with a fault in the tree
p=$(find packages/envoy -path '*testdata/mutants*' -name "$1.patch"); git apply "$p" || exit 90
bash "$(dirname "$0")/people-gotest.sh" -count=1 -parallel 8 -run "^($2)\$" ./cmd/cipherd; echo "$2 under $1 $?"
