#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
printf 'TRANSPORT_PROOF_HEAD %s\n' "$(git rev-parse HEAD)"
go -C packages/envoy vet -tags testhooks ./scripts/testdata/revocation-probe
rc=$?
printf 'TRANSPORT_VET_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
go -C packages/envoy test -tags testhooks -count=1 -v ./scripts/testdata/revocation-probe
rc=$?
printf 'TRANSPORT_TEST_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bash wipcheck/why.sh nats-batch-observation-drifts nats-batch-timing-omits-outside nats-introspection-emits-eight nats-introspection-accepts-only-six nats-introspection-reuses-eight nats-introspection-refresh-keeps-old-rate
rc=$?
printf 'TRANSPORT_CONTROLS_EXIT %d\n' "$rc"
exit "$rc"
