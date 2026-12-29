#!/usr/bin/env bash
# watch-m6.sh: ends at the first red label that is not one of the API's at M1, at each finished part not yet told (seen-m3), or when all have ended.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); L=$W/lane; S=$L/80c201f9/seen; touch $S
P="80c201f9/b1 80c201f9/v1 80c201f9/o1 80c201f9/c1 80c201f9/a1 80c201f9/w1 80c201f9/v3 80c201f9/n1 80c201f9/n2 80c201f9/v4"
while :; do new=; left=0
 for p in $P; do f=$L/${p%/*}/logs/${p#*/}.log
  r=$(grep -haE '^(FAIL|TIMEOUT): //|^//.*FAILED TO BUILD' $f 2>/dev/null | grep -oE '//[^ ]+' | { if [ ${p%/*} = 7ad9d627 ]; then grep -v '/dispatch/api:'; else cat; fi; } | sort -u)
  for x in $r; do grep -qxF "$p $x" $S || { echo "$p $x" >> $S; new="$new RED $p $x"; }; done
  if grep -a '^LEGION_REMOTE_TEST_EXIT=' $f 2>/dev/null | grep -qv '=70'; then grep -qxF "end $p" $S || { echo "end $p" >> $S; new="$new END $p"; }; else left=$((left+1)); fi
 done
 [ -n "$new" ] && { date -u +%T; echo "$new"; for p in $P; do echo "$p $(grep -aoE '^Executed [^\n]*' $L/${p%/*}/logs/${p#*/}.log 2>/dev/null | tail -1)"; done; exit; }
 [ $left = 0 ] && exit; sleep 4
done
