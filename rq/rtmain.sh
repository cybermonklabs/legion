#!/bin/bash
# usage: rt.sh <name> args...
n=$1; shift
"$LEGION_REMOTE_TEST" --ref "$REF" --out /legion/scratch/tmp/rq/$n.log "$@" > /legion/scratch/tmp/rq/$n.out 2>&1; echo "exit $?"; tail -5 /legion/scratch/tmp/rq/$n.out | cut -c1-300
