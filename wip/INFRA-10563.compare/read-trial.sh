set -euo pipefail
# read-trial.sh <run id> <name>: fetch a trial's test log and count its faults
D=$TMPDIR/impl/runs/$2; mkdir -p "$D"; cd /tmp
gh run download "$1" -R cybermonklabs/legion -D "$D" >/dev/null 2>&1 || true
F=$(find "$D" -name test.log | grep differential | head -1); [ -n "$F" ] || { echo "no test.log"; find "$D" -type f | head; exit 1; }
cp "$F" "$D.log"; rm -r "$D"
python3 -I - "$D.log" <<'PY'
import sys,json,collections
rows=[json.loads(l[3:]) for l in open(sys.argv[1]) if l.startswith('@@ ') and l.rstrip().endswith(']')]
cut=sum(1 for l in open(sys.argv[1]) if l.startswith('@@ ') and not l.rstrip().endswith(']'))
print('rows',len(rows),'cut',cut)
for l in open(sys.argv[1]):
    if l.startswith(('judged','Executed','REPORTED')) or 'timed out' in l or 'TIMEOUT' in l: print(l.rstrip()[:200])
c=collections.Counter((r[0],r[1]) for r in rows)
for k,v in sorted(c.items()): print(v,*k)
for state in ('NEW','FOUND'):
    seen=collections.Counter()
    for r in rows:
        if r[0]!=state: continue
        seen[r[1]]+=1
        if seen[r[1]]<=14: print(state,r[1],'|',r[2],'|',json.dumps(r[3],ensure_ascii=True)[:420],'|',json.dumps({k:v for k,v in r[4].items() if v},ensure_ascii=True)[:360])
PY
