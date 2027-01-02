#!/bin/bash
# locked.sh <out file> <command...>: one launch under the shared launch lock; the lock goes back once the job stands or the launch ends
L=$TMPDIR/launching-10507; O=$1; shift
until mkdir "$L" 2>/dev/null; do find "$L" -maxdepth 0 -mmin +6 -exec rmdir {} \; 2>/dev/null; sleep 5; done
echo "$(date -u +%H:%M:%S) lock taken"; rm -f "$O"; B=$(date +%s)
( until grep -q 'job builds/' "$O" 2>/dev/null; do sleep 2; kill -0 $$ 2>/dev/null || break; [ $(( $(date +%s) - B )) -lt 600 ] && touch -c "$L"; done; rmdir "$L" 2>/dev/null ) & W=$!
"$@" 2>&1 | tee "$O"; E=${PIPESTATUS[0]}
kill -0 $W 2>/dev/null && { kill $W; rmdir "$L" 2>/dev/null; echo "launch ended with no job seen: lock given back"; }
exit $E
