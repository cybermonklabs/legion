#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
B=64dd16ed83ce68ef691361bf039e2ccf93e98d75
cd packages/daemon
echo "== gofmt [$(gofmt -l internal/daemon internal/record internal/notify internal/intake internal/store internal/workflow | tr '\n' ' ')]"
echo "== vet"; go vet ./... 2>&1 | grep -v downloading | head -20; echo "exit ${PIPESTATUS[0]}"; go vet -tags e2e ./internal/daemon ./internal/intake; echo "exit $?"; go vet -tags testhooks ./internal/daemon ./internal/intake; echo "exit $?"
f() { grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: |cannot use|undefined|DATA RACE' | grep -v healthz | cut -c1-330 | head -${1:-40}; }
echo "== packages"; go test -vet=off -count=1 -timeout 2400s ./internal/record ./internal/notify ./internal/store ./internal/workflow ./internal/corerun/... ./internal/config ./internal/fault ./internal/intake 2>&1 | grep -v 'no test files' | f 60
files="catch_up_*_test.go closed_child_*_test.go commit_outcome_test.go goal_check_lifecycle_test.go hook_prompt*_test.go kept_*_test.go earlier_release_copy_test.go notice_*_test.go outbox_*_test.go outbox_test.go owner_notice_end_test.go phase_ended_test.go podupdate_ask_test.go refusal_key_test.go retired_notice_parity_test.go role_*_test.go servicetoken_test.go stored_notices_test.go wake_catch_up_test.go"
names() { (cd $1/internal/daemon && for g in $files; do for x in $g; do [ -f $x ] && ! head -1 $x | grep -q '^//go:build' && grep -hoE '^func Test[A-Za-z0-9_]+\(t \*testing\.T\)' $x; done; done | sed -E 's/^func (Test[A-Za-z0-9_]+).*/\1/' | sort -u); }
run() { n=$(names $2 | paste -sd'|'); echo "== $1: $(names $2 | wc -l) tests of internal/daemon"; (cd $2 && go test -vet=off -count=1 -timeout 2400s ./internal/daemon -run "^($n)\$" -v > $W/$1.log 2>&1); echo "exit $?"; tr -d '\026' < $W/$1.log | grep -aE '^--- (PASS|FAIL|SKIP)' | awk '{print $2}' | sort | uniq -c; tr -d '\026' < $W/$1.log | grep -aE '^--- FAIL: Test' | awk '{print $3}' | sort -u > $W/$1.red; tr -d '\026' < $W/$1.log | grep -aE '^\s*--- FAIL|^panic|[a-z_]+_test\.go:[0-9]+: ' | grep -v healthz | grep -A2 -aE -- '--- FAIL' | cut -c1-300 | head -40; }
D=$W/base; mkdir -p $D; git fetch -q --depth 1 https://github.com/cybermonklabs/legion.git $B && git -C "$(git rev-parse --show-toplevel)" archive $B | tar -x -C $D || { echo "NOTREE"; exit 7; }
run with $PWD; run without $D/packages/daemon
echo "== red only with K: $(comm -23 $W/with.red $W/without.red | tr '\n' ' ')"; echo "== red only without K: $(comm -13 $W/with.red $W/without.red | tr '\n' ' ')"; echo "== red on both: $(comm -12 $W/with.red $W/without.red | tr '\n' ' ')"
echo "== kept_message_work_over"; tr -d '\026' < $W/with.log | grep -aE '^\s*--- ' | grep -aiE "$(cd internal/daemon && grep -hoE '^func Test[A-Za-z0-9_]+' kept_message_work_over_test.go | sed 's/func //' | paste -sd'|')" | cut -c1-200
echo "== end"
