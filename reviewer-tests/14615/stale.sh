#!/bin/bash
# stale.sh: runs the two-listener order at the join as it is, then with the one-line repair
r=$(cat "$TMPDIR/rev14615r3.path"); p=$r/diff2/head/packages/envoy/cmd/listener
for v in asis fixed; do
python3 - "$p" "$r" $v <<'PY'
import sys,os,json
p,r,v=sys.argv[1:]
d=r+"/proofs2"
m={p+"/"+f:d+"/"+f for f in os.listdir(d) if f.endswith("_test.go")}
if v=="fixed": m[p+"/expiry_notice.go"]=r+"/fix2/expiry_notice.go"
json.dump({"Replace":m},open(f"{r}/diff2/stale-{v}.json","w"))
PY
(cd $r/diff2/head/packages/envoy && GOWORK=off go test -c -p 2 -overlay $r/diff2/stale-$v.json -o $r/diff2/stale-$v.test ./cmd/listener) || exit 1
for i in 1 2 3; do (cd $p && timeout 150 $r/diff2/stale-$v.test -test.run 'TestZZ' -test.v > $r/diff2/stale-$v-$i.log 2>&1); echo "== $v run $i exit $?"; grep -E 'zz_r4|HOLD|SETUP|^ *---|panic' $r/diff2/stale-$v-$i.log | cut -c1-420; done
if [ $v = asis ]; then (cd $p && timeout 250 $r/diff2/stale-$v.test -test.run 'TestReview' -test.v > $r/diff2/review-$v.log 2>&1); echo "== round-two proofs exit $?"; grep -E '^ *---|panic|covers' $r/diff2/review-$v.log | cut -c1-200; fi
done
if [ -f $r/diff2/stale-fixed.test ]; then (cd $p && timeout 250 $r/diff2/stale-fixed.test -test.run 'TestARelayThatStartsBeforeTheAnswerKnowsItsNewHostsWord|TestTheSessionsEntryHoldsTheWord|TestARoleClaimKeepsTheWord|TestATellingToASession' -test.v 2>&1 | grep -E '^ *---|^(ok|PASS|FAIL)|panic' | cut -c1-160); fi
