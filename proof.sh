#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
cd packages/daemon
echo "== vet"; go vet ./internal/... 2>&1 | grep -v downloading | head -20; echo "exit ${PIPESTATUS[0]}"; go vet -tags e2e ./internal/daemon ./internal/intake; echo "exit $?"
T=$(cd internal/daemon && grep -hoE '^func Test[A-Za-z0-9_]+' servicetoken_test.go refusal_key_test.go earlier_release_copy_test.go notice_exceptions_test.go | sed 's/func //' | sort -u | paste -sd'|')
echo "== $(echo "$T" | tr '|' '\n' | wc -l) tests"; go test -vet=off -count=1 -timeout 1200s ./internal/daemon -run "^($T)\$" -v > $W/k.log 2>&1; echo "exit $?"; tr -d '\026' < $W/k.log | grep -aE '^--- (PASS|FAIL|SKIP)' | awk '{print $2}' | sort | uniq -c; tr -d '\026' < $W/k.log | grep -aE '^\s*--- FAIL|^panic' | cut -c1-260 | head -20
echo "== end"
