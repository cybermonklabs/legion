set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy; M=tests/claude-native-mail.test.ts; mkdir -p /work/tmp/fl
K='answered for it, stays in both|of the relay that Envoy takes off ends in both|takes off as person, ends in both'
one() { timeout -k 2 600 bun test --timeout=60000 --rerun-each=20 --preload @legion/test-fixtures/row-deadline -t "$K" $M > /work/tmp/fl/$1 2>&1; echo "CTL file $1 exit $?"; }
for r in 1 2 3 4; do for i in 1 2 3 4 5 6 7 8 9 10 11 12; do one $r-$i & done; wait; done
python3 -I - <<'P'
import glob,re,collections
ok=collections.Counter(); bad=collections.Counter()
for f in sorted(glob.glob("/work/tmp/fl/*")):
    L=open(f,errors="replace").read().splitlines(); at=0
    for i,l in enumerate(L):
        m=re.match(r"\((pass|fail)\) (.*?)(?: \[[\d.]+m?s\])?$",l)
        if not m: continue
        name=m.group(2)[:130]
        if m.group(1)=="pass": ok[name]+=1
        else:
            part=L[max(at,i-70):i]
            diff=" ".join(x.strip() for x in part if re.match(r"^[+-] ",x) and "Expected" not in x and "Received" not in x and '"id"' not in x)
            where=" ".join(re.findall(r"claude-native-mail\.test\.ts:(\d+)","\n".join(part))[-1:])
            err=" ".join(x for x in part if x.startswith("error:"))
            bad[(name,where,err[:90]+" "+re.sub(r"\s+"," ",diff)[:330])]+=1
        at=i+1
for n,c in ok.items(): print("CTL ok",c,n)
for (n,w,d),c in bad.most_common(): print("CTL bad",c,n,"| line",w,"|",d)
P
