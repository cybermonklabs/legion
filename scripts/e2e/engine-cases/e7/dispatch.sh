# shellcheck shell=bash disable=SC2034

e7_cutover_case() {
  local tier=${2:-dispatch} stem=blocker-cutover
  case $tier in
    dispatch) ;;
    launch) stem+=-launch ;;
    *) return 2 ;;
  esac
  case $1 in
    ''|premature|intermediate) printf '%s%s\n' "$stem" "${1:+-$1}" ;;
    *) return 2 ;;
  esac
}

e7_driver_key() {
  local sum
  sum=$(printf '%s\0' "$@" | sha256sum) || return
  printf '%s\n' "${sum%% *}"
}

e7_build_driver() {
  local driver=$1 cached
  if [ -n "$e7_cached_driver" ] && [ -x "$e7_cached_driver" ]; then
    cp -- "$e7_cached_driver" "$driver" || return
    note "reused E7 test driver $e7_cached_driver"
    return
  fi
  GOFLAGS="${GOFLAGS:-} -overlay=$e7_test_overlay -p=2" build_daemon_driver "$driver" || return
  note "built E7 test driver from $root/packages/daemon with its fixture overlay"
  if [ -n "$e7_cached_driver" ]; then
    cached=$(mktemp "${TMPDIR%/}/e7-driver.XXXXXXXX") || return
    cp -- "$driver" "$cached" && chmod 0700 "$cached" && mv -fT -- "$cached" "$e7_cached_driver"
  fi
}

e7_dispatch_prepare() {
  local harness=$1 name=$2 source_root head actual changes tmp fixture_dir fixture_hash
  source_root=${ENGINE_CASE_SOURCE:-$harness}
  head=${ENGINE_CASE_HEAD:-}
  unknown() { printf 'UNKNOWN: %s\n' "$*"; exit 3; }
  [[ $head =~ ^[0-9a-f]{40}$ ]] || unknown "dispatch/$name needs ENGINE_CASE_HEAD with the exact integrated commit"
  [[ -d $source_root/packages/daemon ]] || unknown 'the source does not contain the daemon checkout'
  source_root=$(cd "$source_root" && pwd -P)
  actual=$(git -C "$source_root" rev-parse HEAD) || unknown 'could not read source commit'
  [[ $actual == "$head" ]] || unknown "source is $actual, not the requested build $head"
  changes=$(git -C "$source_root" status --porcelain) || unknown 'could not read source worktree state'
  [[ -z $changes ]] || unknown 'the source worktree must match the requested build'
  [[ -n ${TMPDIR:-} && $TMPDIR = /* && -d $TMPDIR ]] || unknown 'set TMPDIR to the private test directory'
  tmp=$(mktemp -d "${TMPDIR%/}/e7-overlay.XXXXXXXX") || unknown 'could not create test overlay'
  fixture_dir=$harness/scripts/e2e/engine-cases/e7
  cp -- "$fixture_dir/dispatch_test.go.txt" "$fixture_dir/cutover_test.go.txt" "$tmp/" ||
    unknown 'could not snapshot the test fixtures'
  jq -n --arg dir "$source_root/packages/daemon/internal/daemon" --arg fixture "$tmp" \
    '{Replace:{($dir+"/e7_acceptance_driver_test.go"):($fixture+"/dispatch_test.go.txt"),
               ($dir+"/e7_cutover_driver_test.go"):($fixture+"/cutover_test.go.txt")}}' >"$tmp/overlay.json"
  fixture_hash=$(cd "$tmp" && sha256sum dispatch_test.go.txt cutover_test.go.txt) ||
    unknown 'could not read the fixture snapshot digest'
  e7_cached_driver=''
  if [ "${ENGINE_CASE_CACHE_DRIVER:-}" = 1 ]; then
    local toolchain key
    toolchain=$(go -C "$source_root" env GOVERSION GOOS GOARCH CGO_ENABLED GOFLAGS) || unknown 'could not read the Go build settings'
    key=$(e7_driver_key "$source_root" "$head" "$fixture_hash" "$toolchain" "${LEGION_E2E_RACE:-}") ||
      unknown 'could not identify the private E7 driver'
    e7_cached_driver=${TMPDIR%/}/e7-driver-$key.test
  fi
  printf 'E7 Dispatch driver: %s; test source: %s\n' "$head" "$fixture_hash"
  export ENGINE_CASE_HEAD="$head" GOMAXPROCS=2
  e7_test_overlay=$tmp/overlay.json
  root=$source_root
}
