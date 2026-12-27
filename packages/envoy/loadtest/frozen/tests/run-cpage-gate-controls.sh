#!/usr/bin/env bash
# tests/run-cpage-gate-controls.sh [test]: one rule of c-page's first-save Jobs, or of its request gate
# over an act's Jobs, broken at a time in a copy of the tools (the tools in place are never changed),
# the rule's test run against that copy, which must FAIL on the row named beside the break. Each test,
# cpage-first-save-test.sh and cpage-share-test.sh, must first pass on the tools as they are; with
# [test], that one's controls alone. Prints one CONTROL line each.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(dirname "$here")
A=inputs/step2-m9/page/analyze_v29.py
status=0 test='' only=${1:-}
suite() { # suite <test>: the test that each control below it must fail
  local out
  test=$1
  [ -z "$only" ] || [ "$only" = "$test" ] || return 0
  if ! out=$(bash "$here/$test" "$tools" 2>&1); then
    echo "CONTROLS NOT RUN: $test fails on the tools as they are, so a failure on a broken copy shows nothing: $(grep -m2 '^FAIL ' <<< "$out" | cut -c1-240 | paste -sd'|')"
    exit 1
  fi
}
control() { # control <name> <row> <file> <sed script>
  local copy out
  [ -z "$only" ] || [ "$only" = "$test" ] || return 0
  copy=$(mktemp -d)
  cp -r "$tools"/{analyze,render,runtime,params-frozen.conf,make-manifest.sh} "$copy"/
  mkdir -p "$copy/inputs/step2-m9"
  for x in "$tools"/inputs/*; do [ "$(basename "$x")" = step2-m9 ] || ln -s "$x" "$copy/inputs/$(basename "$x")"; done
  for x in "$tools"/inputs/step2-m9/*; do [ "$(basename "$x")" = page ] || ln -s "$x" "$copy/inputs/step2-m9/$(basename "$x")"; done
  cp -r "$tools/inputs/step2-m9/page" "$copy/inputs/step2-m9/page"
  sed -i -E "$4" "$copy/$3"
  if cmp -s "$tools/$3" "$copy/$3"; then
    echo "CONTROL $1 changes nothing"
    status=1
  else
    out=$(bash "$here/$test" "$copy" 2>&1)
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
suite cpage-first-save-test.sh
control mean-to-the-20th every-first $A 's/^( +)firsts = \[\(run, pid, ms, sms\).*$/\1pass/'
control none-passes none $A 's/^( +)first_verdict = "no reading \(no timed first save.*$/\1first_verdict = "pass"/'
control short-is-judged short $A 's/elif len\(ordered\) < 100:/elif False:/'
control early-end-forgives early-fixed $A 's/"fail" if sum\(fv\) > 1500 else //'
control early-end-at-1500 early-fixed $A 's/sum\(fv\) > 1500/sum(fv) >= 1500/'
control twenty-others-asked all-first $A 's/elif fmean is None:/elif not complete:/'
control bound-at-20 every-first $A 's/first_verdict = "pass" if fmean <= 15/first_verdict = "pass" if fmean <= 20/'
control other-verdicts-kept alone $A 's/^( +)del verdicts\[key\]/\1pass/'
control mean-decides-elsewhere recorded $A 's/^        if first_only\[label\]:$/        if True:/; s/if first_only\[label\] else \{"requests"/if True else {"requests"/'
control main-runs-pooled pool $A 's/return label if first_only\[label\] else label\[0\], page, act/return label[0], page, act/'
control own-main-unread today-alone $A 's/pool = pool_main\[pool_key\(label, page, act\)\]/pool = pool_main[(label[0], page, act)]/'
control set-aside-counted set-asides $A 's/return not first_only\[label\] and not requests_only\[label\]/return not requests_only[label]/'
control logs-merged two-logs $A 's/if first_only\[label\] and len\(jobs\) > 1:/if False:/'
control no-reading-matches no-reading analyze/controls.sh 's/x\.startswith\("no reading"\)/False/'
control production-idle rendered render/cpage.sh 's/^\[ "\$judges" != first-save \] \|\| pool_idle=.*$/:/'
control idle-not-passed printed inputs/step2-m9/page/cpagefz.sh 's/export DISPATCH_TEST_POOL_IDLE=\$POOL_IDLE/:/'
control production-taken refused inputs/step2-m9/page/cpagefz.sh 's/^  first-save\) .*$/  first-save) ;;/'

suite cpage-share-test.sh
control share-per-label cluster $A 's/hs, label_share = head_share\(act_heads, ac\)/hs, label_share = head_share(hp, hc)/'
control share-of-one-label spread $A 's/hs, label_share = head_share\(act_heads, ac\)/hs, label_share = head_share(hp, hc)/'
control own-share-unsaid printed $A "s/, this label's head .* \(usual/ (usual/"
control control-runs-pooled control $A 's/if re\.match\(r"\[ci\]_ctl", label\) else/if False else/'
control trace-runs-left-out joins $A 's/^        if side != "main":$/        if side != "main" or requests_only[label]:/'
control chain-of-any-Job chain $A 's/ in warm if at_job == job\]:/ in warm]:/'
control dropped-by-one-label dropped $A 's/ and not any\(c\.get\(k, 0\) for c in ac\):/ and all(v == 0 for v in hv):/'
control times-decide alone $A 's/^( +)del verdicts\[key\]/\1pass/'
control trace-set-aside set-asides $A 's/return not first_only\[label\] and not requests_only\[label\]/return not first_only[label]/'
control trace-decides-all rendered render/cpage.sh 's/^  trc\[12\] \| tri\[12\]\) judges=requests ;;$/  trc[12] | tri[12]) ;;/'
control trace-parts-gone manifest make-manifest.sh 's/^for line in trc1 trc2 tri1 tri2; do/for line in trc1 trc2; do/'
control sample-short-judged short $A 's/^SAMPLE_RUNS = 400$/SAMPLE_RUNS = 399/'
control sample-forgives-the-share share $A 's/^( +)else "fail" if beyond else "waits for forced runs"\)$/\1else "waits for forced runs")/'
control forced-run-passes forced $A 's/else "waits for forced runs"\)$/else "pass")/'
control common-route-sampled one-in-ten $A 's/ and hs <= 10 \+ 1e-9:/:/'
control control-sampled control $A 's/^( +)sampling = not first_only\[label\] and .*$/\1sampling = not first_only[label]/'
control notice-counted notice $A 's/ \+ \(\(r\.get\("notices"\) or 0\) if k == OWN else 0\)//'
control sample-Jobs-decide-all requests-alone render/cpage.sh 's/^    judges=requests plan=trm$/    plan=trm/'
control sample-of-another-act pooled inputs/step2-m9/page/fz-M9-trm.pre 's/^(pair\|c_t_reject_tr\|AwaitedSave\/today\/)[^|]*/\1Accept a suggestion/'
control sample-Job-missing size make-manifest.sh 's/^for n in \$\(seq "\$sample_jobs"\); do/for n in 1; do/'
control window-not-passed window inputs/step2-m9/page/cpagefz.sh 's/ DISPATCH_E2E_REQUEST_WINDOW_MS="\$REQUEST_WINDOW_MS"//'
exit $status
