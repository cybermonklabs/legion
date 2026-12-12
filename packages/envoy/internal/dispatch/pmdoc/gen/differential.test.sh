#!/usr/bin/env bash
# packages/envoy/internal/dispatch/pmdoc/gen/differential.test.sh
#
# differential.sh's refusals of the no-base fact
# (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against), run as a run outside CI runs
# the script: before it reads the corpus or builds a revision it refuses CI_COMPARISON_KIND of
# another value and the fact beside --base, given even empty, each by name and with exit 2, and a
# run with neither still needs --base. A --base the checkout does not hold and an --out of the
# harness's own keep a script that read past its arguments from building or writing anything
# else.
#
# The script asks git for the repository before it reads its arguments, so the harness runs the
# checkout's copy of it (harness_test's checkout = True, gen/BUILD.bazel).
#
# Run from anywhere: bash packages/envoy/internal/dispatch/pmdoc/gen/differential.test.sh
set -euo pipefail

script="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/differential.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
base=no-such-revision-of-this-test
failures=0

# refuses <fact> <refusal> [<argument>...]: runs the script with CI_COMPARISON_KIND=<fact>, or with
# no CI_COMPARISON_KIND where <fact> is -, an --out of its own and the arguments; wants exit 2, no
# stdout, and the one line <refusal> on stderr.
refuses() {
  local fact=$1 refusal=$2 status=0 environment
  shift 2
  if [ "$fact" = - ]; then
    environment=(-u CI_COMPARISON_KIND)
  else
    environment=(CI_COMPARISON_KIND="$fact")
  fi
  env "${environment[@]}" bash "$script" --out "$(mktemp -d "$work/out.XXXXXX")" "$@" \
    >"$work/stdout" 2>"$work/stderr" || status=$?
  if [ "$status" = 2 ] && [ ! -s "$work/stdout" ] && printf '%s\n' "$refusal" | cmp -s - "$work/stderr"; then
    printf 'PASS: %s differential.sh %s\n' "${environment[*]}" "$*"
  else
    printf 'FAIL: %s differential.sh %s: exit %s, stdout "%s", stderr "%s"; want exit 2 and "%s"\n' \
      "${environment[*]}" "$*" "$status" "$(cat "$work/stdout")" "$(cat "$work/stderr")" "$refusal"
    failures=$((failures + 1))
  fi
}

refuses - "differential.sh: --base <rev> is required"
refuses none "differential.sh: --base '$base' names a base, and CI_COMPARISON_KIND=none says this run has none" --base "$base"
refuses none "differential.sh: --base '' names a base, and CI_COMPARISON_KIND=none says this run has none" --base ''
refuses commit "differential.sh: CI_COMPARISON_KIND is 'commit': a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND" --base "$base"
refuses '' "differential.sh: CI_COMPARISON_KIND is '': a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND"
refuses NONE "differential.sh: CI_COMPARISON_KIND is 'NONE': a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND"

if [ "$failures" != 0 ]; then
  echo "differential.test: $failures case(s) failed" >&2
  exit 1
fi
echo "differential.test: every case passed"
