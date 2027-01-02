set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy; M=tests/claude-native-mail.test.ts; mkdir -p /work/tmp/fl
one() { timeout -k 2 400 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline $M > /work/tmp/fl/$1 2>&1; echo "CTL file $1 exit $?"; }
for r in 1 2 3 4 5; do for i in 1 2 3 4 5 6 7 8; do one $r-$i & done; wait; done
grep -ahE '^\(fail\)' /work/tmp/fl/* | sed 's/ \[.*//' | sort | uniq -c | sed 's/^/CTL red /'
python3 -I - <<'P'
import glob,re
seen=set()
for f in sorted(glob.glob("/work/tmp/fl/*")):
    L=open(f,errors="replace").read().splitlines(); at=0
    for i,l in enumerate(L):
        if l.startswith("(pass)"): at=i+1
        if l.startswith("(fail)"):
            k=re.sub(r" \[.*","",l)
            if k not in seen:
                seen.add(k); print("CTL == "+k[:200])
                for x in L[max(at,i-45):i]: print("CTL | "+x[:220])
            at=i+1
P
