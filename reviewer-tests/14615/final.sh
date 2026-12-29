#!/bin/bash
# final.sh: the join's tree with every listener and session file of 2a0db63f that differs, plus my forced orders
r=$(cat "$TMPDIR/rev14615r3.path"); e=$r/diff2/head/packages/envoy; p=$e/cmd/listener
python3 - "$e" "$r" <<'PY'
import sys,os,json
e,r=sys.argv[1:]; p=e+"/cmd/listener"
m={p+"/"+f:r+"/proofs2/"+f for f in os.listdir(r+"/proofs2") if f.endswith("_test.go")}
for f in ("api.go","expiry_notice.go","expiry_notice_test.go","event_store_route_test.go"): m[p+"/"+f]=r+"/final/"+f
m[e+"/internal/session/known_expiry.go"]=r+"/final/known_expiry.go"
json.dump({"Replace":m},open(r+"/diff2/final.json","w"))
PY
(cd $e && GOWORK=off go test -c -p 2 -overlay $r/diff2/final.json -o $r/diff2/final.test ./cmd/listener) || exit 1
for i in 1 2 3; do (cd $p && timeout 280 $r/diff2/final.test -test.run 'TestZZ' -test.v > $r/diff2/final-$i.log 2>&1); echo "== forced orders, run $i exit $?"; grep -E '^ *--- |panic|zz_r5.*(answer after|again)' $r/diff2/final-$i.log | cut -c1-260; done
(cd $p && timeout 280 $r/diff2/final.test -test.run 'TestReview' -test.v > $r/diff2/final-review.log 2>&1); echo "== round-two proofs exit $?"; grep -E '^--- |panic' $r/diff2/final-review.log | cut -c1-200
(cd $p && timeout 280 $r/diff2/final.test -test.run 'TestAListenerWhoseCopy|TestATelling|TestAClientHasTheWhole|TestARelayThatStarts|TestTheSessionsEntry|TestARoleClaimKeepsTheWord' -test.v > $r/diff2/final-rows.log 2>&1); echo "== the commit's rows exit $?"; grep -E '^--- |panic' $r/diff2/final-rows.log | cut -c1-200
