#!/usr/bin/env bash
# packages/envoy/internal/dispatch/pmdoc/gen/differential.test.sh
#
# differential.sh's refusals of the no-base fact, run as a run outside CI runs
# the script: before it reads the corpus or builds a revision it refuses CI_COMPARISON_KIND of
# another value and the fact beside --base, given even empty, each by name and with exit 2, and a
# run with neither still needs --base. A failing Git stand-in shows a valid invocation reaches Git
# and the refused invocations do not.
#
# It holds the third form, Bazel's (--base-build and --head-test), to the same: it refuses either
# option without the other, either beside --base, --head or the fact, a base build that holds no
# state, a state of unset or one it does not know, a state of base with no built binary, and a head
# that is no built binary, so a build that read nothing never passes as no base. A failing jq
# stand-in shows that a valid third form reads no Git and reaches the corpus, and that the refused
# invocations do not.
#
# Run from anywhere: bash packages/envoy/internal/dispatch/pmdoc/gen/differential.test.sh
set -euo pipefail

script="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/differential.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
base=no-such-revision-of-this-test
failures=0
mkdir -p "$work/bin"
printf '#!/usr/bin/env bash\nexit 97\n' > "$work/bin/git"
printf '#!/usr/bin/env bash\nexit 98\n' > "$work/bin/jq"
chmod +x "$work/bin/git" "$work/bin/jq"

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
  env "${environment[@]}" "PATH=$work/bin:$PATH" bash "$script" --out "$(mktemp -d "$work/out.XXXXXX")" "$@" \
    >"$work/stdout" 2>"$work/stderr" || status=$?
  if [ "$status" = 2 ] && [ ! -s "$work/stdout" ] && printf '%s\n' "$refusal" | cmp -s - "$work/stderr"; then
    printf 'PASS: %s differential.sh %s\n' "${environment[*]}" "$*"
  else
    printf 'FAIL: %s differential.sh %s: exit %s, stdout "%s", stderr "%s"; want exit 2 and "%s"\n' \
      "${environment[*]}" "$*" "$status" "$(cat "$work/stdout")" "$(cat "$work/stderr")" "$refusal"
    failures=$((failures + 1))
  fi
}

status=0
env -u CI_COMPARISON_KIND "PATH=$work/bin:$PATH" bash "$script" --base "$base" \
  --out "$work/control" >"$work/stdout" 2>"$work/stderr" || status=$?
if [ "$status" != 97 ]; then
  echo "FAIL: the planted Git refusal exited $status, want 97" >&2
  exit 1
fi
echo "PASS: a valid argument reaches the planted Git refusal"

refuses - "differential.sh: --base <rev> is required"
refuses none "differential.sh: --base '$base' names a base, and CI_COMPARISON_KIND=none says this run has none" --base "$base"
refuses none "differential.sh: --base '' names a base, and CI_COMPARISON_KIND=none says this run has none" --base ''
refuses commit "differential.sh: CI_COMPARISON_KIND is 'commit': a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND" --base "$base"
refuses '' "differential.sh: CI_COMPARISON_KIND is '': a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND"
refuses NONE "differential.sh: CI_COMPARISON_KIND is 'NONE': a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND"

# build <name> <state> [<binary>]: a base build directory under $work, as differential.bzl's
# pmdoc_differential_base writes it, with <state> in its state file (none for -) and a built
# pmdoc.test where <binary> is given; echoes its path.
build() {
  mkdir -p "$work/$1"
  if [ "$2" != - ]; then printf '%s\n' "$2" > "$work/$1/state"; fi
  if [ -n "${3:-}" ]; then cp "$3" "$work/$1/pmdoc.test"; fi
  printf '%s' "$work/$1"
}
binary=$work/built.test
printf '#!/usr/bin/env bash\nexit 0\n' > "$binary"
chmod +x "$binary"
printf '' > "$work/empty.test"
chmod +x "$work/empty.test"
with_base=$(build with-base base "$binary")
no_base=$(build no-base none)

for built in "$with_base" "$no_base"; do
  status=0
  env -u CI_COMPARISON_KIND "PATH=$work/bin:$PATH" bash "$script" --base-build "$built" --head-test "$binary" \
    --out "$(mktemp -d "$work/out.XXXXXX")" >"$work/stdout" 2>"$work/stderr" || status=$?
  if [ "$status" != 98 ]; then
    echo "FAIL: the third form with $built exited $status, want 98 from the planted jq refusal: $(cat "$work/stderr")" >&2
    exit 1
  fi
  echo "PASS: the third form with $built reads no Git and reaches the planted jq refusal"
done

refuses - "differential.sh: --base-build and --head-test go together: Bazel's build of each side" --base-build "$with_base"
refuses - "differential.sh: --base-build and --head-test go together: Bazel's build of each side" --head-test "$binary"
refuses - "differential.sh: --base-build names the base and --head-test the head, so it takes no --base, --head or CI_COMPARISON_KIND" --base-build "$with_base" --head-test "$binary" --base "$base"
refuses - "differential.sh: --base-build names the base and --head-test the head, so it takes no --base, --head or CI_COMPARISON_KIND" --base-build "$with_base" --head-test "$binary" --head "$base"
refuses none "differential.sh: --base-build names the base and --head-test the head, so it takes no --base, --head or CI_COMPARISON_KIND" --base-build "$no_base" --head-test "$binary"
no_state=$(build no-state -)
refuses - "differential.sh: --base-build names $no_state, which holds no readable state" --base-build "$no_state" --head-test "$binary"
unset_state=$(build unset unset)
refuses - "differential.sh: the change base's state is unset: Bazel's client environment held no LEGION_BASE_SHA and no CI_COMPARISON_KIND=none (bazel/change_base.bzl); CI's legs export one (.github/scripts/ci-leg.sh), and a run outside CI names its base with LEGION_BASE_SHA=<commit> bazel test <target>" --base-build "$unset_state" --head-test "$binary"
odd_state=$(build odd maybe)
refuses - "differential.sh: $odd_state/state holds 'maybe', and a change base's state is base, none or unset" --base-build "$odd_state" --head-test "$binary"
unbuilt=$(build unbuilt base)
refuses - "differential.sh: the change base's state is base, and $unbuilt holds no built pmdoc.test" --base-build "$unbuilt" --head-test "$binary"
empty_base=$(build empty-base base "$work/empty.test")
refuses - "differential.sh: the change base's state is base, and $empty_base holds no built pmdoc.test" --base-build "$empty_base" --head-test "$binary"
refuses - "differential.sh: --head-test names $work/empty.test, which is no built test binary" --base-build "$no_base" --head-test "$work/empty.test"
refuses - "differential.sh: --head-test names $work/missing.test, which is no built test binary" --base-build "$with_base" --head-test "$work/missing.test"

if [ "$failures" != 0 ]; then
  echo "differential.test: $failures case(s) failed" >&2
  exit 1
fi
echo "differential.test: every case passed"
