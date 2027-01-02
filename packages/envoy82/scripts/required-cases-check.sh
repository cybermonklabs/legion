#!/usr/bin/env bash
set -euo pipefail

refuse() {
  printf 'required-cases-check: %s: %s\n' "${TEST_TARGET:-this test}" "$1" >&2
  exit 1
}

given=("$@")
shift
run='' runs=0
while (($# > 0)); do
  case $1 in
    -test.run | --test.run)
      runs=$((runs + 1)) run=${2:-}
      (($# < 2)) || shift
      ;;
    -test.run=* | --test.run=*) runs=$((runs + 1)) run=${1#*=} ;;
  esac
  shift
done
((runs == 1)) || refuse "want one -test.run, got $runs"
[[ $run =~ ^\^\(([A-Za-z0-9_|]+)\)\$$ ]] || refuse "-test.run lists no whole test names: $run"
listed=$(tr '|' '\n' <<<"${BASH_REMATCH[1]}" | LC_ALL=C sort)
if [[ -n ${REQUIRED_CASES+set} ]]; then
  read -ra required <<<"$REQUIRED_CASES"
  ((${#required[@]} > 0)) || refuse "REQUIRED_CASES names no test"
  [[ $listed == "$(printf '%s\n' "${required[@]}" | LC_ALL=C sort)" ]] ||
    refuse "-test.run lists ${listed//$'\n'/ }, not the tests REQUIRED_CASES names: ${required[*]}"
fi

pinned_jq="${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}/_main/packages/envoy/scripts/pinned-jq"
[[ -x $pinned_jq/jq ]] || refuse "no jq at $pinned_jq/jq: the check's target holds //packages/envoy/scripts:pinned_jq in its data"
export PATH="$pinned_jq:$PATH"

cases=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel sets TEST_UNDECLARED_OUTPUTS_DIR for a test}/casecap
records=("$cases"/go-*.jsonl)
[[ ${#records[@]} == 1 && -f ${records[0]} ]] || refuse "want one case record in $cases, got ${records[*]##*/}"
ran=$(jq -r '.case // empty' "${records[0]}" | LC_ALL=C sort)
[[ $ran == "$listed" ]] ||
  refuse "the tests that ran are not the tests listed (< listed, > ran):"$'\n'"$(diff <(printf '%s\n' "$listed") <(printf '%s\n' "$ran") || true)"
printf 'required-cases-check: %s: each of the %s listed tests ran once\n' "${TEST_TARGET:-this test}" "$(wc -l <<<"$listed")"

exec "$TEST_SRCDIR/_main/packages/envoy/scripts/database-skips-check.sh" "${given[@]}"
