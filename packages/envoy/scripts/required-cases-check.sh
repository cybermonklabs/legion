#!/usr/bin/env bash
set -euo pipefail

refuse() {
  printf 'required-cases-check: %s: %s\n' "${TEST_TARGET:-this test}" "$1" >&2
  exit 1
}

[[ -f ${GO_TEST_SELECTED_TESTS:-} && -v GO_TEST_EFFECTIVE_SKIP ]] || refuse 'the wrapper supplied no effective selection'
if [[ -v REQUIRED_CASES ]]; then
  read -ra required <<<"$REQUIRED_CASES"
  ((${#required[@]} > 0)) || refuse 'REQUIRED_CASES names no test'
  listed=$(printf '%s\n' "${required[@]}" | LC_ALL=C sort)
else
  [[ -s ${GO_TEST_REQUIRED_TESTS:-} ]] || refuse 'the target declares no required case'
  listed=$(LC_ALL=C sort "$GO_TEST_REQUIRED_TESTS")
fi

pinned_jq="${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}/_main/packages/envoy/scripts/pinned-jq"
[[ -x $pinned_jq/jq ]] || refuse "no jq at $pinned_jq/jq: the check's target holds //packages/envoy/scripts:pinned_jq in its data"
export PATH="$pinned_jq:$PATH"

cases=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel sets TEST_UNDECLARED_OUTPUTS_DIR for a test}/casecap
records=("$cases"/go-*.jsonl)
record=${GO_TEST_CHECK_CASE_RECORD:-}
[[ ${#records[@]} == 1 && -f $record && ${records[0]} == "$record" ]] || refuse "want one case record in $cases, got ${records[*]##*/}"
ran=$(jq -rs '
  if length > 0 and .[-1] == {complete: true} and all(.[:-1][]; (.case | type == "string"))
  then .[:-1][].case else error("incomplete case record") end
' "$record" | LC_ALL=C sort) || refuse 'the wrapper supplied an incomplete case record'
[[ $ran == "$listed" ]] ||
  refuse "the tests that ran are not the required tests (< listed, > ran):"$'\n'"$(diff <(printf '%s\n' "$listed") <(printf '%s\n' "$ran") || true)"
printf 'required-cases-check: %s: each of the %s listed tests ran once\n' "${TEST_TARGET:-this test}" "$(wc -l <<<"$listed")"

exec "$TEST_SRCDIR/_main/packages/envoy/scripts/database-skips-check.sh" "$@"
