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
    cached=$(mktemp "${TMPDIR:-/tmp}/e7-driver.XXXXXXXX") || return
    cp -- "$driver" "$cached" && chmod 0700 "$cached" && mv -fT -- "$cached" "$e7_cached_driver"
  fi
}

e7_dispatch_prepare() {
  local harness=$1 source_root actual changes tmp fixture_dir fixture_hash
  source_root=${ENGINE_CASE_SOURCE:-$harness}
  source_root=$(cd "$source_root" && pwd -P)
  tmp=$(mktemp -d "${TMPDIR:-/tmp}/e7-overlay.XXXXXXXX")
  fixture_dir=$harness/scripts/e2e/engine-cases/e7
  cp -- "$fixture_dir/dispatch_test.go.txt" "$fixture_dir/cutover_test.go.txt" "$tmp/"
  jq -n --arg dir "$source_root/packages/daemon/internal/daemon" --arg fixture "$tmp" \
    '{Replace:{($dir+"/e7_acceptance_driver_test.go"):($fixture+"/dispatch_test.go.txt"),
               ($dir+"/e7_cutover_driver_test.go"):($fixture+"/cutover_test.go.txt")}}' >"$tmp/overlay.json"
  fixture_hash=$(cd "$tmp" && sha256sum dispatch_test.go.txt cutover_test.go.txt)
  e7_cached_driver=''
  if [ "${ENGINE_CASE_CACHE_DRIVER:-}" = 1 ] &&
      actual=$(git -C "$source_root" rev-parse HEAD) &&
      changes=$(git -C "$source_root" status --porcelain=v1) && [ -z "$changes" ]; then
    local toolchain key
    toolchain=$(go -C "$source_root" env GOVERSION GOOS GOARCH CGO_ENABLED GOFLAGS)
    key=$(e7_driver_key "$source_root" "$actual" "$fixture_hash" "$toolchain" "${LEGION_E2E_RACE:-}")
    e7_cached_driver=${TMPDIR:-/tmp}/e7-driver-$key.test
  fi
  printf 'E7 Dispatch driver test source: %s\n' "$fixture_hash"
  export GOMAXPROCS=2
  e7_test_overlay=$tmp/overlay.json
  root=$source_root
}
