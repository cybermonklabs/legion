#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "usage: dispatch-build-test.sh [--declare <VARIABLE>=<runfile>]... [--base-build <runfile>] [--tool <runfile>]... --wrapper <wrapper.sh> (--tagged <tagged-tests> <tag> <package> | --check <check> --test <Test>) <inner> [<argument>...]" >&2
  echo "   or: dispatch-build-test.sh --guard <shard_count> --tagged <tagged-tests> <tag> <package> -- [<argument>...]" >&2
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
guard=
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
  --guard)
    (($# >= 2)) && [[ "$2" =~ ^[1-9][0-9]*$ ]] || usage
    guard=$2
    shift 2
    ;;
  --)
    shift
    break
    ;;
  --*) usage ;;
  *) break ;;
  esac
done
if [[ -z "$guard" ]]; then
  (($# >= 1)) && [[ -n "$wrapper" ]] || usage
  inner=$1
  shift
fi
: "${TEST_TMPDIR:?dispatch-build-test.sh runs as a Bazel test, which sets TEST_TMPDIR}"
: "${TEST_SRCDIR:?dispatch-build-test.sh runs as a Bazel test, which sets TEST_SRCDIR}"

for pair in ${declared[@]+"${declared[@]}"}; do
  variable=${pair%%=*}
  case "$variable" in
  DISPATCH_RELEASE_ONE_BASE_BUILD | DISPATCH_RELEASE_ONE_LISTENER_BUILD)
    [[ ! -v "$variable" ]] || continue
    ;;
  esac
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
own_count=${LEGION_GO_TARGET_ARG_COUNT:-0}
if [[ -n "$guard" ]]; then own_count=$#; fi
((own_count <= $#)) || usage
own_args=("${@:1:own_count}")
caller_args=("${@:own_count+1}")

dedicated=${DISPATCH_TWOBUILD_DEDICATED_TESTS:-}
total=${guard:-${TEST_TOTAL_SHARDS:-0}}
index=${TEST_SHARD_INDEX:-}
[[ -z "$guard" ]] || index=0
checked=$guard
[[ -z "$dedicated" || $total == 0 ]] || checked=1
[[ -z "$tag" || -n "$test" || $total == 0 || $total == 1 ]] || checked=1
if [[ -z "$guard" ]]; then
  for arg in "${own_args[@]}"; do
    case $arg in -test.run|--test.run|-test.run=*|--test.run=*) checked=; break ;; esac
  done
fi
if [[ -n "$checked" ]]; then
  group_pattern='^Test[A-Za-z0-9_]+([,+]Test[A-Za-z0-9_]+)*$'
  [[ -z "$test" && -n "$tag" && (-z "$dedicated" || $dedicated =~ $group_pattern) &&
    $total =~ ^[1-9][0-9]*$ && $index =~ ^(0|[1-9][0-9]*)$ ]] || usage
  skip_pattern='^\^[(](Test[A-Za-z0-9_]+([|]Test[A-Za-z0-9_]+)*)[)][$]$'
  skipped=
  arguments=()
  set -- "${own_args[@]}"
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
  own_args=("${arguments[@]}")
  IFS=, read -r -a groups <<< "$dedicated"
  count=${#groups[@]}
  ((total > count && index < total)) || usage
  declare -A taken=()
  for name in ${skipped//|/ }; do
    taken[$name]=skip
  done
  for name in ${dedicated//[,+]/ }; do
    [[ ! -v taken[$name] ]] || usage
    taken[$name]=group
  done
  [[ -n "$guard" ]] || : > "${TEST_SHARD_STATUS_FILE:?Bazel requires a shard status file}"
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
  if [[ -n "$guard" ]]; then
    tag_tests=$("$tagged_tests" --tag "$tag" "$package") || {
      echo "dispatch-build-test.sh: tagged-tests could not name the tests of $package tagged $tag" >&2
      exit 1
    }
    tag_tests=${tag_tests#^(}
    tag_tests=${tag_tests%)\$}
    declare -A known=()
    for name in ${tag_tests//|/ }; do
      known[$name]=1
    done
    unknown=()
    for name in ${dedicated//[,+]/ }; do
      [[ -v known[$name] ]] || unknown+=("$name")
    done
    if ((${#unknown[@]} > 0)); then
      echo "dispatch-build-test.sh: DISPATCH_TWOBUILD_DEDICATED_TESTS names ${unknown[*]}, which no test of $package tagged $tag declares, so the shard of that group would fail: follow the rename, or take the name out of its group" >&2
      exit 1
    fi
    echo "dispatch-build-test.sh: each test of $package tagged $tag that does not begin with t.Parallel is in a group or the skip, each grouped name is one of its tests, and $total shards leave $((total - count)) to the pool"
    exit 0
  fi
  if ((index < count)); then
    names=${groups[index]//+/|}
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
    export TEST_TOTAL_SHARDS=$((total - count)) TEST_SHARD_INDEX=$((index - count))
    names=${dedicated//[,+]/|}${dedicated:+${skipped:+|}}$skipped
    [[ -z "$names" ]] || filter=(-test.skip "^($names)\$")
  fi
fi
if ((${TEST_TOTAL_SHARDS:-0} > 1)) && [[ -v DISPATCH_RELEASE_ONE_BASE_BUILD ]]; then
  lists=${TEST_UNDECLARED_OUTPUTS_DIR:-$TEST_TMPDIR}
  mkdir -p "$lists"
  export GO_TEST_SHARD_TESTS=$lists/shard-tests.txt GO_TEST_DECLARED_TESTS=$lists/declared-tests.txt
  GO_TEST_WRAP=0 env -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX "$inner" -test.list '^(Test|Fuzz|Example)' > "$GO_TEST_DECLARED_TESTS" || {
    echo "dispatch-build-test.sh: $inner -test.list failed, so its tests could not be named and none ran" >&2
    exit 1
  }
  GO_TEST_WRAP=0 "$inner" -test.list '^(Test|Fuzz|Example)' > "$GO_TEST_SHARD_TESTS" || {
    echo "dispatch-build-test.sh: $inner -test.list failed as shard $TEST_SHARD_INDEX of $TEST_TOTAL_SHARDS, so its tests could not be named and none ran" >&2
    exit 1
  }
fi
LEGION_GO_TARGET_ARG_COUNT=$((${#filter[@]} + ${#own_args[@]})) \
  exec "$wrapper" ${wrapper_args[@]+"${wrapper_args[@]}"} "$inner" ${filter[@]+"${filter[@]}"} ${own_args[@]+"${own_args[@]}"} ${caller_args[@]+"${caller_args[@]}"}
