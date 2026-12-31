#!/usr/bin/env bash
# people-cutfix-parts.sh: the three live parts of the cut, each alone on four processors as Bazel runs it on GitHub's machines, with the time of each step
set -uo pipefail; bad=0
go -C packages/envoy test -tags testhooks -c -o /tmp/cipherd.test ./cmd/cipherd || exit 1
cd packages/envoy/cmd/cipherd; export GOMAXPROCS=4
declare -A P=([cut]='^(TestTheConnectionsOfAnEndedRightAreCutWithinTenSeconds|TestASignInThatWasJudgedBeforeTheEndIsCut|TestNothingFromAfterTheEndReachesASessionOnAServerThatIsCutOff)$' [frozen]='^(TestAServerThatStandsStillKeepsTheEndOpenAndCutsOnceItGoesOn|TestFrozenMoveDoesNotWaitForItsCut|TestFrozenListChangeUsesExpiryWithoutAFalseProof)$' [look]='^(TestRestartedProgramChangesListAfterAbsentLook|TestPresentOrRenewedFirstListBlocksAReplacement)$')
cpus=$(taskset -pc $$ | sed 's/.*: //' | python3 -I -c "
o=[]
for p in input().split(','):
    a,_,b=p.partition('-'); o+=range(int(a),int(b or a)+1)
print(','.join(map(str,o[:4])))")
for round in 1 2; do for p in look cut frozen; do
  s=$(date +%s%N); taskset -c "$cpus" /tmp/cipherd.test -test.v -test.timeout 10m -test.run "${P[$p]}" 2>&1 | while IFS= read -r l; do printf '%6.1f %s\n' "$(( ($(date +%s%N)-s)/1000000 ))e-3" "$l"; done > /tmp/$p.$round.log; rc=${PIPESTATUS[0]}; [ $rc = 0 ] || bad=1
  echo "PART $p round $round rc $rc $(( ($(date +%s%N)-s)/1000000 )) ms on $cpus"
  grep -aE '=== (RUN|PAUSE|CONT)|--- (PASS|FAIL)|connection_cut|closer|ready|nats-server|listening|started' /tmp/$p.$round.log | grep -vE 'trace' | cut -c1-230 | head -$([ $round = 1 ] && echo 150 || echo 60)
done; done
echo "CUTFIX_PARTS_EXIT $bad"; exit $bad
