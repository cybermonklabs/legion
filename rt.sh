#!/bin/bash
# usage: rt.sh <name> <commit> <tool args...>
n=$1; c=$2; shift 2
cd $LEGION_WORKSPACE
"$LEGION_REMOTE_TEST" --ref "$c" "$@" > $TMPDIR/ow/rt-$n.log 2>&1; rc=$?
echo "$n exit $rc"
F=$(grep -aoE "/legion/scratch/tmp/legion-remote-test[^ ]*\.log" $TMPDIR/ow/rt-$n.log | tail -1); [ -f "$F" ] || F=$TMPDIR/ow/rt-$n.log
echo "log $F"
grep -aE "^(FAIL|TIMEOUT): //" $F | cut -d'(' -f1 | sort -u
grep -aoE "^ +✘ .*" $F | sed 's/([0-9.]*m\?s)//;s/^ *✘ *[0-9]* //' | sort | uniq -c | cut -c1-230
grep -aE "^Executed|^\(fail\)" $F | sort -u | cut -c1-230
