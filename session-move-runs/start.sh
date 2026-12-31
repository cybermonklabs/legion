#!/usr/bin/env bash
set -uo pipefail
name=$1; shift
out=$(cat /legion/scratch/tmp/command.dir)/runs/$name.log
"$LEGION_REMOTE_TEST" --ref $REF "$@" >"$out" 2>&1
rc=$?
echo "exit $rc"; grep -aE '^run |LEGION_REMOTE_TEST_RUN|out/legion/|results/legion/|FAILED|TIMEOUT|^Executed|NO STATUS|vet: |^VET' "$out" | cut -c1-300 | tail -40
