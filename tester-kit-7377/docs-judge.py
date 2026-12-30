"""judge.py <reads.json> <base.jsonl> <other.jsonl> <name>: whole answers of two builds, and beside them what the present said at that moment"""
import json,sys,collections
reads=json.load(open(sys.argv[1])); L=lambda p:[json.loads(l) for l in open(p)]; b,h=L(sys.argv[2]),L(sys.argv[3]); assert len(b)==len(h)==2*len(reads)>0,(len(b),len(h),len(reads))
bad=[(x,y) for x,y in zip(b,h) if x['answer']!=y['answer']]
asks=copies=ok=0; now=collections.Counter(); first={}
for i,r in enumerate(reads):
    y=h[2*i]; assert y['id']==r['ID'] and y['at']==r['At'] and y['blocks']
    ok+=y['answer'].startswith('200 '); asks+='"asks":[{' in y['answer']; copies+='"copied_from"' in y['answer']
    if y['answer']==r['Now']: now['the same']+=1; continue
    try:
        p,n=json.loads(y['answer'].split(' ',1)[1]),json.loads(r['Now'].split(' ',1)[1]); k=','.join(sorted(k for k in set(p)|set(n) if p.get(k)!=n.get(k)))
    except Exception: k='status'
    now[k]+=1; first.setdefault(k,(r['Step'],r['What'],r['ID'][:8]))
print(f"JUDGED {sys.argv[4]}: {len(b)} pairs, {len(bad)} differ | with blocks: {ok} of {len(reads)} are 200, {asks} show an ask, {copies} name a source | against the present of that moment: {dict(now)} {first}")
seen=set()
for x,y in bad:
    k=(x['id'],x['answer'][:3],y['answer'][:3])
    if k in seen or len(seen)>=3: continue
    seen.add(k); a,c=x['answer'],y['answer']; i=next((i for i in range(min(len(a),len(c))) if a[i]!=c[i]),0); print(f"DIFFER {sys.argv[4]} step {x['step']} {x['id'][:8]} blocks {x['blocks']}\n  base  …{a[max(0,i-160):i+160]!r}\n  other …{c[max(0,i-160):i+160]!r}")
