#!/usr/bin/env bash
# test-pair.sh [CASE...]: script tests of v1same_pair.py, c-v1-same's #6916 comparison (L-6916), on
# constructed captures of both servers. JOB_DIR (default the parent) points it at a copy of the
# scripts, which controls.sh breaks.
set -uo pipefail
export PYTHONDONTWRITEBYTECODE=1
JOB=${JOB_DIR:-$(cd "$(dirname "$0")/.." && pwd)}
WORK=$(mktemp -d "${TMPDIR:-/tmp}/pair-tests.XXXXXX")
trap 'rm -rf "$WORK"' EXIT

want() { [[ $1 == *"$2"* ]] || { echo "missing: $2"; return 1; }; }

# plan: three reads, a 200 of an issue, a 200 of a document and a read of a route neither server
# serves; each is a required cell.
plan() {
  rm -rf "$WORK/plan" "$WORK/base" "$WORK/head" "$WORK/out"
  mkdir -p "$WORK/plan" "$WORK/base" "$WORK/head"
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' \
    k1 'GET /api/v1/issues/{key}' 'trees=0;as_of=none;form=plain' PRJA-1 /api/v1/issues/PRJA-1 agent 0 success issue \
    k2 'GET /api/v1/artifacts/{id}' 'trees=0;as_of=none;form=plain' doc-1 /api/v1/artifacts/doc-1 agent 0 success issue \
    k3 'GET /api/v1/issues/{key}/attestations' 'trees=0;as_of=none;form=plain' PRJA-1 /api/v1/issues/PRJA-1/attestations agent 0 success issue \
    > "$WORK/plan/requests.tsv"
  cut -f2,9,3 "$WORK/plan/requests.tsv" | awk -F'\t' '{ print $1 "\t" $3 "\t" $2 }' > "$WORK/plan/required.tsv"
  echo '{"dispatch_commit": "5ac82ddccc719337300987e81f9c31d8ee2b0e5a"}' > "$WORK/base/build.json"
  echo '{"dispatch_commit": "2fce637071ff7ed855cf2f52ba05411935db804c"}' > "$WORK/head/build.json"
  for side in base head; do
    put "$side" k1 200 application/json '{"key":"PRJA-1","referenced_by_count":3,"links":[{"referenced_by_count":1}]}'
    put "$side" k2 200 application/json '{"id":"doc-1","referenced_by_count":2}'
    put "$side" k3 404 text/plain '404 page not found'
  done
}
put() { printf '%s\n%s\n' "$3" "$4" > "$WORK/$1/$2.status"; printf '%s' "$5" > "$WORK/$1/$2.body"; }
pair() { python3 "$JOB/v1same_pair.py" "$WORK/plan" "$WORK/base" "$WORK/head" "$WORK/out"; }

case_equal() {
  local out
  plan
  out=$(pair) || { echo "$out"; cat "$WORK/out/differences.txt"; return 1; }
  want "$out" "v1same-pair: the base 5ac82ddccc719337300987e81f9c31d8ee2b0e5a, the head 2fce637071ff7ed855cf2f52ba05411935db804c: 2 identical bodies and 1 equal refusals (404x1) of 3 reads, 0 differences, 0 required cells with no equal read" &&
    grep -qx $'GET /api/v1/issues/{key}/attestations\treads=1\tidentical=0\tequal_refusals=404x1\tdifferences=0' "$WORK/out/routes.tsv" ||
    { cat "$WORK/out/routes.tsv"; return 1; }
}

# A refusal is equal only when its bodies are: the same status alone does not pass.
case_status_only() {
  local out
  plan
  put head k3 404 text/plain '{"error":{"code":"NOT_FOUND"}}'
  out=$(pair)
  [ $? = 1 ] && want "$out" "0 equal refusals (none) of 3 reads, 1 differences" &&
    want "$(cat "$WORK/out/differences.txt")" "k3 GET /api/v1/issues/{key}/attestations trees=0;as_of=none;form=plain PRJA-1: 404 on both sides, the bodies differ at byte 0" ||
    { echo "$out"; cat "$WORK/out/differences.txt"; echo "a refusal with the same status and another body passed"; return 1; }
}

case_status_differs() {
  plan
  put head k3 400 text/plain '404 page not found'
  [ "$(pair > /dev/null; echo $?)" = 1 ] && want "$(cat "$WORK/out/differences.txt")" "k3 GET /api/v1/issues/{key}/attestations trees=0;as_of=none;form=plain PRJA-1: the base answered 404, the head 400" ||
    { cat "$WORK/out/differences.txt"; return 1; }
}

case_content_type() {
  plan
  put head k2 200 text/plain '{"id":"doc-1","referenced_by_count":2}'
  [ "$(pair > /dev/null; echo $?)" = 1 ] && want "$(cat "$WORK/out/differences.txt")" "Content-Type: the base 'application/json', the head 'text/plain'" ||
    { cat "$WORK/out/differences.txt"; return 1; }
}

# Only the top-level referenced_by_count of a 200 of GET /api/v1/issues/{key} is masked.
case_mask() {
  local out
  plan
  put head k1 200 application/json '{"key":"PRJA-1","referenced_by_count":17,"links":[{"referenced_by_count":1}]}'
  out=$(pair) || { cat "$WORK/out/differences.txt"; echo "the issue read's top-level count was not masked"; return 1; }
  put head k1 200 application/json '{"key":"PRJA-1","referenced_by_count":17,"links":[{"referenced_by_count":9}]}'
  [ "$(pair > /dev/null; echo $?)" = 1 ] || { echo "a nested referenced_by_count was masked"; return 1; }
  plan
  put head k2 200 application/json '{"id":"doc-1","referenced_by_count":5}'
  [ "$(pair > /dev/null; echo $?)" = 1 ] && want "$(cat "$WORK/out/differences.txt")" "k2 GET /api/v1/artifacts/{id}" ||
    { cat "$WORK/out/differences.txt"; echo "another entry's referenced_by_count was masked"; return 1; }
}

case_missing_side() {
  plan
  rm "$WORK/head/k2.body"
  [ "$(pair > /dev/null; echo $?)" = 1 ] && want "$(cat "$WORK/out/differences.txt")" "k2 GET /api/v1/artifacts/{id} trees=0;as_of=none;form=plain doc-1: no answer at the head" ||
    { cat "$WORK/out/differences.txt"; return 1; }
}

case_coverage() {
  local out
  plan
  printf 'GET /api/v1/issues/{key}/comments\tissue\ttrees=0;as_of=none;form=plain\n' >> "$WORK/plan/required.tsv"
  out=$(pair)
  [ $? = 1 ] && want "$out" "1 required cells with no equal read" &&
    grep -qx $'GET /api/v1/issues/{key}/comments\tissue\ttrees=0;as_of=none;form=plain' "$WORK/out/missing.tsv" ||
    { echo "$out"; cat "$WORK/out/missing.tsv"; return 1; }
}

CASES=(equal status_only status_differs content_type mask missing_side coverage)
[ "$#" = 0 ] || CASES=("$@")
failed=0
for c in "${CASES[@]}"; do
  if ("case_$c") > "$WORK/$c.log" 2>&1; then
    echo "PASS $c"
  else
    echo "FAIL $c"
    tail -n 25 "$WORK/$c.log" | sed 's/^/  | /'
    failed=1
  fi
done
exit "$failed"
