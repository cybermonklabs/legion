#!/bin/bash
r=$(cat "$TMPDIR/rev14615r3.path"); p=$r/diff2/head/packages/envoy/cmd/listener
for v in asis fixed; do
python3 - "$p" "$r" $v <<'PY'
import sys,os,json
p,r,v=sys.argv[1:]
d=r+"/proofs2"
m={p+"/"+f:d+"/"+f for f in os.listdir(d) if f.endswith("_test.go")}
m[p+"/expiry_notice.go"]=r+"/fix2/expiry_notice.go"
if v=="fixed": m[p+"/api.go"]=r+"/fix2/api.go"
json.dump({"Replace":m},open(f"{r}/diff2/answer-{v}.json","w"))
PY
(cd $r/diff2/head/packages/envoy && GOWORK=off go test -c -p 2 -overlay $r/diff2/answer-$v.json -o $r/diff2/answer-$v.test ./cmd/listener) || exit 1
for i in 1 2; do (cd $p && timeout 150 $r/diff2/answer-$v.test -test.run 'TestZZAnAnswer' -test.v > $r/diff2/answer-$v-$i.log 2>&1); echo "== $v run $i exit $?"; grep -E 'zz_r5|^ *---|panic' $r/diff2/answer-$v-$i.log | cut -c1-360; done
done
