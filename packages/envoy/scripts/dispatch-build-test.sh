#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "usage: dispatch-build-test.sh [--declare <VARIABLE>=<runfile>]... [--base-build <runfile>] [--tool <runfile>]... --wrapper <wrapper.sh> (--tagged <tagged-tests> <tag> <package> | --check <check> --test <Test>) <inner> [<argument>...]" >&2
  exit 2
}

declared=()
tools=()
base_build=
wrapper=
wrapper_args=()
tagged_tests=
tag=
package=
test=
while (($# > 0)); do
  case "$1" in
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
    tagged_tests=$2 tag=$3 package=$4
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

filter=()
[[ -z "$test" ]] || filter=(-test.run "^$test\$")

dedicated=${DISPATCH_TWOBUILD_DEDICATED_TESTS:-}
if [[ -n "$dedicated" && ${TEST_TOTAL_SHARDS:-0} != 0 ]]; then
  [[ -z "$test" && -n "$tag" && $dedicated =~ ^Test[A-Za-z0-9_]+([,+]Test[A-Za-z0-9_]+)*$ &&
    $TEST_TOTAL_SHARDS =~ ^[1-9][0-9]*$ && ${TEST_SHARD_INDEX:-} =~ ^(0|[1-9][0-9]*)$ ]] || usage
  skip_pattern='^\^[(](Test[A-Za-z0-9_]+([|]Test[A-Za-z0-9_]+)*)[)][$]$'
  skipped=
  arguments=()
  while (($# > 0)); do
    case "$1" in
      -test.skip | --test.skip)
        (($# >= 2)) && [[ -z "$skipped" && $2 =~ $skip_pattern ]] || usage
        skipped=${BASH_REMATCH[1]}
        shift 2
        ;;
      -test.skip=* | --test.skip=*) usage ;;
      *)
        arguments+=("$1")
        shift
        ;;
    esac
  done
  set -- ${arguments[@]+"${arguments[@]}"}
  IFS=, read -r -a groups <<< "$dedicated"
  count=${#groups[@]}
  ((TEST_TOTAL_SHARDS > count && TEST_SHARD_INDEX < TEST_TOTAL_SHARDS)) || usage
  declare -A taken=()
  for name in ${skipped//|/ }; do
    taken[$name]=skip
  done
  for name in ${dedicated//[,+]/ }; do
    [[ ! -v taken[$name] ]] || usage
    taken[$name]=group
  done
  sequential=$("$tagged_tests" --tag "$tag" --sequential "$package") || {
    echo "dispatch-build-test.sh: tagged-tests could not name the tests of $package tagged $tag that do not begin with t.Parallel, so no test ran" >&2
    exit 1
  }
  ungrouped=()
  for name in $sequential; do
    [[ -v taken[$name] ]] || ungrouped+=("$name")
  done
  if ((${#ungrouped[@]} > 0)); then
    echo "dispatch-build-test.sh: ${ungrouped[*]} of $package tagged $tag do not begin with t.Parallel, and DISPATCH_TWOBUILD_DEDICATED_TESTS puts them in no group, so a pool shard would run them one after another: put each in a group, and no test ran" >&2
    exit 1
  fi
  : > "${TEST_SHARD_STATUS_FILE:?Bazel requires a shard status file}"
  if ((TEST_SHARD_INDEX < count)); then
    names=${groups[TEST_SHARD_INDEX]//+/|}
    unset TEST_TOTAL_SHARDS TEST_SHARD_INDEX TEST_SHARD_STATUS_FILE
    listed=$(GO_TEST_WRAP=0 "$inner" -test.list "^($names)\$")
    for name in ${names//|/ }; do
      if [[ $'\n'$listed$'\n' != *$'\n'$name$'\n'* ]]; then
        echo "dispatch-build-test.sh: the inner declares no dedicated test named $name" >&2
        exit 1
      fi
    done
    filter=(-test.run "^($names)\$")
  else
    export TEST_TOTAL_SHARDS=$((TEST_TOTAL_SHARDS - count)) TEST_SHARD_INDEX=$((TEST_SHARD_INDEX - count))
    names=${dedicated//[,+]/|}
    filter=(-test.skip "^($names${skipped:+|$skipped})\$")
  fi
fi
exec "$wrapper" ${wrapper_args[@]+"${wrapper_args[@]}"} "$inner" ${filter[@]+"${filter[@]}"} "$@"
