#!/usr/bin/env bash
# tests/run-cpage-controls.sh: each control patch applied to a copy of analyze/ and inputs/ (the tools
# in place are never changed), cpage-test.sh run against that copy, which must FAIL on the control's
# rule. Prints one CONTROL line each.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(dirname "$here")
status=0
for c in "ctl-p1-inventory-after-build.patch first: the calls are not bun install, the inventory, then PostgreSQL and the first build" \
  "ctl-p2-failed-inventory-goes-on.patch stops: after a failing inventory the Job ran on" \
  "ctl-p3-no-pass-line-read.patch refused: the refused Job's act was read" \
  "ctl-p4-pass-line-not-read.patch read: the PASS log's act has no passing verdicts"; do
  patch=${c%% *} want=${c#* }
  copy=$(mktemp -d)
  cp -r "$tools/analyze" "$tools/inputs" "$copy"/
  if ! patch -s -p1 -d "$copy" < "$here/controls/$patch"; then
    echo "CONTROL $patch does not apply"
    status=1
    rm -rf "$copy"
    continue
  fi
  out=$(bash "$here/cpage-test.sh" "$copy" 2>&1)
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
