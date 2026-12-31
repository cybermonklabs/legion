#!/usr/bin/env bash
# run.sh BASE HEAD: records what the calls of wire_test.go.txt send to Postgres on BASE and on HEAD
# with DISPATCH_RECIPIENTS_AT_COMMIT off, and compares each call's write transactions whole.
# Then the control: HEAD with the recording on, against the same BASE.
set -uo pipefail
base=$1 head=$2; cd "$(git rev-parse --show-toplevel)" || exit 1
program=$(mktemp -d) out=$(mktemp -d); cp recording/* "$program"; unset DISPATCH_RECIPIENTS_AT_COMMIT
at=packages/envoy/internal/dispatch/api/tests/zzwire
echo "== program $(git rev-parse HEAD), base $base, head $head"
record() {
  local commit=$1 name=$2 on=$3
  git cat-file -e "$commit^{commit}" 2>/dev/null || git fetch -q https://github.com/cybermonklabs/legion "$commit"
  git checkout -q -f "$commit" || exit 1
  mkdir -p "$at" "$out/$name"
  cp "$program/wire_test.go.txt" "$at/wire_test.go"; cp "$program/main_test.go.txt" "$at/main_test.go"
  (cd packages/envoy && ZZ_RECORD=$on SQLPRINT_DIR=$out/$name go test -tags testhooks ./internal/dispatch/api/tests/zzwire -run '^TestZZWire$' -count=6 -v >"$out/$name.log" 2>&1)
  echo "exit $name $?"
  grep -aE '^== |wire_test.go:[0-9]+|^(FAIL|panic)|^#|\.go:[0-9]+:[0-9]+: ' "$out/$name.log" | cut -c1-260 | sort | uniq -c | head -20 | sed 's/^/== | /'
  rm -rf "$at"
}
record "$base" base off
record "$head" head off
record "$head" control on
compare() { python3 "$program/bytx.py" "$out/base" "$out/$1" "${@:2}" 2>&1 | sed 's/^/== /'; }
echo "== recording off, the values that differ by chance masked"; compare head mask show
echo "== CONTROL, recording on (differences expected)"; compare control mask
echo "== end"
