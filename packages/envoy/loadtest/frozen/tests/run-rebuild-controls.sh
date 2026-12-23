#!/usr/bin/env bash
# tests/run-rebuild-controls.sh: each control patch applied to a copy of rebuild-on.sh (the tool in
# place is never changed), rebuild-test.sh run against that copy, which must FAIL on the control's
# rule. Prints one CONTROL line each.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(dirname "$here")
status=0
for c in "ctl-r1-no-patch-id-check.patch patch-id: exit 0" \
  "ctl-r2-conflict-ignored.patch conflict: exit " \
  "ctl-r3-everything-on-the-head.patch clean: " \
  "ctl-r4-merge-loses-parents.patch clean: the rebuilt measure's parents are" \
  "ctl-r5-first-step1-line-wins.patch clean: step 1's controls are" \
  "ctl-r6-no-chain-guard.patch far: wrote" \
  "ctl-r7-no-child-check.patch child: wrote" \
  "ctl-r8-stop-at-the-first.patch both: " \
  "ctl-r9-renames-not-named.patch rename: exit 3" \
  "ctl-r10-context-not-named.patch patch-id: exit 3" \
  "ctl-r11-control-files-relative.patch clean: CPAGE_CONTROLS is" \
  "ctl-r12-measure-by-patch-id.patch inside: exit 3" \
  "ctl-r13-outside-paths-allowed.patch outside: exit 0" \
  "ctl-r14-routes-always-same.patch routes: " \
  "ctl-r15-carrier-one-tip.patch clean: REBUILT-REF"; do
  patch=${c%% *} want=${c#* }
  copy=$(mktemp -d)
  cp "$tools/rebuild-on.sh" "$copy"/
  if ! patch -s -p1 -d "$copy" < "$here/controls/$patch"; then
    echo "CONTROL $patch does not apply"
    status=1
    rm -rf "$copy"
    continue
  fi
  out=$(bash "$here/rebuild-test.sh" "$copy" 2>&1)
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
