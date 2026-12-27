#!/usr/bin/env bash
# A mutation's failure proves nothing when the unchanged fixture also fails.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(dirname "$here")
out=$(bash "$here/smoke-test.sh" "$tools" 2>&1)
rc=$?
if [ "$rc" != 0 ] || ! grep -q '^PASS smoke-test:' <<< "$out" || grep -q '^FAIL ' <<< "$out"; then
  echo "CONTROL none: smoke-test.sh fails on the tools as they are, so no control was run"
  printf '%s\n' "$out"
  exit 1
fi
echo "CONTROL none PASS as it must"
status=0
for c in "ctl-s1-every-cshaped-part.patch selection: 3 c-shaped parts of the record, want 1" \
  "ctl-s2-one-climits-part.patch selection: not every distinct c-limits render line kept once" \
  "ctl-s3-name-without-not-a-reading.patch names: the smoke Job is named infra-7290-t-smoke-cshaped-calibration-c-" \
  "ctl-s4-every-job-not-a-reading.patch names: the full Job carries a not-a-reading label|full: climits-lv.json is not its rendered Job with the run's name and labels" \
  "ctl-s5-deadline-not-read.patch full: with CSHAPED_DEADLINE=21600 the deadlines are [43200,43200]" \
  "ctl-s6-new-run-no-deadline-name.patch full: new-run.sh took params that name no CSHAPED_DEADLINE" \
  "ctl-s7-deadline-default.patch full: the renderer took params that name no CSHAPED_DEADLINE" \
  "ctl-s8-machine-rule-lost.patch full: climits-lh.json is not its rendered Job with the run's name and labels"; do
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
  lines=$(tr '|' '\n' <<< "$want" | sed 's/^/FAIL /')
  first=$(grep -m "$(wc -l <<< "$lines")" '^FAIL ' <<< "$out")
  if [ "$rc" != 0 ] && [ "$first" = "$lines" ]; then
    echo "CONTROL $patch FAIL as it must: $(cut -c1-240 <<< "$first" | paste -sd'|')"
  else
    echo "CONTROL $patch DID NOT FAIL first on '$want' (exit $rc): $(head -3 <<< "$out" | cut -c1-240 | paste -sd'|')"
    status=1
  fi
  rm -rf "$copy" "$(sed -n 's/^work dir //p' <<< "$out")"
done
exit $status
