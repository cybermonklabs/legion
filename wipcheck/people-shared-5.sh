#!/usr/bin/env bash
# people-shared-5.sh: the same broker tests as people-shared-3.sh, each named as it runs; a test that hangs shows its stacks
set -uo pipefail
export GOMAXPROCS=8
cd packages/envoy
grep -n '^const batchesAtOnce' internal/cipher/logindb/writes.go
names=$(cd cmd/cipherd && grep -hoE '^func (Test\w+)' $(ls *_test.go | grep -E 'session_(paths|lists|access)|login_|people|connection_cut_test') | sed 's/func //' | sort -u | paste -sd'|')
go test -c -tags testhooks -o /tmp/cipherd.test ./cmd/cipherd/ || exit 1
cd cmd/cipherd
/tmp/cipherd.test -test.v -test.timeout 10m -test.run "^($names)\$" > /tmp/broker.log 2>&1 &
pid=$!
tail -n +1 --pid="$pid" -f /tmp/broker.log | grep --line-buffered -aE '^=== RUN +[^/]+$|^\s*--- |_test\.go:[0-9]+: ' | cut -c1-300
wait "$pid"; printf 'SHARED_BROKER_EXIT %d\n' "$?"
grep -aA12 -E '^panic: test timed out' /tmp/broker.log | cut -c1-300
grep -aE '^goroutine |cipherd|logindb|sessionpath|sessionlist|natscallout' /tmp/broker.log | grep -aA400 -E '^goroutine ' | cut -c1-200 | tail -n 500
echo SHARED_DONE
