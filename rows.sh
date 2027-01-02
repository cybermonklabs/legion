set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy
for f in $(python3 -I - <<'P'
import glob,re
s=open("BUILD.bazel").read(); out=[]
for v in ("_CHANNEL_TESTS","_RECORD_TESTS","_WRITER_ORDER_TESTS","_SEPARATE_TESTS","_CHANNEL_START_TESTS"):
    m=re.search(r"^%s = (.*?)^[\])}]+"%v,s,re.S|re.M); 
    if m: out.append((v,re.findall(r'"((?:src|tests)/[^"]+)"',m.group(1))))
d=dict(out); left=set(d.get("_SEPARATE_TESTS",[])+d.get("_CHANNEL_START_TESTS",[]))
ch=sorted({f for p in d["_CHANNEL_TESTS"] for f in glob.glob(p)}-left)
print("\n".join(ch+["--"]+d["_RECORD_TESTS"]+d["_WRITER_ORDER_TESTS"]))
P
); do [ $f = -- ] && { echo "CTL split - exit 0"; continue; }
 a=$(date +%s%N); timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline $f > /work/tmp/o 2>&1; s=$?; b=$(date +%s%N); echo "CTL time claude-envoy $f exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(( (b-a)/1000000 )) ms"; done
