#!/usr/bin/env bash
# detached.sh <script> <out>: runs the script in a session of its own, so a SIGSTOP inside it does not end the caller's job.
setsid flock /legion/scratch/tmp/infra9586/go.lock bash "$1" </dev/null >"$2" 2>&1 & P=$!
while kill -0 $P 2>/dev/null; do sleep 2; done; wait $P; echo "exit $?"
