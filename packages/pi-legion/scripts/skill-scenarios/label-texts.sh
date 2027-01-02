#!/usr/bin/env bash
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
label=$(cd "$here/../../../.." && pwd)
daemon="$label/packages/daemon"

usage() {
  echo "usage: label-texts.sh build [--compile] | world|launch|plan-check <request> <answer> | key <checkout> | daemon <request> <ready> <status> <record>" >&2
  exit 2
}

tests=(
  "workflow rig_world_test.go TestRigWorld"
  "daemon rig_launch_test.go TestRigLaunch"
  "api rig_plan_test.go TestRigPlanCheck"
  "daemon rig_daemon_live_test.go TestRigDaemonLive"
)

require_tests() {
  local entry pkg file name missing=0
  for entry in "${tests[@]}"; do
    read -r pkg file name <<<"$entry"
    if [ ! -f "$daemon/internal/$pkg/$file" ]; then
      echo "label-texts: this label lacks packages/daemon/internal/$pkg/$file, which holds $name" >&2
      missing=1
    fi
  done
  [ "$missing" -eq 0 ] || exit 2
}

check_built_tests() {
  local entry pkg name binary listed
  local -a test_env
  test_binary_env RIG_TEXTS_REQUEST RIG_TEXTS_ANSWER
  for entry in "${tests[@]}"; do
    read -r pkg _ name <<<"$entry"
    binary=$(require_binary "$pkg") || return
    listed=$(cd "$daemon/internal/$pkg" && "${test_env[@]}" "$binary" -test.list "^$name\$") || return
    if ! grep -Fxq -- "$name" <<<"$listed"; then
      echo "label-texts: $binary has no $name" >&2
      return 1
    fi
  done
}

