#!/usr/bin/env bash
# people-s13-all.sh: the whole packages that an ended service's question reaches, requests also with two CPUs
set -uo pipefail
D=./internal/cipher
run() { local n=$1; shift; "$@" 2>&1 | grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- PASS|^PASS$' | cut -c1-600; printf 'ALL_%s_EXIT %d\n' "$n" "${PIPESTATUS[0]}"; }
run TWO taskset -c 0,1 go -C packages/envoy test -tags testhooks -count=1 -timeout 30m $D/requests
run PACKAGES go -C packages/envoy test -tags testhooks -count=1 -timeout 30m $D/enroll $D/requests $D/oauthstore $D/store $D/store/serviceends $D/proxy $D/api $D/approval $D/judge $D/machine $D/e2e $D/oauth $D/policy $D/natshold $D/projectaccess $D/ends $D/groups $D/logindb ./cmd/cipherd ./cmd/cipher-refgen
