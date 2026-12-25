#!/usr/bin/env bash
# tests/run-cshaped-controls.sh: each control patch applied to a copy of analyze/ (the tool in place is
# never changed), cshaped-test.sh run against that copy, which must FAIL on the control's rule.
# Prints one CONTROL line each.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(dirname "$here")
status=0
for c in "ctl-u1-missing-line-skipped.patch absent: part c exits 0, want 1" \
  "ctl-u2-failing-line-taken.patch over: part c exits 0, want 1" \
  "ctl-u3-report-without-the-set.patch no-stored: part c exits 0, want 1"; do
  patch=${c%% *} want=${c#* }
  copy=$(mktemp -d)
  cp -r "$tools/analyze" "$copy"/
  if ! patch -s -p1 -d "$copy" < "$here/controls/$patch"; then
    echo "CONTROL $patch does not apply"
    status=1
    rm -rf "$copy"
    continue
  fi
  out=$(bash "$here/cshaped-test.sh" "$copy" 2>&1)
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
