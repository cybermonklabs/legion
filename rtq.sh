#!/bin/bash
# usage: rtq.sh <name> <launcher arguments...>: runs one launcher at a time up to its staged bundle; log in <name>.log, output in <name>.txt
S=$TMPDIR/st N=$1; shift
exec 9>$S/launch.lock; flock 9
cd /legion/repos/github.com/cybermonklabs/legion
: > $S/$N.log
$S/rt1.sh --out $S/$N.txt "$@" > $S/$N.log 2>&1 9>&- &
pid=$!
while kill -0 $pid 2>/dev/null && ! grep -qE 'source bundle: staged|fetches its source itself|attempt 1: pod' $S/$N.log; do sleep 5; done
flock -u 9; exec 9>&-
wait $pid; code=$?
echo "exit $code"; grep -vE '^\s*$' $S/$N.log | tail -4 | cut -c1-220
grep -E '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)' $S/$N.txt | sort -u | grep -v PASSED | cut -c1-160 | head -30
