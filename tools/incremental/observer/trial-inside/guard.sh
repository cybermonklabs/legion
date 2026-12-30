#!/bin/bash
# guard.sh OUT: a call that goes past everything has to stop and to be in the record. Then the same with the door open: there it has to be missing.
cd "$1"; bad=0
for p in ./raw ./rawgo; do for door in "" -d; do
  ./trial -m page -l $door -o guard.table -- $p 2> guard.log; code=$?
  lib=$(cat guard.log guard.table | grep -c '/etc/hostname'); own=$(grep -c '"/etc/hosts"' guard.log)
  echo "$p ${door:-closed}: exit $code; the look by the library is in the record $lib times, the one past everything $own times"
  if [ -z "$door" ]; then [ $code = 0 ] && [ $lib -ge 1 ] && [ $own = 1 ] || { echo "  WRONG: not seen"; bad=1; }
  else [ $own = 0 ] && echo "  with the address left out it passes unseen: the check fails, as it has to" || { echo "  WRONG: the control did not fail"; bad=1; }; fi
done; done
# The filter compares both halves of the address: the same lower half at another place has to stop.
./trial -m page -l -o guard.table -- ./low 2> guard.log; code=$?; own=$(grep -c '"/etc/hosts"' guard.log)
echo "./low: exit $code; the look from an address with the same lower half is in the record $own times"; [ $code = 0 ] && [ $own = 1 ] || { echo "  WRONG"; bad=1; }
d=$(mktemp -d); for s in "" -S; do timeout 60 ./trial -m page $s -o turns.table -- ./turns $d; echo "./turns ${s:-without the repair}: exit $?, $(grep names_moved turns.table)"; done
[ $(awk '/names_moved/{print $2}' turns.table) -gt 0 ] || { echo "  WRONG: no look saw the name of its directory change"; bad=1; }
exit $bad
