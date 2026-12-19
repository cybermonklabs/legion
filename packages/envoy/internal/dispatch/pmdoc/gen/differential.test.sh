#!/usr/bin/env bash
# packages/envoy/internal/dispatch/pmdoc/gen/differential.test.sh
#
# differential.sh's refusals of the no-base fact and of base facts it cannot build from, run as a
# run outside CI runs the script: before it reads the corpus or builds a revision it refuses
# CI_COMPARISON_KIND of another value and the fact beside --base, given even empty, each by name
# and with exit 2, and a run with neither still needs --base. It refuses --base-facts beside
# --base, --head or the fact, a state file that names no base (unset) or a state it does not know,
# and facts of a base that hold no archive or no module tree, so facts that read nothing never
# pass as an empty base. A failing Git stand-in shows a valid invocation reaches Git and the
# refused invocations do not.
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
chmod +x "$work/bin/git"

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

# facts <name> <state>: a git_facts repository's state file under $work, as bazel/git_facts.bzl
# writes it; echoes its path.
facts() {
  mkdir -p "$work/$1"
  printf '%s\n' "$2" > "$work/$1/state"
  printf '%s' "$work/$1/state"
}
unset_facts=$(facts unset unset)
refuses - "differential.sh: the base facts name no base: LEGION_BASE_SHA is not set; the targets job writes the base to base.txt and the leg exports it to Bazel (bazel/git_facts.bzl); outside CI, run bazel test with --repo_env=LEGION_BASE_SHA=<commit>" --base-facts "$unset_facts"
odd_facts=$(facts odd maybe)
refuses - "differential.sh: $odd_facts holds the state 'maybe', and a base's state is base, none or unset" --base-facts "$odd_facts"
empty_facts=$(facts empty base)
refuses - "differential.sh: the base facts' state is base, and $work/empty/archive.tar holds no packages/envoy/go.mod" --base-facts "$empty_facts"
mkdir -p "$work/other-module/packages/other"
printf 'module other\n' > "$work/other-module/packages/other/go.mod"
other_facts=$(facts other base)
tar -c -f "$work/other/archive.tar" -C "$work/other-module" ./packages/other/go.mod
refuses - "differential.sh: the base facts' state is base, and $work/other/archive.tar holds no packages/envoy/go.mod" --base-facts "$other_facts"
no_modules=$(facts no-modules base)
mkdir -p "$work/envoy-module/packages/envoy"
printf 'module github.com/sjawhar/envoy\n' > "$work/envoy-module/packages/envoy/go.mod"
tar -c -f "$work/no-modules/archive.tar" -C "$work/envoy-module" ./packages/envoy/go.mod
refuses - "differential.sh: the base facts hold no module tree at $work/no-modules/archive_modules" --base-facts "$no_modules"
refuses - "differential.sh: --base-facts names the base, and the head is the working tree: it takes no --base, --head or CI_COMPARISON_KIND" --base-facts "$no_modules" --base "$base"
refuses none "differential.sh: --base-facts names the base, and the head is the working tree: it takes no --base, --head or CI_COMPARISON_KIND" --base-facts "$no_modules"
refuses - "differential.sh: --base-facts names $work/missing/state, which is no readable state file" --base-facts "$work/missing/state"

if [ "$failures" != 0 ]; then
  echo "differential.test: $failures case(s) failed" >&2
  exit 1
fi
echo "differential.test: every case passed"
