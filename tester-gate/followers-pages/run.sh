set -u
cd "$(git rev-parse --show-toplevel)"; mkdir -p /work/out/pp; tar -xzf "$RT_INPUTS/pp.tgz" -C /work/tmp
grep -m1 'model name' /proc/cpuinfo; go -C packages/envoy version
one() { local n=$1 p=$2
  [ -n "$p" ] && { git apply /work/tmp/$p.patch || { echo "PP $n patch-refused"; return; }; }
  mkdir -p /work/out/pp/$n; TEST_UNDECLARED_OUTPUTS_DIR=/work/out/pp/$n GOMAXPROCS=16 go -C packages/envoy test -tags catchupload -count=1 -p 1 -parallel 1 -timeout 25m -v -run '^TestCatchupLoadFollows$' ./internal/catchup/loadrun -args -catchupload.contexts=1000 -catchupload.seconds=60 > /work/out/pp/$n/test.log 2>&1; echo "PP $n exit=$?"
  grep -aE '^ *--- |follows_test.go:[0-9]+:|build failed|undefined|cannot use' /work/out/pp/$n/test.log | grep -v 'bytes free' | cut -c1-220 | sed "s/^/PP $n /"
  git checkout -q -- packages/envoy
  python3 - /work/out/pp/$n $n <<'PY'
import json,sys,glob,datetime as D
def ts(s):
    a,_,f=s.rstrip('Z').partition('.'); return D.datetime.fromisoformat(a).timestamp()+float('0.'+(f or '0'))
for f in glob.glob(sys.argv[1]+'/*.json'):
    for w in json.load(open(f)):
        by={}
        for r in w['reads']: by.setdefault(r['pages'],[]).append((1000*(ts((r.get('answered') or r['Answered']))-ts((r.get('started') or r['Started']))),len(r['followers']),r.get('error','')))
        for p,v in sorted(by.items()):
            x=sorted(q[0] for q in v); n=len(x)
            print('PPNUM',sys.argv[2],w['contexts'],'pages',p,'reads',n,'followers',sorted({q[1] for q in v})[-1],'errors',sum(1 for q in v if q[2]),'p50 %.0f p90 %.0f p99 %.0f max %.0f'%(x[n//2],x[int(n*.9)],x[int(n*.99)],x[-1]))
PY
}
one today-1 ""; one p1-1 p1; one p12-1 p12; one today-2 ""; one p1-2 p1; one p12-2 p12
echo PP-DONE
