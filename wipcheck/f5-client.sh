#!/usr/bin/env bash
# f5-client.sh RELEASE: an actual released client against this head's broker
set -uo pipefail
work=$(mktemp -d); printf 'CLIENT_HEAD %s\n' "$(git rev-parse HEAD)"; git fetch -q origin "refs/tags/$1:refs/tags/$1" || exit 1; printf 'RELEASE %s %s\n' "$1" "$(git rev-parse "$1^{commit}")"
bash packages/envoy/scripts/build-released-scalar-client.sh --commit "$1" --out "$work/released" || exit 1
BROKER_TEST_RELEASED_CLIENT=$work/released go -C packages/envoy test -tags testhooks -count=1 -v -timeout 10m -run '^(TestThePreviousReleasedVerifierReadsTheExpandedScalarAnswer|TestTheBinaryBoundsScalarValidity|TestTheBinarySeparatesIntrospectionFromApprovalTraffic)$' ./cmd/cipherd 2>&1 | grep -aE '^(=== RUN|--- |ok|FAIL|PASS|panic)|--- |_test\.go:[0-9]+: '; rc=${PIPESTATUS[0]}; printf 'CLIENT_EXIT %d\n' "$rc"; exit "$rc"
