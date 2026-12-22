#!/usr/bin/env bash
# Tests for convert-uncached-tests.py. Outside Bazel:
#   CONVERT_TEST_BUILDOZER=$(command -v buildozer) scripts/convert-uncached-tests.test.sh
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$here/convert-uncached-tests.py
fixtures=$here/testdata/convert-uncached-tests
buildozer=${CONVERT_TEST_BUILDOZER:?CONVERT_TEST_BUILDOZER names the buildozer the script runs}
[[ $buildozer == /* ]] || buildozer=${TEST_SRCDIR:?a relative CONVERT_TEST_BUILDOZER is an rlocationpath}/$buildozer
[ -x "$buildozer" ] || { echo "convert-uncached-tests.test.sh: $buildozer is no executable file" >&2; exit 2; }
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

convert() {
  local category=$1 program=$2 ws=$3 in rel status=0
  mkdir -p "$ws"
  : > "$ws/MODULE.bazel"
  for in in "$fixtures/$category"/*/*.in; do
    rel=${in#"$fixtures/$category/"}
    mkdir -p "$ws/$(dirname "$rel")"
    cp "$in" "$ws/${rel%.in}" &&
      chmod u+w "$ws/${rel%.in}" || return 1
  done
  python3 "$program" --category "$category" --census "$fixtures/census.tsv" --skip "$fixtures/skip.tsv" \
    --workspace "$ws" --buildozer "$buildozer" > "$ws.report" 2> "$ws.stderr" || status=$?
  printf '%s\n' "$status" > "$ws.status"
}

# Buildozer reads both files as rules, without comparing comments, spacing, or rule order.
build_contract() {
  local file=$1 output=$2 status=0
  "$buildozer" -output_json \
    'print kind name args checkout command data deadline env env_inherit of race services src srcs tags' \
    '-:*' < "$file" > "$output.json" || status=$?
  [ "$status" = 0 ] || [ "$status" = 3 ] || return 2
  python3 - "$output.json" > "$output" <<'PY'
import json
import sys

with open(sys.argv[1]) as stream:
    records = json.load(stream).get("records", [])
if not records:
    sys.exit("buildozer read no rule")
for fields in sorted(json.dumps(row["fields"], sort_keys=True) for row in records):
    print(fields)
PY
}

compare_build() {
  build_contract "$1" "$work/expected.build" &&
    build_contract "$2" "$work/actual.build" || return 2
  diff -u "$work/expected.build" "$work/actual.build"
}

report_contract() {
  python3 - "$1" <<'PY'
import json
import sys

with open(sys.argv[1]) as stream:
    for line in stream:
        print(json.dumps(json.loads(line), sort_keys=True))
PY
}

matches() {
  local category=$1 ws=$2 out rel ok=0
  for out in "$fixtures/$category"/*/*.out; do
    rel=${out#"$fixtures/$category/"}
    rel=${rel%.out}
    if ! compare_build "$out" "$ws/$rel" > "$ws.diff" 2>&1; then
      echo "$category: $rel differs from the expected $rel.out:"
      cat "$ws.diff"
      ok=1
    fi
  done
  if ! (
    report_contract "$fixtures/$category/report.jsonl" > "$work/expected.report" &&
      report_contract "$ws.report" > "$work/actual.report" &&
      diff -u "$work/expected.report" "$work/actual.report"
  ) > "$ws.diff" 2>&1; then
    echo "$category: the report differs from the expected report.jsonl:"
    cat "$ws.diff"
    ok=1
  fi
  if [ "$(cat "$ws.status")" != 0 ]; then
    echo "$category: the script exited $(cat "$ws.status"), not 0; its standard error:"
    cat "$ws.stderr"
    ok=1
  fi
  return "$ok"
}

failed=0
for category in job-postgres stale; do
  convert "$category" "$script" "$work/$category"
  if matches "$category" "$work/$category"; then
    echo "ok: $category: every BUILD file, the report and the exit status are the expected ones"
  else
    echo "FAIL: $category"
    failed=1
  fi
done

# buildozer prints {} where a package holds no part.
mkdir -p "$work/lone/t"
: > "$work/lone/MODULE.bazel"
cp "$fixtures/stale/t/BUILD.bazel.in" "$work/lone/t/BUILD.bazel" &&
  chmod u+w "$work/lone/t/BUILD.bazel" || exit 1
status=0
python3 "$script" --category stale --labels "$fixtures/lone.txt" --workspace "$work/lone" \
  --buildozer "$buildozer" > "$work/lone.report" 2> "$work/lone.stderr" || status=$?
if compare_build "$fixtures/stale/t/BUILD.bazel.out" "$work/lone/t/BUILD.bazel" > "$work/lone.diff" 2>&1 &&
  [ "$status" = 0 ]; then
  echo "ok: stale: a run whose packages hold no part converts its test"
else
  echo "FAIL: stale: a run whose packages hold no part exited $status; its standard error and the BUILD file's diff:"
  cat "$work/lone.stderr"
  cat "$work/lone.diff"
  failed=1
fi

status=0
python3 "$script" --category stale --census "$fixtures/census-no-hermetic.tsv" --workspace "$work/stale" \
  --buildozer "$buildozer" > "$work/no-hermetic.report" 2> "$work/no-hermetic.stderr" || status=$?
if [ "$status" != 0 ] && grep -q 'has no hermetic_result column' "$work/no-hermetic.stderr" && [ ! -s "$work/no-hermetic.report" ]; then
  echo "ok: stale: a census with no hermetic_result column is refused whole (exit $status)"
else
  echo "FAIL: stale: a census with no hermetic_result column exited $status; its report and standard error:"
  cat "$work/no-hermetic.report" "$work/no-hermetic.stderr"
  failed=1
fi

sed 's/^EXIT_TAGS = \["external", /EXIT_TAGS = [/' "$script" > "$work/planted.py"
if cmp -s "$script" "$work/planted.py"; then
  echo "FAIL: control: the planted edit changed nothing in the script (EXIT_TAGS moved?)"
  failed=1
else
  convert job-postgres "$work/planted.py" "$work/control"
  control_status=0
  compare_build "$fixtures/job-postgres/p/BUILD.bazel.out" "$work/control/p/BUILD.bazel" \
    > "$work/control.log" 2>&1 || control_status=$?
  if [ "$(cat "$work/control.status")" = 0 ] && [ "$control_status" = 1 ]; then
    echo "ok: control: the migrated graph retains an external tag when it should remove it"
  else
    echo "FAIL: control: expected a successful migration with different rule attributes"
    cat "$work/control.log" "$work/control.stderr"
    failed=1
  fi
fi
exit "$failed"
