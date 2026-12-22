#!/usr/bin/env bash
# The runner of a two-build scenario's public test (dispatch_build_test, packages/envoy/scripts/defs.bzl):
# it names each earlier build the scenario reads, a Bazel output the target holds or one it prepares
# in a directory of this test's own under $TEST_TMPDIR, then runs the scenario's inner test binary
# (the go_test compiled with the scenario's build tag, go_tagged_inner) through bazel/go/wrapper.sh,
# the runner of every tagged or checked Go wrapper.
#
#   dispatch-build-test.sh [--build <VARIABLE>=<build>]... [--declare <VARIABLE>=<runfile>]... [--base-build <runfile>]
#                          [--tool <runfile>]... --wrapper <wrapper.sh>
#                          (--tagged <tagged-tests> <tag> <package> | --check <check> --test <Test>)
#                          <inner> [<argument>...]
#
# --build prepares <build> (previous or first-rollout, as
#   packages/envoy/scripts/dispatch-build-prepare.sh names them) into $TEST_TMPDIR/dispatch-<build>
#   and exports <VARIABLE> naming that directory: DISPATCH_PREVIOUS_BUILD and
#   DISPATCH_FIRST_ROLLOUT_BUILD are what cmd/dispatch's twobuild tests read.
# --declare exports <VARIABLE> naming <runfile>, a path from the runfiles root ($(rlocationpath) of
#   a file or a directory the target holds, or a path in such a directory), as its absolute path,
#   and fails unless it exists: a build the target holds, or a file of this tree's current side.
# --base-build links the server of <runfile>, a base release the target holds, as
#   $TEST_TMPDIR/tmp/base-dispatch and runs the tests with TMPDIR=$TEST_TMPDIR/tmp, where
#   baseRelease (previous_build_answer_test.go) reads it.
# --tool puts <runfile>, an executable the target holds, first on the inner's PATH under its own
#   name: the Bun the rows run each build's `dispatch` command with.
# --tagged runs the tests of <package>'s files constrained by //go:build <tag> alone, the names
#   <tagged-tests> prints (wrapper.sh --tagged).
# --test runs the one top-level test <Test> (-test.run ^<Test>$), and wrapper.sh runs <check>
#   over the inner's output once the inner passed: Bazel passes a target whose test skipped or
#   whose filter matched no test, so the check fails the target unless <Test> passed alone
#   (require-one-go-test-pass.sh).
# <argument>s go to the inner after the filter.
#
# Only a build it prepares reads the checkout: the declared .bazelversion runfile links to the
# checkout, whose git history the build script reads. Refuse a missing or copied runfile instead of
# using the runfiles tree as a repository. Such a target is no-sandbox and external. The working
# directory stays the runfiles root, from which the $(rootpath) arguments are found; rules_go
# changes to the inner's package directory itself.
set -euo pipefail

usage() {
  echo "usage: dispatch-build-test.sh [--build <VARIABLE>=<build>]... [--declare <VARIABLE>=<runfile>]... [--base-build <runfile>] [--tool <runfile>]... --wrapper <wrapper.sh> (--tagged <tagged-tests> <tag> <package> | --check <check> --test <Test>) <inner> [<argument>...]" >&2
  exit 2
}

builds=()
declared=()
tools=()
base_build=
wrapper=
wrapper_args=()
test=
while (($# > 0)); do
  case "$1" in
  --build)
    (($# >= 2)) && [[ "$2" =~ ^[A-Z_][A-Z0-9_]*=(previous|first-rollout)$ ]] || usage
    builds+=("$2")
    shift 2
    ;;
  --declare)
    (($# >= 2)) && [[ "$2" =~ ^[A-Z_][A-Z0-9_]*=[^/].*$ ]] || usage
    declared+=("$2")
    shift 2
    ;;
  --base-build)
    (($# >= 2)) && [[ -n "$2" ]] || usage
    base_build=$2
    shift 2
    ;;
  --tool)
    (($# >= 2)) && [[ -n "$2" ]] || usage
    tools+=("$2")
    shift 2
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
: "${TEST_SRCDIR:?dispatch-build-test.sh runs as a Bazel test, which sets TEST_SRCDIR}"

for pair in ${declared[@]+"${declared[@]}"}; do
  path=$TEST_SRCDIR/${pair#*=}
  [[ -e "$path" ]] || {
    echo "dispatch-build-test.sh: ${pair%%=*} names ${pair#*=}, which the runfiles do not hold" >&2
    exit 2
  }
  export "${pair%%=*}=$path"
done

if ((${#tools[@]} > 0)); then
  mkdir -p "$TEST_TMPDIR/bin"
  for tool in "${tools[@]}"; do
    [[ -x "$TEST_SRCDIR/$tool" ]] || {
      echo "dispatch-build-test.sh: the tool $tool is no executable runfile" >&2
      exit 2
    }
    ln -sfn "$TEST_SRCDIR/$tool" "$TEST_TMPDIR/bin/$(basename "$tool")"
  done
  export PATH="$TEST_TMPDIR/bin:$PATH"
fi

if [[ -n "$base_build" ]]; then
  [[ -x "$TEST_SRCDIR/$base_build/envoy-dispatch" ]] || {
    echo "dispatch-build-test.sh: the base build $base_build holds no executable envoy-dispatch" >&2
    exit 2
  }
  mkdir -p "$TEST_TMPDIR/tmp"
  ln -sfn "$TEST_SRCDIR/$base_build/envoy-dispatch" "$TEST_TMPDIR/tmp/base-dispatch"
  export TMPDIR="$TEST_TMPDIR/tmp"
fi

if ((${#builds[@]} > 0)); then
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
fi

filter=()
[[ -z "$test" ]] || filter=(-test.run "^$test\$")

# The previous-build clock row measures the candidate's real time to the next tick.
# Give it one Bazel shard and keep the ordinary Go partition across the other shards.
clock_test=${DISPATCH_TWOBUILD_CLOCK_TEST:-}
if [[ -n "$clock_test" && ${TEST_TOTAL_SHARDS:-0} != 0 ]]; then
  [[ -z "$test" && $clock_test =~ ^Test[A-Za-z0-9_]+$ &&
    $TEST_TOTAL_SHARDS =~ ^[1-9][0-9]*$ && ${TEST_SHARD_INDEX:-} =~ ^(0|[1-9][0-9]*)$ ]] || usage
  ((TEST_TOTAL_SHARDS > 1 && TEST_SHARD_INDEX < TEST_TOTAL_SHARDS)) || usage
  : > "${TEST_SHARD_STATUS_FILE:?Bazel requires a shard status file}"
  if ((TEST_SHARD_INDEX == 0)); then
    unset TEST_TOTAL_SHARDS TEST_SHARD_INDEX TEST_SHARD_STATUS_FILE
    listed=$(GO_TEST_WRAP=0 "$inner" -test.list "^$clock_test\$")
    if [[ $'\n'$listed$'\n' != *$'\n'$clock_test$'\n'* ]]; then
      echo "dispatch-build-test.sh: the inner declares no clock test named $clock_test" >&2
      exit 1
    fi
    filter=(-test.run "^$clock_test\$")
  else
    export TEST_TOTAL_SHARDS=$((TEST_TOTAL_SHARDS - 1)) TEST_SHARD_INDEX=$((TEST_SHARD_INDEX - 1))
    filter=(-test.skip "^$clock_test\$")
  fi
fi
exec "$wrapper" ${wrapper_args[@]+"${wrapper_args[@]}"} "$inner" ${filter[@]+"${filter[@]}"} "$@"
