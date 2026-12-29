#!/bin/bash
# side.sh <name> <commit> <base|head>: extract, overlay, build
set -e
r=$(cat "$TMPDIR/rev14615r3.path"); side=$1; c=$2; kind=$3; t=$r/diff2/$side
rm -rf "$t"; mkdir -p "$t"
git -C "$LEGION_WORKSPACE" archive "$c" go.work go.work.sum packages/envoy packages/contracts | tar -x -C "$t"
python3 - "$t" "$r/diff2" "$side" "$kind" <<'PY'
import sys,os,json
t,d,side,kind=sys.argv[1:]
p=t+"/packages/envoy/cmd/listener/"
m={p+f:"" for f in os.listdir(p) if f.endswith("_test.go")}
m[p+"zz_diff_test.go"]=d+"/zz_diff_test.go"
m[p+"zz_real_test.go"]=d+"/zz_real_test.go"
m[p+"zz_recorded_test.go"]=d+"/zz_recorded_"+kind+"_test.go"
json.dump({"Replace":m},open(d+"/"+side+".json","w"))
PY
cd "$t/packages/envoy"; GOWORK=off go test -c -p 2 -overlay "$r/diff2/$side.json" -o "$r/diff2/$side.test" ./cmd/listener; echo "$c" > "$r/diff2/$side.commit"; echo "$side built at $c"
