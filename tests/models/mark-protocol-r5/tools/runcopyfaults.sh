#!/usr/bin/env bash
# Applies each fault of tools/copy-faults.json to a copy of the model directory, one at a time, and runs its scripted
# run with `quint test`; the fault is caught when the run fails with its target property. Prints one line per fault.
# Usage: runcopyfaults.sh <out dir>
# Needs QUINT (the pinned binary) and QUINT_HOME in the environment; run from the repository root.
set -u
out=$1
M=tests/models/mark-protocol-r5
mkdir -p "$out"
python3 - "$M/tools/copy-faults.json" <<'EOF' >"$out/faults.tsv"
import json, sys
for f in json.load(open(sys.argv[1])):
    print("%s\t%s\t%s" % (f["name"], f["violates"], f["run"]))
EOF
while IFS=$'\t' read -r name prop run; do
  tree=$(mktemp -d "$out/tree.XXXXXX")
  mkdir -p "$tree/tests/models" && cp -r "$M" "$tree/tests/models/"
  if ! (cd "$tree" && patch -s -p1 <"$OLDPWD/$M/faults/$name.patch"); then
    echo "fault $name: patch does not apply"
    rm -rf -- "$tree"
    continue
  fi
  log=$out/$name.out
  (cd "$tree/$M" && "$QUINT" test mark_copy_test.qnt --main mark_copy_test --match "^${run}\$" --max-samples 1 \
    --seed 0x51a7 --verbosity 3) >"$log" 2>&1
  status=$?
  if [[ $status -ne 0 ]] && grep -q -E "expect\\(${prop}\\)" "$log"; then verdict="caught: $prop fails"
  elif [[ $status -ne 0 ]]; then verdict="run fails, but not on $prop"
  else verdict="NOT caught: the run passes"
  fi
  echo "fault $name run=$run exit=$status $verdict"
  rm -rf -- "$tree"
done <"$out/faults.tsv"
