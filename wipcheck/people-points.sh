#!/usr/bin/env bash
# people-points.sh: #16521 with the repair of HubProcess.Freeze: both clients, the tests that freeze a server, the faults on the number
set -uo pipefail; bad=0
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
step() { n=$1; shift; "$@" >/tmp/$n.log 2>&1; rc=$?; echo "POINTS_${n}_EXIT $rc"; grep -hE '^(ok|FAIL|---|PASS:|UNKNOWN|MISSED)|_test\.go:[0-9]+: .*(want|gave up)|[0-9]+ (pass|fail)|mutants' /tmp/$n.log | cut -c1-260 | tail -40; [ $rc = 0 ] || { bad=1; tail -25 /tmp/$n.log | cut -c1-300; }; }
for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); step vet_$tag go -C packages/envoy vet "${f[@]}" ./internal/cipherclient ./internal/testnats/... ./cmd/cipherd; done
step cipherclient go -C packages/envoy test -tags testhooks -count=1 ./internal/cipherclient
step frozen go -C packages/envoy test -tags testhooks -race -count=5 -timeout 25m -v -run 'TestAServerThatStandsStillKeepsTheEndOpenAndCutsOnceItGoesOn|TestFrozenMoveDoesNotWaitForItsCut|TestFrozenListChangeUsesExpiryWithoutAFalseProof' ./cmd/cipherd
step install bun install --frozen-lockfile
step ts bash -c "cd packages/cipher-client && bun test src/__tests__/mail-path.test.ts src/__tests__/wire.test.ts && bun run typecheck"
step faults packages/envoy/scripts/airlock-mutants.sh nats-session-path-client-number-below-zero nats-session-path-number-missing-in-a-file-as-zero nats-session-path-number-missing-in-an-answer-as-zero nats-session-path-number-missing-in-a-check-as-zero nats-session-path-number-left-out-of-the-file
echo "POINTS_EXIT $bad"; exit $bad
