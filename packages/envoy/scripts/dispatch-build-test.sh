#!/usr/bin/env bash
# The runner of a two-build scenario's public test (dispatch_build_test, packages/envoy/scripts/defs.bzl):
# it names each earlier build the scenario reads, a Bazel output the target holds, then runs the
# scenario's inner test binary (the go_test compiled with the scenario's build tag,
# go_tagged_inner) through bazel/go/wrapper.sh, the runner of every tagged or checked Go wrapper.
#
#   dispatch-build-test.sh [--declare <VARIABLE>=<runfile>]... [--commit <VARIABLE>=<COMMIT_VARIABLE>]...
#                          [--base-build <runfile>] [--tool <runfile>]... --wrapper <wrapper.sh>
#                          (--tagged <tagged-tests> <tag> <package> | --check <check> --test <Test>)
#                          <inner> [<argument>...]
#
# --declare exports <VARIABLE> naming <runfile>, a path from the runfiles root ($(rlocationpath) of
#   a file or a directory the target holds, or a path in such a directory), as its absolute path,
#   and fails unless it exists: a build the target holds, or a file of this tree's current side.
# --commit fails the test unless the build <VARIABLE> names (a --declare) holds a COMMIT file that
#   reads the full sha the environment variable <COMMIT_VARIABLE> holds: the commit the build was
#   asked to be of, which a CI leg resolves and Bazel builds from (bazel/dispatch_pins.bzl), so a
#   build of any other commit, or an unset <COMMIT_VARIABLE>, stops the rows before they run.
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
# It reads no checkout: every build is a runfile the target holds. The working directory stays the
# runfiles root, from which the $(rootpath) arguments are found; rules_go changes to the inner's
# package directory itself.
set -euo pipefail

usage() {
  echo "usage: dispatch-build-test.sh [--declare <VARIABLE>=<runfile>]... [--commit <VARIABLE>=<COMMIT_VARIABLE>]... [--base-build <runfile>] [--tool <runfile>]... --wrapper <wrapper.sh> (--tagged <tagged-tests> <tag> <package> | --check <check> --test <Test>) <inner> [<argument>...]" >&2
  exit 2
}

declared=()
commits=()
tools=()
base_build=
wrapper=
wrapper_args=()
test=
while (($# > 0)); do
  case "$1" in
  --declare)
    (($# >= 2)) && [[ "$2" =~ ^[A-Z_][A-Z0-9_]*=[^/].*$ ]] || usage
    declared+=("$2")
    shift 2
    ;;
  --commit)
    (($# >= 2)) && [[ "$2" =~ ^[A-Z_][A-Z0-9_]*=[A-Z_][A-Z0-9_]*$ ]] || usage
    commits+=("$2")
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

for pair in ${commits[@]+"${commits[@]}"}; do
  build=${pair%%=*} asked=${pair#*=}
  [[ " ${declared[*]+${declared[*]}} " == *" $build="* ]] || {
    echo "dispatch-build-test.sh: --commit names $build, which no --declare exports" >&2
    exit 2
  }
  want=${!asked:-}
  [[ $want =~ ^[0-9a-f]{40}$ ]] || {
    echo "dispatch-build-test.sh: $asked is \"$want\", not the full sha of the commit $build must be a build of: a CI leg sets it in prepare (.github/scripts/ci-leg.sh); a local run sets it and passes --repo_env=$asked" >&2
    exit 1
  }
  have=$(cat "${!build}/COMMIT" 2>/dev/null) || {
    echo "dispatch-build-test.sh: $build (${!build}) holds no COMMIT" >&2
    exit 1
  }
  [[ $have == "$want" ]] || {
    echo "dispatch-build-test.sh: $build is a build of $have, not of $want, the commit $asked asks for" >&2
    exit 1
  }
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

filter=()
[[ -z "$test" ]] || filter=(-test.run "^$test\$")
exec "$wrapper" ${wrapper_args[@]+"${wrapper_args[@]}"} "$inner" ${filter[@]+"${filter[@]}"} "$@"