require_bin() {
  local given=${RIG_TEXTS_BIN:-} real top
  if [ -z "$given" ]; then
    echo "label-texts: RIG_TEXTS_BIN is unset: name the directory, outside this label's checkout, that the three test binaries are built in" >&2
    exit 2
  fi
  case $given in
    /*) ;;
    *)
      echo "label-texts: RIG_TEXTS_BIN $given is not an absolute path" >&2
      exit 2
      ;;
  esac
  real=$(realpath -m -- "$given")
  top=$(cd "$label" && pwd -P)
  case "$real/" in
    "$top"/*)
      echo "label-texts: RIG_TEXTS_BIN $given is inside the label's checkout $label, where git would list the binaries and jj would snapshot them" >&2
      exit 2
      ;;
  esac
  bin_root=$real
}

tree_key() {
  local commit changes digest file
  if ! commit=$(git -C "$label" rev-parse --verify -q HEAD); then
    echo "label-texts: $label is not a git checkout with a commit" >&2
    exit 1
  fi
  if ! changes=$(git -C "$label" status --porcelain --untracked-files=all); then
    echo "label-texts: git status of $label failed, so its tree has no key" >&2
    exit 1
  fi
  if [ -z "$changes" ]; then
    echo "$commit"
    return
  fi
  if ! digest=$(
    cd "$label" || exit 1
    git diff-index HEAD || exit 1
    git diff-index -z --name-only --diff-filter=d HEAD |
      while IFS= read -r -d '' file; do
        if [ -L "$file" ]; then
          readlink -n -- "$file" | git hash-object --stdin || exit 1
        else
          git hash-object -- "$file" || exit 1
        fi
      done || exit 1
    git ls-files -z --others --exclude-standard | xargs -0 -r sha256sum -- || exit 1
  ) || ! digest=$(printf '%s' "$digest" | sha256sum); then
    echo "label-texts: the digest of $label's changes failed, so its tree has no key" >&2
    exit 1
  fi
  echo "$commit-${digest:0:12}"
}

label_key() {
  if [ "${RIG_TEXTS_REQUIRE_PREBUILT:-}" = 1 ] && [ -n "${RIG_TEXTS_TREE_KEY:-}" ] &&
    [ -n "${RIG_TEXTS_PREBUILT_CHECKOUT:-}" ] &&
    [ "$(cd "$label" && pwd -P)" = "$(cd "$RIG_TEXTS_PREBUILT_CHECKOUT" && pwd -P)" ]; then
    echo "$RIG_TEXTS_TREE_KEY"
    return
  fi
  tree_key
}

use_prebuilt() {
  [ -n "${RIG_TEXTS_PREBUILT_CHECKOUT:-}" ] &&
    [ -n "${RIG_TEXTS_PREBUILT_DIR:-}" ] &&
    [ -n "${RIG_TEXTS_PREBUILT_KEY:-}" ] &&
    [ "$key" = "$RIG_TEXTS_PREBUILT_KEY" ] &&
    [ "$(cd "$label" && pwd -P)" = "$(cd "$RIG_TEXTS_PREBUILT_CHECKOUT" && pwd -P)" ]
}

require_binary() {
  local binary="$out/$1.test"
  if use_prebuilt; then binary="$RIG_TEXTS_PREBUILT_DIR/$1.test"; fi
  if [ ! -x "$binary" ]; then
    echo "label-texts: there is no $binary for this label's tree: run label-texts.sh build first" >&2
    exit 1
  fi
  echo "$binary"
}

require_pass() {
  local name=$1 binary=$2
  if ! grep -qE "^--- PASS: $name \("; then
    echo "label-texts: $binary printed no '--- PASS: $name' line, so it ran no $name" >&2
    exit 1
  fi
}

test_binary_env() {
  local name
  test_env=(env)
  for name in $(compgen -e); do
    case $name in
      TEST_TIMEOUT | TEST_SRCDIR | TEST_WORKSPACE | TEST_TARGET | TESTBRIDGE_*) test_env+=(-u "$name") ;;
    esac
  done
  for name; do test_env+=(-u "$name"); done
  # The Bun action supplies these to this launcher, not to the label's Go programs.
  test_env+=(-u LEGION_GO_RIG_CASE_CAP_TARGET -u LEGION_GO_RIG_CASE_CAPS
    -u LEGION_GO_RIG_CASE_CAP_CHECK -u LEGION_GO_RIG_ADAPTER -u LEGION_GO_RIG_TESTSELECT)
  test_env+=(GO_TEST_WRAP=0)
}

run_go_case() {
  local binary=$1 pattern=$2
  if [[ -z ${LEGION_GO_RIG_CASE_CAP_TARGET:-} ]]; then
    "${test_env[@]}" "$binary" -test.run "$pattern" -test.v
    return
  fi
  # The enclosing Bun action owns XML. The Go wrapper reads its own declared runfiles;
  # the test process still sees the label checkout, not the enclosing Bazel action.
  env -u XML_OUTPUT_FILE "${test_env[@]}" \
    LEGION_GO_CASE_RUNFILES="$rig_runfiles" \
    LEGION_CASE_CAP_TARGET="$LEGION_GO_RIG_CASE_CAP_TARGET" \
    LEGION_CASE_CAPS="${LEGION_GO_RIG_CASE_CAPS:?missing Go caps declaration}" \
    LEGION_CASE_CAP_CHECK="${LEGION_GO_RIG_CASE_CAP_CHECK:?missing Go checker declaration}" \
    LEGION_GO_TESTSELECT="${LEGION_GO_RIG_TESTSELECT:?missing Go selector declaration}" \
    LEGION_GO_TARGET_ARG_COUNT=2 \
    "$rig_runfiles/_main/bazel/go/wrapper.sh" --native "${LEGION_GO_RIG_ADAPTER:?missing Go adapter}" \
    "$binary" -test.run "$pattern"
}

# run_test <package> <test> [<request> <answer>] runs one built binary in its package's directory,
# as go test runs a test binary (test_binary_env), and exits 1 unless the test ran and passed.
run_test() {
  local pkg=$1 name=$2 request=${3:-} answer=${4:-}
  local binary output status=0
  local rig_runfiles=${TEST_SRCDIR:-}
  local -a test_env
  binary=$(require_binary "$pkg")
  if [ -n "$request" ]; then
    rm -f -- "$answer"
    test_binary_env
    output=$(cd "$daemon/internal/$pkg" &&
      export RIG_TEXTS_REQUEST=$request RIG_TEXTS_ANSWER=$answer &&
      run_go_case "$binary" "^$name\$" 2>&1) || status=$?
  else
    test_binary_env RIG_TEXTS_REQUEST RIG_TEXTS_ANSWER
    output=$(cd "$daemon/internal/$pkg" && run_go_case "$binary" "^$name\$" 2>&1) || status=$?
  fi
  printf '%s\n' "$output" >&2
  output=${output//$'\026'/}
  if [ "$status" -ne 0 ]; then
    echo "label-texts: $name failed: $binary exited $status" >&2
    exit 1
  fi
  require_pass "$name" "$binary" <<<"$output"
  if [ -n "$answer" ] && [ ! -s "$answer" ]; then
    echo "label-texts: $name passed and wrote no answer file $answer" >&2
    exit 1
  fi
  grep -E "^--- PASS: $name \(" <<<"$output"
}

run_daemon() {
  local request=$1 ready=$2 status_file=$3 record=$4
  local binary entry name server log stream tee_pid pid status=0
  binary=$(require_binary daemon)
  for entry in "RIG_TEXTS_NATS_URL NATS" "RIG_TEXTS_POSTGRES_URL Postgres"; do
    read -r name server <<<"$entry"
    if [ -z "${!name:-}" ]; then
      echo "label-texts: $name is unset: the daemon verb takes the run's $server URL there, and the request names none" >&2
      exit 2
    fi
  done
  rm -f -- "$ready" "$status_file" "$record"
  log=$(mktemp "$(dirname -- "$status_file")/.daemon-output.XXXXXXXX")
  trap 'rm -f -- "$log"' EXIT
  exec {stream}> >(trap '' TERM INT; exec tee "$log" >&2)
  tee_pid=$!
  local -a test_env
  test_binary_env
  (exec {stream}>&-
    cd "$daemon/internal/daemon" &&
    exec "${test_env[@]}" RIG_TEXTS_REQUEST=$request RIG_TEXTS_READY=$ready RIG_TEXTS_STATUS=$status_file \
      RIG_TEXTS_RECORD=$record LEGION_TEST_PG_DSN=$RIG_TEXTS_POSTGRES_URL "$binary" -test.run '^TestRigDaemonLive$' -test.v) >&"$stream" 2>&1 &
  pid=$!
  exec {stream}>&-
  trap 'kill -TERM "$pid" 2>/dev/null || true' TERM INT
  while kill -0 "$pid" 2>/dev/null; do
    wait "$pid" || true
  done
  wait "$pid" || status=$?
  trap - TERM INT
  wait "$tee_pid" || true
  if [ "$status" -ne 0 ]; then
    echo "label-texts: TestRigDaemonLive failed: $binary exited $status" >&2
    exit 1
  fi
  require_pass TestRigDaemonLive "$binary" <"$log"
  local kind file
  for kind in ready status record; do
    case $kind in
      ready) file=$ready ;;
      status) file=$status_file ;;
      record) file=$record ;;
    esac
    if [ ! -s "$file" ]; then
      echo "label-texts: TestRigDaemonLive passed and wrote no $kind file $file" >&2
      exit 1
    fi
  done
  grep -E "^--- PASS: TestRigDaemonLive \(" "$log" || status=$?
  rm -f -- "$log"
  trap - EXIT
  return "$status"
}

compile() {
  local bin=$1
  cd "$daemon" || return 1
  go test -c $("$label/packages/envoy/scripts/nats-server-stamp.sh") -tags e2e,testhooks -count=1 -p 4 -o "$bin/" ./internal/workflow ./internal/daemon ./internal/api
}

build() {
  local key
  key=$(label_key) || exit 1
  local only_compile=$1
  if [ "$only_compile" = no ] && [ -z "${LEGION_TEST_PG_DSN:-}" ]; then
    echo "label-texts: LEGION_TEST_PG_DSN is empty, so the label's default tests would skip their database subtests and still print PASS" >&2
    exit 2
  fi
  mkdir -p "$bin_root"
  out="$bin_root/$key"
  if [ "${RIG_TEXTS_REQUIRE_PREBUILT:-}" = 1 ]; then
    [ -n "${RIG_TEXTS_PREBUILT_CHECKOUT:-}" ] || {
      echo "label-texts: RIG_TEXTS_PREBUILT_CHECKOUT is missing" >&2
      exit 1
    }
    if [ "$(cd "$label" && pwd -P)" = "$(cd "$RIG_TEXTS_PREBUILT_CHECKOUT" && pwd -P)" ]; then
      [ "$key" = "${RIG_TEXTS_PREBUILT_KEY:-}" ] || {
        echo "label-texts: current tree differs from RIG_TEXTS_PREBUILT_KEY" >&2
        exit 1
      }
      [ -n "${RIG_TEXTS_PREBUILT_DIR:-}" ] || {
        echo "label-texts: RIG_TEXTS_PREBUILT_DIR is missing for the current tree" >&2
        exit 1
      }
    fi
  fi
  if use_prebuilt; then
    local pkg
    for pkg in workflow daemon api; do require_binary "$pkg" >/dev/null; done
  elif [ ! -f "$out/built" ]; then
    local bin
    bin=$(mktemp -d "$bin_root/build.XXXXXX")
    if ! (compile "$bin"); then
      rm -rf -- "$bin"
      echo "label-texts: go test -c of the three packages failed in $daemon" >&2
      exit 1
    fi
    touch "$bin/built"
    mv -T -- "$bin" "$out" 2>/dev/null || rm -rf -- "$bin"
  fi
  check_built_tests
  [ "$only_compile" = no ] || return 0
  local entry pkg name
  for entry in "${tests[@]}"; do
    read -r pkg _ name <<<"$entry"
    [ "$name" = TestRigDaemonLive ] || run_test "$pkg" "$name"
  done
}

require_request() {
  if [ ! -f "$1" ]; then
    echo "label-texts: no request file $1" >&2
    exit 2
  fi
}

existing_parent() {
  if [ ! -d "$(dirname -- "$1")" ]; then
    echo "label-texts: no directory for the $2 file $1" >&2
    exit 2
  fi
}

[ "$#" -ge 1 ] || usage
verb=$1
shift
case $verb in
  build)
    case "$#:${1:-}" in
      0:) only_compile=no ;;
      1:--compile) only_compile=yes ;;
      *) usage ;;
    esac
    require_tests
    require_bin
    build "$only_compile"
    ;;
  world | launch | plan-check)
    [ "$#" -eq 2 ] || usage
    require_tests
    require_bin
    require_request "$1"
    existing_parent "$2" answer
    request=$(realpath -- "$1")
    answer=$(realpath -m -- "$2")
    key=$(label_key) || exit 1
    out="$bin_root/$key"
    case $verb in
      world) run_test workflow TestRigWorld "$request" "$answer" ;;
      launch) run_test daemon TestRigLaunch "$request" "$answer" ;;
      plan-check) run_test api TestRigPlanCheck "$request" "$answer" ;;
    esac
    ;;
  key)
    [ "$#" -eq 1 ] || usage
    if [ ! -d "$1" ]; then
      echo "label-texts: no checkout $1" >&2
      exit 2
    fi
    label=$(cd -- "$1" && pwd)
    tree_key
    ;;
  daemon)
    [ "$#" -eq 4 ] || usage
    require_tests
    require_bin
    require_request "$1"
    existing_parent "$2" ready
    existing_parent "$3" status
    existing_parent "$4" record
    key=$(label_key) || exit 1
    out="$bin_root/$key"
    run_daemon "$(realpath -- "$1")" "$(realpath -m -- "$2")" "$(realpath -m -- "$3")" "$(realpath -m -- "$4")"
    ;;
  *) usage ;;
esac
