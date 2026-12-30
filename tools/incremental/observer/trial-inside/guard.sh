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
exit $bad
