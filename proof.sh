#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
cd packages/daemon
echo "== gofmt [$(gofmt -l internal/daemon internal/record internal/notify internal/intake internal/store internal/workflow | tr '\n' ' ')]"
echo "== vet"; go vet ./... 2>&1 | grep -v downloading | head -20; echo "exit ${PIPESTATUS[0]}"; go vet -tags e2e ./internal/daemon ./internal/intake; echo "exit $?"; go vet -tags testhooks ./internal/daemon ./internal/intake; echo "exit $?"
echo "== record"; go test -race -vet=off -count=1 -timeout 1500s ./internal/record ./internal/notify 2>&1 | grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: ' | cut -c1-300 | head -20
T=$(cd internal/daemon && grep -hoE '^func Test[A-Za-z0-9_]+' kept_message_work_over_test.go kept_role_message*_test.go refusal_key_test.go earlier_release_copy_test.go catch_up_settling_test.go catch_up_copy_lock_test.go catch_up_claims_test.go stored_notices_test.go closed_child_rehold_cases_test.go closed_child_rehold_repro_test.go notice_exceptions_test.go 2>/dev/null | sed 's/func //' | sort -u | paste -sd'|')
echo "== kept messages, copies, catch-ups: $(echo "$T" | tr '|' '\n' | wc -l) tests"; go test -race -vet=off -count=1 -timeout 2000s ./internal/daemon -run "^($T)\$" -v > $W/k.log 2>&1; echo "exit $?"; tr -d '\026' < $W/k.log | grep -aE '^--- (PASS|FAIL|SKIP)' | awk '{print $2}' | sort | uniq -c; tr -d '\026' < $W/k.log | grep -aE '^\s*--- FAIL|^panic|DATA RACE' | cut -c1-260 | head -20; echo "subtests of kept_message_work_over: $(tr -d '\026' < $W/k.log | grep -acE '^\s+--- PASS: TestAKeptMessage') pass"
echo "== end"
