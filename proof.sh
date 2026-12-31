#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
for i in $(seq 0 7); do mkdir -p $W/js$i; $W/nats-server -js -a 127.0.0.1 -p $((4300+i)) -m $((8300+i)) -sd $W/js$i > $W/nats$i.log 2>&1 & done
f() { grep -aE '^\s*--- (FAIL|PASS)|^(ok|FAIL|panic)|_test\.go:[0-9]+: |cannot use|undefined|DATA RACE' | sed -E 's/\([0-9.]+s\)//' | cut -c1-360 | sort | uniq -c | sort -rn | head -${1:-14}; }
cd packages/daemon
echo "== vet"; go vet ./internal/daemon; echo "exit $?"; go vet -tags e2e ./internal/daemon; echo "exit $?"
echo "== the forced order, repaired, 20 times"; go test -race -vet=off -count=20 -timeout 600s ./internal/daemon -run '^TestTheFirstRosterPassIsMarkedWhileTheNextPassHoldsAConnection$' -v 2>&1 | f
echo "== the forced order, without the repair"; cp internal/daemon/task_reconcile.go $W/keep.go; sed -i '/^\t\tctx := pg.Worker(ctx, pg.ClassSupervise)$/d' internal/daemon/task_reconcile.go; git diff --stat -- internal/daemon/task_reconcile.go | tail -1
go test -vet=off -count=2 -timeout 60s ./internal/daemon -run '^TestTheFirstRosterPassIsMarkedWhileTheNextPassHoldsAConnection$' 2>&1 | grep -vE 'goroutine|\.go:[0-9]+ \+0x' | f
go test -race -vet=off -c -o $W/old ./internal/daemon; cp $W/keep.go internal/daemon/task_reconcile.go; go test -race -vet=off -c -o $W/new ./internal/daemon
echo "== built"; cd internal/daemon
one() { i=${SLOT:-0}; export LEGION_TEST_NATS_URL=nats://127.0.0.1:$((4300+i)) LEGION_TEST_NATS_MONITOR_URL=http://127.0.0.1:$((8300+i)); timeout 120 $W/$1 -test.run "^$2\$" -test.timeout 100s -test.v > $W/o.$1.$2.$3 2>&1; r=$?; echo "TRY $1 $2 exit $r"; [ $r = 0 ] || { grep -aE 'could not mark the end|_test\.go:[0-9]+: ' $W/o.$1.$2.$3 | grep -v healthz | cut -c1-330 | head -3 | sed "s/^/WHY $1 /"; }; rm -f $W/o.$1.$2.$3; }
export -f one; export W
{ for n in $(seq 80); do echo "old TestADaemonRestartMakesNoGitHubCallsBeyondItsCount $n"; echo "new TestADaemonRestartMakesNoGitHubCallsBeyondItsCount $n"; done; } | xargs --process-slot-var=SLOT -P 8 -L1 bash -c 'one $0 $1 $2' > $W/tries; grep -a '^TRY' $W/tries | sort | uniq -c; grep -a '^WHY' $W/tries | grep -aoE '^WHY (old|new)|could not mark the end[^"]*|"error":"[^"]*"|[a-z_]+_test\.go:[0-9]+' | paste -sd' ' | sed 's/WHY/\nWHY/g' | sort | uniq -c | head -20
echo "== end"
