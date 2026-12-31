#!/usr/bin/env bash
# people-link-rest.sh LISTENER_TESTS DISPATCH_TESTS [FAULT...]: the changed packages outside the NATS core, the changed tests of the two largest, vet of the tagged tests, and the named faults
set -uo pipefail
export GOMAXPROCS=8
listener=$1 dispatch=$2; shift 2; bad=0
report() { printf 'LINK_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
shown() { grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- (PASS|SKIP)|^PASS$|^\{"'; }
go -C packages/envoy vet -tags testhooks,natslive ./cmd/listener ./internal/cipher/natscallout ./natscensus; report VET_NATSLIVE_ENVOY $?
go -C packages/envoy vet -tags testhooks,twobuild ./cmd/dispatch; report VET_TWOBUILD $?
go -C packages/envoy/infra vet -tags testhooks,natslive ./core ./gcp ./topology/realhub; report VET_NATSLIVE_INFRA $?
go -C packages/daemon vet ./internal/intake; report VET_DAEMON $?
go -C packages/daemon test -count=1 -timeout 20m ./internal/intake 2>&1 | shown; report TEST_DAEMON "${PIPESTATUS[0]}"
go -C packages/envoy test -tags testhooks -count=1 -p 3 -timeout 30m ./internal/cipher/config ./internal/cipher/wake ./cmd/dispatch-grant ./cmd/envoy-probe ./envoybus ./internal/cistore ./internal/dispatch/delivery ./internal/dispatch/mergebot ./internal/dispatch/privateprojects ./internal/storeaudit ./internal/testnats/cmd/calloutd 2>&1 | shown; report TEST_REST "${PIPESTATUS[0]}"
go -C packages/envoy test -tags testhooks -count=1 -timeout 30m -run "^($listener)\$" ./cmd/listener 2>&1 | shown; report TEST_LISTENER "${PIPESTATUS[0]}"
go -C packages/envoy test -tags testhooks -count=1 -timeout 30m -run "^($dispatch)\$" ./cmd/dispatch 2>&1 | shown; report TEST_DISPATCH "${PIPESTATUS[0]}"
[ $# = 0 ] || { bash wipcheck/why.sh "$@"; report FAULTS $?; }
printf 'LINK_RUN_EXIT %d\n' "$bad"; exit "$bad"
