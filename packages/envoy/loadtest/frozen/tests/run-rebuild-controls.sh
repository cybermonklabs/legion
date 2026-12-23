#!/usr/bin/env bash
# tests/run-rebuild-controls.sh [pattern]: each control patch (those whose name holds the extended
# regular expression pattern, if given) applied to a copy of rebuild-on.sh, resolve-build-list.py,
# skip-append.py and buildfile.py (the tools in place are never changed), rebuild-test.sh run against
# that copy, which must FAIL on the control's rule. Prints one CONTROL line each.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(dirname "$here")
status=0
for c in "ctl-r1-context-accepts-any.patch added-line: exit 0" \
  "ctl-r2-conflict-ignored.patch conflict: exit " \
  "ctl-r3-everything-on-the-head.patch clean: " \
  "ctl-r4-merge-loses-parents.patch clean: the rebuilt measure's parents are" \
  "ctl-r5-first-step1-line-wins.patch clean: step 1's controls are" \
  "ctl-r6-no-chain-guard.patch far: wrote" \
  "ctl-r7-no-child-check.patch child: wrote" \
  "ctl-r8-stop-at-the-first.patch both: " \
  "ctl-r9-map-not-applied.patch renumber: exit 3" \
  "ctl-r10-renumber-only-pure-renames.patch renumber: exit 3" \
  "ctl-r11-control-files-relative.patch clean: CPAGE_CONTROLS is" \
  "ctl-r12-measure-by-patch-id.patch inside: exit 3" \
  "ctl-r13-outside-paths-allowed.patch outside: exit 0" \
  "ctl-r14-routes-always-same.patch routes: " \
  "ctl-r15-carrier-one-tip.patch clean: REBUILT-REF" \
  "ctl-r16-no-list-resolution.patch deps: exit 3" \
  "ctl-r17-resolution-outside-lists.patch build-other: exit 0" \
  "ctl-r18-no-notice-file.patch deps: no match=resolved REBUILT line, RESOLVED block or NOTICE block" \
  "ctl-r19-no-expect-check.patch no-expect: exit 0" \
  "ctl-r20-resolution-drops-the-head-line.patch deps: the rebuilt kd's BUILD.bazel lines 9-11" \
  "ctl-r21-args-resolved.patch args: exit 0" \
  "ctl-r22-expression-lists-resolved.patch glob: exit 0" \
  "ctl-r23-element-unchecked.patch element: exit 0" \
  "ctl-r24-skip-keeps-both-lines.patch skip: the rebuilt ks's api/BUILD.bazel lines 5-6" \
  "ctl-r25-skip-second-value-allowed.patch skip-two: exit 0" \
  "ctl-r26-skip-control-unchecked.patch skip-other: exit 0" \
  "ctl-r27-skip-rule-not-applied.patch skip: exit 3"; do
  patch=${c%% *} want=${c#* }
  [[ $patch =~ ${1:-.} ]] || continue
  copy=$(mktemp -d)
  cp "$tools/rebuild-on.sh" "$tools/resolve-build-list.py" "$tools/skip-append.py" "$tools/buildfile.py" "$copy"/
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
