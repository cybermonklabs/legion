#!/usr/bin/env bash
# tests/run-smoke-controls.sh: each control patch applied to a copy of the frozen tools (the tools in
# place are never changed), smoke-test.sh run against that copy, which must FAIL on the control's
# rule. Prints one CONTROL line each.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(dirname "$here")
status=0
for c in "ctl-s1-every-cshaped-part.patch selection: kept" \
  "ctl-s2-one-climits-part.patch selection: kept" \
  "ctl-s3-name-without-not-a-reading.patch names: the smoke Job is named" \
  "ctl-s4-every-job-not-a-reading.patch full: " \
  "ctl-s5-deadline-not-read.patch full: with CSHAPED_DEADLINE=21600 the deadlines are [43200,43200]" \
  "ctl-s6-new-run-no-deadline-name.patch full: new-run.sh took params that name no CSHAPED_DEADLINE" \
  "ctl-s7-deadline-default.patch full: the renderer took params that name no CSHAPED_DEADLINE"; do
  patch=${c%% *} want=${c#* }
  copy=$(mktemp -d)
  cp -r "$tools"/{lib.sh,make-manifest.sh,make-smoke.sh,new-run.sh,poller.sh,submitter.sh,params-m9-dryrun.conf,render,runtime,analyze,stub,inputs} "$copy"/
  if ! patch -s -p1 -d "$copy" < "$here/controls/$patch"; then
    echo "CONTROL $patch does not apply"
    status=1
    rm -rf "$copy"
    continue
  fi
  out=$(bash "$here/smoke-test.sh" "$copy" 2>&1)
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
