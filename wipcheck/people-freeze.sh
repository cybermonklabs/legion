#!/usr/bin/env bash
# people-freeze.sh: a server that is frozen stands still once Freeze returns: the tests that freeze a server, many at once on a busy machine, first as they are and then with a Freeze that only sends the signal
set -uo pipefail; bad=0; F=packages/envoy/internal/testnats/process.go
R='^(TestEachRevisionOfAPreparationFinishesByItself|TestAServerThatStandsStillKeepsTheEndOpenAndCutsOnceItGoesOn|TestFrozenMoveDoesNotWaitForItsCut|TestFrozenListChangeUsesExpiryWithoutAFalseProof)$'
round() { # NAME PATTERN COPIES COUNT
  go -C packages/envoy test -tags testhooks -c -o /tmp/$1.test ./cmd/cipherd || return 1
  local pids=(); for i in $(seq $3); do (cd packages/envoy/cmd/cipherd; GOMAXPROCS=3 /tmp/$1.test -test.run "$2" -test.count=$4 -test.v -test.timeout 14m >/tmp/$1.$i.log 2>&1) & pids+=($!); done
  for i in $(seq 10); do timeout 900 sh -c 'while :; do :; done' & burn[$i]=$!; done; wait "${pids[@]}"; kill "${burn[@]}" 2>/dev/null
  echo "FREEZE $1: passed $(cat /tmp/$1.*.log | grep -ac '^--- PASS'), failed $(cat /tmp/$1.*.log | grep -ac '^--- FAIL')"; cat /tmp/$1.*.log | grep -aE '^--- FAIL|_live_test\.go:[0-9]+: |panic' | grep -aE 'FAIL|revisions are open|want|still' | sort | uniq -c | cut -c1-260 | head -20
}
declare -A burn
round fixed "$R" 8 5 || bad=1; grep -aq '^--- FAIL' /tmp/fixed.*.log && bad=1
python3 -I - "$F" <<'P'
import sys,re
p=sys.argv[1]; t=open(p).read(); i=t.index('\tvar state syscall.WaitStatus\n'); j=t.index('\tgoOn = sync.OnceFunc',i); open(p,'w').write(t[:i]+t[j:])
P
round signal '^TestEachRevisionOfAPreparationFinishesByItself$' 10 12
echo "FREEZE_EXIT $bad"; exit $bad
