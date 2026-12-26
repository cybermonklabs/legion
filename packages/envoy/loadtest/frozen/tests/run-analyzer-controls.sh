#!/usr/bin/env bash
# tests/run-analyzer-controls.sh: each control patch applied to a copy of analyze/controls.sh (the tool
# in place is never changed), controls-test.sh run against that copy, which must FAIL on the control's
# rule. Prints one CONTROL line each.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(dirname "$here")
status=0
for c in "ctl-a1-go-assertion-unchecked.patch assertion: ckept-2 at another assertion" \
  "ctl-a2-playwright-assertion-unchecked.patch assertion: notice-off at another error" \
  "ctl-a3-other-tests-ignored.patch other-test: ckept-2" \
  "ctl-a4-go-build-unchecked.patch build: ckept-3" \
  "ctl-a5-cpage-build-unchecked.patch build: control 3 in k3c" \
  "ctl-a6-query-always-matches.patch no-failure: control 7" \
  "ctl-a7-not-ended-counted.patch not-ended: exit 1"; do
  patch=${c%% *} want=${c#* }
  copy=$(mktemp -d)
  mkdir "$copy/analyze"
  cp "$tools/analyze/controls.sh" "$copy/analyze/"
  cp -r "$tools/params-frozen.conf" "$tools/inputs" "$copy/"
  if ! patch -s -p1 -d "$copy" < "$here/controls/$patch"; then
    echo "CONTROL $patch does not apply"
    status=1
    rm -rf "$copy"
    continue
  fi
  out=$(bash "$here/controls-test.sh" "$copy" 2>&1)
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
