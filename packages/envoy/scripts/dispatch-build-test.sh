#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "usage: dispatch-build-test.sh [--build <VARIABLE>=<build>]... [--declare <VARIABLE>=<runfile>]... [--base-build <runfile>] [--tool <runfile>]... [--tool-dir <runfile>]... --wrapper <wrapper.sh> (--tagged <tagged-tests> <tag> <package> | --check <check> --test <Test>) <inner> [<argument>...]" >&2
  exit 2
}

builds=()
declared=()
tools=()
tool_dirs=()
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
  --tool-dir)
    (($# >= 2)) && [[ -n "$2" ]] || usage
    tool_dirs+=("$2")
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

if ((${#tool_dirs[@]} > 0)); then
  first=
  for tool in "${tool_dirs[@]}"; do
    path=$TEST_SRCDIR/$tool
    [[ -e "$path" ]] || {
      echo "dispatch-build-test.sh: the tool $tool is no runfile" >&2
      exit 2
    }
    first+="${path%/*}:"
  done
  export PATH="$first$PATH"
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
exec "$wrapper" ${wrapper_args[@]+"${wrapper_args[@]}"} "$inner" ${filter[@]+"${filter[@]}"} "$@"
