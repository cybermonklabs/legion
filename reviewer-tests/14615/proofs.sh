#!/bin/bash
# proofs.sh: builds my forced-order tests beside the listener's own at the head side, runs them three times
r=$(cat "$TMPDIR/rev14615r3.path"); t=$r/diff2/head; p=$t/packages/envoy/cmd/listener
python3 - "$p" "$r/proofs2" "$r/diff2/proofs.json" <<'PY'
import sys,os,json
p,d,out=sys.argv[1:]
json.dump({"Replace":{p+"/"+f:d+"/"+f for f in os.listdir(d) if f.endswith("_test.go")}},open(out,"w"))
PY
cd "$t/packages/envoy" && GOWORK=off go test -c -p 2 -overlay "$r/diff2/proofs.json" -o "$r/diff2/proofs.test" ./cmd/listener || exit 1
cd "$p" || exit 1
for i in 1 2 3; do
  timeout 200 "$r/diff2/proofs.test" -test.run 'TestZZ|TestReview' -test.v > "$r/diff2/proofs-$i.log" 2>&1; echo "== run $i exit $?"
  grep -E 'zz_r|^ *---|panic|HOLD|SETUP' "$r/diff2/proofs-$i.log" | cut -c1-300
done
