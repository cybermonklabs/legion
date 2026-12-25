#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "usage: dispatch-build-test.sh [--declare <VARIABLE>=<runfile>]... [--base-build <runfile>] [--tool <runfile>]... --wrapper <wrapper.sh> (--tagged <tagged-tests> <tag> <package> [--skip <Test>]... | --check <check> --test <Test>) <inner> [<argument>...]" >&2
  exit 2
}

declared=()
tools=()
base_build=
wrapper=
wrapper_args=()
test=
skipped=()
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
    shift 4
    ;;
  --check)
    (($# >= 2)) || usage
    wrapper_args+=(--check "$2")
    shift 2
    ;;
  --skip)
    (($# >= 2)) && [[ "$2" =~ ^Test[A-Za-z0-9_]+$ ]] || usage
    skipped+=("$2")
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
[[ -z "$test" || ${#skipped[@]} == 0 ]] || usage
inner=$1
shift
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
skip=
for name in ${skipped[@]+"${skipped[@]}"}; do
  skip+=${skip:+|}$name
done
[[ -z "$skip" ]] || filter=(-test.skip "^($skip)\$")

dedicated=${DISPATCH_TWOBUILD_DEDICATED_TESTS:-}
if [[ -n "$dedicated" && ${TEST_TOTAL_SHARDS:-0} != 0 ]]; then
  [[ -z "$test" && $dedicated =~ ^Test[A-Za-z0-9_]+(,Test[A-Za-z0-9_]+)*$ &&
    $TEST_TOTAL_SHARDS =~ ^[1-9][0-9]*$ && ${TEST_SHARD_INDEX:-} =~ ^(0|[1-9][0-9]*)$ ]] || usage
  IFS=, read -r -a cases <<< "$dedicated"
  count=${#cases[@]}
  ((TEST_TOTAL_SHARDS > count && TEST_SHARD_INDEX < TEST_TOTAL_SHARDS)) || usage
  declare -A seen=()
  for name in "${cases[@]}"; do
    [[ ! -v seen[$name] ]] || usage
    seen[$name]=1
  done
  for name in ${skipped[@]+"${skipped[@]}"}; do
    [[ ! -v seen[$name] ]] || usage
  done
  : > "${TEST_SHARD_STATUS_FILE:?Bazel requires a shard status file}"
  if ((TEST_SHARD_INDEX < count)); then
    name=${cases[TEST_SHARD_INDEX]}
    unset TEST_TOTAL_SHARDS TEST_SHARD_INDEX TEST_SHARD_STATUS_FILE
    listed=$(GO_TEST_WRAP=0 "$inner" -test.list "^$name\$")
    if [[ $'\n'$listed$'\n' != *$'\n'$name$'\n'* ]]; then
      echo "dispatch-build-test.sh: the inner declares no dedicated test named $name" >&2
      exit 1
    fi
    filter=(-test.run "^$name\$")
  else
    export TEST_TOTAL_SHARDS=$((TEST_TOTAL_SHARDS - count)) TEST_SHARD_INDEX=$((TEST_SHARD_INDEX - count))
    filter=(-test.skip "^(${dedicated//,/|}${skip:+|$skip})\$")
  fi
fi
if ((${TEST_TOTAL_SHARDS:-0} > 1)); then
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
exec "$wrapper" ${wrapper_args[@]+"${wrapper_args[@]}"} "$inner" ${filter[@]+"${filter[@]}"} "$@"
