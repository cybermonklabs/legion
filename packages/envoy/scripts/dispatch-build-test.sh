#!/usr/bin/env bash
# The runner of a two-build scenario's public test (dispatch_build_test, packages/envoy/scripts/defs.bzl):
# it prepares the earlier builds the scenario reads, each in a directory of this test's own under
# $TEST_TMPDIR, then runs the scenario's inner test binary (the go_test compiled with the
# scenario's build tag, go_tagged_inner) through bazel/go/wrapper.sh, the runner of every tagged
# or checked Go wrapper.
#
#   dispatch-build-test.sh [--build <VARIABLE>=<build>]... [--base] --wrapper <wrapper.sh>
#                          (--tagged <tagged-tests> <tag> <package> | --check <check> --test <Test>)
#                          <inner> [<argument>...]
#
# --build prepares <build> (previous, first-rollout, base, retry-rollback, rank-first, pre-step or
#   same, as packages/envoy/scripts/dispatch-build-prepare.sh names them) into
#   $TEST_TMPDIR/dispatch-<build> and exports <VARIABLE> naming that directory:
#   DISPATCH_PREVIOUS_BUILD, DISPATCH_FIRST_ROLLOUT_BUILD, DISPATCH_RETRY_ROLLBACK_BUILD,
#   DISPATCH_RANK_FIRST_BUILD and DISPATCH_PRE_STEP_BUILD are what cmd/dispatch's twobuild tests
#   read.
# --base prepares the base release into $TEST_TMPDIR/dispatch-base, links its server as
#   $TEST_TMPDIR/tmp/base-dispatch and runs the tests with TMPDIR=$TEST_TMPDIR/tmp, where
#   baseRelease (previous_build_answer_test.go) reads it.
# --tagged runs the tests of <package>'s files constrained by //go:build <tag> alone, the names
#   <tagged-tests> prints (wrapper.sh --tagged).
# --test runs the one top-level test <Test> (-test.run ^<Test>$), and wrapper.sh runs <check>
#   over the inner's output once the inner passed: Bazel passes a target whose test skipped or
#   whose filter matched no test, so the check fails the target unless <Test> passed alone
#   (require-one-go-test-pass.sh).
# <argument>s go to the inner after the filter.
#
# The declared .bazelversion runfile links to the checkout, whose git history the build script
# reads. Refuse a missing or copied runfile instead of using the runfiles tree as a repository.
# The target is no-sandbox and external. The working directory stays the runfiles root, from which
# the $(rootpath) arguments are found; rules_go changes to the inner's package directory itself.
set -euo pipefail

usage() {
  echo "usage: dispatch-build-test.sh [--build <VARIABLE>=<build>]... [--base] --wrapper <wrapper.sh> (--tagged <tagged-tests> <tag> <package> | --check <check> --test <Test>) <inner> [<argument>...]" >&2
  exit 2
}

builds=()
base=
wrapper=
wrapper_args=()
test=
while (($# > 0)); do
  case "$1" in
  --build)
    (($# >= 2)) && [[ "$2" =~ ^[A-Z_][A-Z0-9_]*=(previous|first-rollout|base|retry-rollback|rank-first|pre-step|same)$ ]] || usage
    builds+=("$2")
    shift 2
    ;;
  --base)
    base=1
    shift
    ;;
  --wrapper)
    (($# >= 2)) || usage
    wrapper=$2
    shift 2
    ;;
  --tagged)
    (($# >= 4)) || usage
    wrapper_args+=(--tagged "$2" "$3" "$4")
    shift 4
    ;;
  --check)
    (($# >= 2)) || usage
    wrapper_args+=(--check "$2")
    shift 2
    ;;
  --test)
    (($# >= 2)) || usage
    test=$2
    shift 2
    ;;
  --*) usage ;;
  *) break ;;
  esac
done
(($# >= 1)) && [[ -n "$wrapper" ]] || usage
inner=$1
shift
: "${TEST_TMPDIR:?dispatch-build-test.sh runs as a Bazel test, which sets TEST_TMPDIR}"

pin=$(readlink -e "$TEST_SRCDIR/_main/.bazelversion") || {
  echo "dispatch-build-test.sh: missing .bazelversion runfile" >&2
  exit 2
}
root=$(dirname "$pin")
git_root=$(git -C "$root" rev-parse --show-toplevel) || {
  echo "dispatch-build-test.sh: $root is not a git checkout" >&2
  exit 2
}
[[ "$git_root" == "$root" ]] || {
  echo "dispatch-build-test.sh: $root is not the checkout root ($git_root)" >&2
  exit 2
}
prepare=$root/packages/envoy/scripts/dispatch-build-prepare.sh

# Each build once, however many variables name it.
declare -A prepared=()
prepare_build() {
  if [[ -z "${prepared[$1]:-}" ]]; then
    "$prepare" prepare "$1" "$TEST_TMPDIR/dispatch-$1"
    prepared[$1]=1
  fi
}
for pair in ${builds[@]+"${builds[@]}"}; do
  prepare_build "${pair#*=}"
  export "${pair%%=*}=$TEST_TMPDIR/dispatch-${pair#*=}"
done
if [[ -n "$base" ]]; then
  prepare_build base
  mkdir -p "$TEST_TMPDIR/tmp"
  ln -sfn "$TEST_TMPDIR/dispatch-base/envoy-dispatch" "$TEST_TMPDIR/tmp/base-dispatch"
  export TMPDIR="$TEST_TMPDIR/tmp"
fi

filter=()
[[ -z "$test" ]] || filter=(-test.run "^$test\$")
exec "$wrapper" ${wrapper_args[@]+"${wrapper_args[@]}"} "$inner" ${filter[@]+"${filter[@]}"} "$@"
