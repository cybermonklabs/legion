#!/usr/bin/env bash
# watch-m4.sh: ends at the first red label that is not one of the API's at M1, at each finished part not yet told (seen-m3), or when all have ended.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); L=$W/lane; S=$L/58112fc8/seen; touch $S
P="58112fc8/v1 58112fc8/o1 58112fc8/s1 58112fc8/a1 58112fc8/c1 58112fc8/o2 58112fc8/v3 58112fc8/r2 58112fc8/n1 58112fc8/b2 7ad9d627/g1 129c3d98/a1 129c3d98/b1"
while :; do new=; left=0
 for p in $P; do f=$L/${p%/*}/logs/${p#*/}.log
  r=$(grep -haE '^(FAIL|TIMEOUT): //|^//.*FAILED TO BUILD' $f 2>/dev/null | grep -oE '//[^ ]+' | { if [ ${p%/*} = 7ad9d627 ]; then grep -v '/dispatch/api:'; else cat; fi; } | sort -u)
  for x in $r; do grep -qxF "$p $x" $S || { echo "$p $x" >> $S; new="$new RED $p $x"; }; done
  if grep -qa '^LEGION_REMOTE_TEST_EXIT=' $f 2>/dev/null; then grep -qxF "end $p" $S || { echo "end $p" >> $S; new="$new END $p"; }; else left=$((left+1)); fi
 done
 [ -n "$new" ] && { date -u +%T; echo "$new"; for p in $P; do echo "$p $(grep -aoE '^Executed [^\n]*' $L/${p%/*}/logs/${p#*/}.log 2>/dev/null | tail -1)"; done; exit; }
 [ $left = 0 ] && exit; sleep 4
done
