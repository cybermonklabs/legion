#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"; W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
f() { grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: |cannot use|undefined|DATA RACE' | cut -c1-400 | head -60; }
cd packages/envoy
echo "== gofmt"; gofmt -l internal/cipher/natscallout
echo "== vet"; go vet ./internal/cipher/natscallout; echo "exit $?"; go vet -tags testhooks ./internal/cipher/natscallout; echo "exit $?"
echo "== package, race"; go test -race -count=1 -timeout 1200s ./internal/cipher/natscallout 2>&1 | f; echo "exit ${PIPESTATUS[0]}"
echo "== loaded: every login loop test, 1000 runs, 40 at a time"
go test -race -c -o $W/n.test ./internal/cipher/natscallout || exit 9
cd internal/cipher/natscallout
run() { $W/n.test -test.run '^TestLoginLevelLoop' -test.count=1 -test.timeout 280s > $W/r.$1 2>&1; r=$?; [ $r = 0 ] || { echo "LOAD $1 exit $r"; grep -aE '^\s*--- FAIL|_test\.go:[0-9]+: |Error:|panic' $W/r.$1 | cut -c1-300 | head -8; }; grep -acE '^PASS$' $W/r.$1 >> $W/passes; rm -f $W/r.$1; }
export -f run; export W
seq 1000 | xargs -P 40 -I{} bash -c 'run {}'
echo "LOAD passes $(awk '{s+=$1} END{print s}' $W/passes) of 1000"
echo "== end"
