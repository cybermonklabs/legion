#!/usr/bin/env bash
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd -P)
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/go-caches.XXXXXXXX")
scratch=$(cd -- "$scratch" && pwd -P)
trap 'rm -rf -- "$scratch"' EXIT
mkdir "$scratch/bin" "$scratch/host build" "$scratch/host modules"

expect() {
  local label=$1 got=$2 want=$3
  if [[ $got = "$want" ]]; then
    printf 'PASS %s\n' "$label"
  else
    printf 'FAIL %s: got %q, want %q\n' "$label" "$got" "$want" >&2
    failed=1
  fi
}

failed=0
for mode in caller pod mixed; do
  unset GOCACHE GOMODCACHE
  want_build='' want_modules=''
  if [[ $mode != pod ]]; then
    want_build="$scratch/host build"
    export GOCACHE="$want_build"
  fi
  if [[ $mode = caller ]]; then
    want_modules="$scratch/host modules"
    export GOMODCACHE="$want_modules"
  fi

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
done
exit "$failed"
