#!/usr/bin/env bash
# tests/run-collect-controls.sh: each control patch applied to a copy of collect-inputs.sh and
# inputs/ (the tools in place are never changed), collect-test.sh run against that copy, which must
# FAIL on the control's rule. Prints one CONTROL line each.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(dirname "$here")
status=0
for c in "ctl-c1-no-record-check.patch old: exit 0" \
  "ctl-c2-record-checked-after-copy.patch old: a copy or SOURCES changed"; do
  patch=${c%% *} want=${c#* }
  copy=$(mktemp -d)
  cp -rp "$tools/collect-inputs.sh" "$tools/inputs" "$copy"/
  if ! patch -s -p1 -d "$copy" < "$here/controls/$patch"; then
    echo "CONTROL $patch does not apply"
    status=1
    rm -rf "$copy"
    continue
  fi
  out=$(bash "$here/collect-test.sh" "$copy" 2>&1)
  rc=$?
  if [ "$rc" != 0 ] && grep -qF -- "FAIL $want" <<< "$out"; then
    echo "CONTROL $patch FAIL as it must: $(grep -m2 '^FAIL ' <<< "$out" | cut -c1-240 | paste -sd'|')"
  else
    echo "CONTROL $patch DID NOT FAIL on '$want' (exit $rc): $(head -3 <<< "$out" | cut -c1-240 | paste -sd'|')"
    status=1
  fi
  rm -rf "$copy" "$(sed -n 's/^work dir //p' <<< "$out")"
done
exit $status
