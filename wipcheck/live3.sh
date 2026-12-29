#!/usr/bin/env bash
# the live tests of the paths, the lists and the login's database, three times over, and the faults of the two repaired ones
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"; E=packages/envoy
step() { local n=$1; shift; echo "=== $n starts"; "$@" 2>&1 | grep -E '^(ok|FAIL|---)|--- FAIL|gave up waiting|\.go:[0-9]+:[0-9]+:|panic' | cut -c1-300 | tail -40; echo "=== $n rc=${PIPESTATUS[0]}"; }
step vet go -C $E vet ./cmd/cipherd
bun install --frozen-lockfile >/dev/null 2>&1; echo "=== install rc=$?"
step pools go -C $E test -count=1 -timeout 10m -run 'TestACopyOpens|TestAFirstConnectionThatGoesSilent' ./cmd/cipherd
R=$(grep '^step live' wipcheck/round11.sh | sed "s/.*-run '\([^']*\)'.*/\1/"); step live go -C $E test -count=1 -timeout 15m -run "$R" ./cmd/cipherd
R=$(grep '^step again' wipcheck/round11.sh | sed "s/.*-run '\([^']*\)'.*/\1/"); step again go -C $E test -count=3 -timeout 25m -run "$R" ./cmd/cipherd
packages/envoy/scripts/airlock-mutants.sh $(cat wipcheck/live3-faults.txt)
