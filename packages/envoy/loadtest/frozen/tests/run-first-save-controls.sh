#!/usr/bin/env bash
# tests/run-first-save-controls.sh: one rule of the first-save Jobs broken at a time in a copy of the
# tools (the tools in place are never changed), cpage-first-save-test.sh run against that copy, which
# must FAIL on the row named beside the break. The test must first pass on the tools as they are. Prints
# one CONTROL line each.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(dirname "$here")
A=inputs/step2-m9/page/analyze_v29.py
status=0
if ! out=$(bash "$here/cpage-first-save-test.sh" "$tools" 2>&1); then
  echo "CONTROLS NOT RUN: the test fails on the tools as they are, so a failure on a broken copy shows nothing: $(grep -m2 '^FAIL ' <<< "$out" | cut -c1-240 | paste -sd'|')"
  exit 1
fi
control() { # control <name> <row> <file> <sed script>
  local copy out
  copy=$(mktemp -d)
  cp -r "$tools"/{analyze,render,params-frozen.conf,make-manifest.sh} "$copy"/
  mkdir -p "$copy/inputs/step2-m9"
  for x in "$tools"/inputs/*; do [ "$(basename "$x")" = step2-m9 ] || ln -s "$x" "$copy/inputs/$(basename "$x")"; done
  for x in "$tools"/inputs/step2-m9/*; do [ "$(basename "$x")" = page ] || ln -s "$x" "$copy/inputs/step2-m9/$(basename "$x")"; done
  cp -r "$tools/inputs/step2-m9/page" "$copy/inputs/step2-m9/page"
  sed -i -E "$4" "$copy/$3"
  if cmp -s "$tools/$3" "$copy/$3"; then
    echo "CONTROL $1 changes nothing"
    status=1
  else
    out=$(bash "$here/cpage-first-save-test.sh" "$copy" 2>&1)
    if grep -q "^FAIL $2: " <<< "$out"; then
      echo "CONTROL $1 FAIL as it must: $(grep -m1 "^FAIL $2: " <<< "$out" | cut -c1-200)"
    else
      echo "CONTROL $1 DID NOT FAIL on $2: $(head -2 <<< "$out" | cut -c1-200 | paste -sd'|')"
      status=1
    fi
    rm -rf "$(sed -n 's/^work dir //p' <<< "$out")"
  fi
  rm -rf "$copy"
}
control mean-to-the-20th every-first $A 's/^( +)firsts = \[\(run, pid, ms, sms\).*$/\1pass/'
control none-passes none $A 's/^( +)first_verdict = "no reading \(no timed first save.*$/\1first_verdict = "pass"/'
control short-is-judged short $A 's/elif len\(ordered\) < 100:/elif False:/'
control early-end-forgives early-fixed $A 's/"fail" if sum\(fv\) > 1500 else //'
control early-end-at-1500 early-fixed $A 's/sum\(fv\) > 1500/sum(fv) >= 1500/'
control twenty-others-asked all-first $A 's/elif fmean is None:/elif not complete:/'
control bound-at-20 every-first $A 's/first_verdict = "pass" if fmean <= 15/first_verdict = "pass" if fmean <= 20/'
control other-verdicts-kept alone $A 's/^( +)del verdicts\[key\]/\1pass/'
control mean-decides-elsewhere recorded $A 's/^        if first_only\[label\]:$/        if True:/'
control main-runs-pooled pool $A 's/return label if first_only\[label\] else label\[0\], page, act/return label[0], page, act/'
control own-main-unread today-alone $A 's/pool = pool_main\[pool_key\(label, page, act\)\]/pool = pool_main[(label[0], page, act)]/'
control set-aside-counted set-asides $A 's/^(counted = .*) and not first_only\[label\]\]$/\1]/; s/== "noisy" and not first_only\[label\]:$/== "noisy":/'
control logs-merged two-logs $A 's/if first_only\[label\] and len\(jobs\) > 1:/if False:/'
control no-reading-matches no-reading analyze/controls.sh 's/x\.startswith\("no reading"\)/False/'
control production-idle rendered render/cpage.sh 's/^\[ "\$judges" = all \] \|\| pool_idle=.*$/:/'
control idle-not-passed printed inputs/step2-m9/page/cpagefz.sh 's/export DISPATCH_TEST_POOL_IDLE=\$POOL_IDLE/:/'
control production-taken refused inputs/step2-m9/page/cpagefz.sh 's/^  first-save\) .*$/  first-save) ;;/'
exit $status
