#!/usr/bin/env bash
# usage: run.sh <commit> <log name> <release> <label>...
set -uo pipefail
unset GIT_DIR GIT_INDEX_FILE
D=/legion/scratch/tmp/fd-tester7; cd /legion/workspaces/cybermonklabs/legion/infra-10507
c=$1 n=$2 r=$3; shift 3
args=(); for l in "$@"; do args+=(--bazel "$l"); done
"$LEGION_REMOTE_TEST" --ref "$c" --out "$D/$n.log" --submit-once --two-builds-previous "$r" "${args[@]}" > "$D/$n.out" 2>&1; echo "$n exit $?" | tee -a "$D/$n.out"
grep -a 'run-record' "$D/$n.out" | tail -1 | cut -c1-300
tr -d '\026' < "$D/$n.log" | grep -aE '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)|^ *--- (FAIL|PASS): |zz_tester_[a-z_]+_test.go:[0-9]+|panic:' | sed 's/  */ /g' | cut -c1-520 | awk '!s[$0]++' | head -140
