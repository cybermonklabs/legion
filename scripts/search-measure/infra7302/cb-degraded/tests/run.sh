#!/usr/bin/env bash
set -uo pipefail
export LC_ALL=C
here=$(realpath -e -- "$(dirname "${BASH_SOURCE[0]}")") || exit 2
head=cec62c7d00bba768f7f602e178f810bfc998d88e
[[ $# == 2 && $1 == "$head" && $2 =~ ^[1-9][0-9]*$ ]] ||
  { printf 'usage: run.sh %s <Bazel memory MiB>\n' "$head" >&2; exit 64; }
out=/work/out/tests
mkdir -p "$out" || exit 2
bash "$here/../../cb-totals/run.sh" "$head" "$2" "$here/names.txt" "$here/controls.tsv"
raw=$?
printf '%s\n' "$raw" >"$out/runner.exit" || exit 2
python3 "$here/verify-rows.py" "$out" "$head" "$here" --control-selection=affected >"$out/rows.log" 2>&1
rows=$?
printf '%s\n' "$rows" >"$out/rows.exit" || exit 2
cat "$out/rows.log"
((raw == 0)) || exit "$raw"
exit "$rows"
