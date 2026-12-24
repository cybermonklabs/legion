#!/usr/bin/env bash
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd -P)
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/go-caches.XXXXXXXX")
scratch=$(cd -- "$scratch" && pwd -P)
trap 'rm -rf -- "$scratch"' EXIT
mkdir "$scratch/bin" "$scratch/home" "$scratch/host build" "$scratch/host modules" "$scratch/retained"
# Tool discovery needs paths, not the tools themselves: the tests stop before a build starts.
for tool in bun bunx python3; do ln -s "$(type -P true)" "$scratch/bin/$tool"; done
export PATH="$scratch/bin:$PATH"

expect() {
  local label=$1 got=$2 want=$3
  if [[ $got = "$want" ]]; then
    printf 'PASS %s\n' "$label"
  else
    printf 'FAIL %s: got %q, want %q\n' "$label" "$got" "$want" >&2
    failed=1
  fi
}

# Observe the exported values at the first mkdir after live-stop enters its private HOME.
cat >"$scratch/observe-setup" <<'BASH'
mkdir() {
  if [[ -n ${LEGION_E2E_RUN:-} && $HOME = "$LEGION_E2E_RUN/home" ]]; then
    exec bash -c 'printf "%s\n" "$LEGION_E2E_RUN" "$GOCACHE" "$GOMODCACHE" "$BUN_INSTALL_CACHE_DIR"'
  fi
  command mkdir "$@"
}
BASH

failed=0
for mode in caller pod mixed; do
  unset GOCACHE GOMODCACHE LIVE_STOP_BUILD_CACHE LEGION_E2E_RUN
  want_build='' want_modules=''
  if [[ $mode != pod ]]; then
    want_build="$scratch/host build"
    export GOCACHE="$want_build"
  fi
  if [[ $mode = caller ]]; then
    want_modules="$scratch/host modules"
    export GOMODCACHE="$want_modules"
  fi
  if [[ $mode != pod ]]; then export LIVE_STOP_BUILD_CACHE="$scratch/retained"; fi

  driver=$(
    # shellcheck source-path=SCRIPTDIR source=dispatch-driver.sh
    . "$root/scripts/e2e/lib/dispatch-driver.sh"
    out="$scratch/driver-$mode" pg_bin="$scratch/bin"
    dispatch_driver_isolate_work
    bash -c 'printf "%s\n" "$GOCACHE" "$GOMODCACHE"'
  )
  mapfile -t fields <<<"$driver"
  expect "dispatch-driver $mode GOCACHE" "${fields[0]}" "${want_build:-$scratch/driver-$mode/work/go-build}"
  expect "dispatch-driver $mode GOMODCACHE" "${fields[1]}" "${want_modules:-$scratch/driver-$mode/work/go-mod}"

  live_stop=$(BASH_ENV="$scratch/observe-setup" HOME="$scratch/home" TMPDIR="$scratch" bash "$root/scripts/e2e/dispatch-live-stop.sh")
  mapfile -t fields <<<"$live_stop"
  [[ ${fields[0]} == "$scratch/legion-e2e-live-stop."* ]] || { printf 'live-stop did not reach cache setup: %s\n' "$live_stop" >&2; exit 1; }
  fallback=${LIVE_STOP_BUILD_CACHE:-${fields[0]}/cache}
  expect "dispatch-live-stop $mode GOCACHE" "${fields[1]}" "${want_build:-$fallback/go-build}"
  expect "dispatch-live-stop $mode GOMODCACHE" "${fields[2]}" "${want_modules:-$fallback/go-mod}"
  expect "dispatch-live-stop $mode Bun cache" "${fields[3]}" "$fallback/bun"
done
exit "$failed"
