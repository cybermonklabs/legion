#!/usr/bin/env bash
# A stand-in for cloudlog.sh in stub-test.sh: $STUB_STATE/cloudlog/<job>.log, once the Job left it.
job=${1:?} out=${2:?}
[ -f "$STUB_STATE/cloudlog/$job.log" ] || { echo "pod: null"; exit 1; }
cp "$STUB_STATE/cloudlog/$job.log" "$out"
wc -l < "$out"
