"""judge.py lists|answers <reads.json> <base.jsonl> <other.jsonl> <name>: whole answers of two builds, by kind of read"""
import json,sys,collections
what,name=sys.argv[1],sys.argv[5]; reads=json.load(open(sys.argv[2])); L=lambda p:[json.loads(l) for l in open(p)]; b,h=L(sys.argv[3]),L(sys.argv[4]); assert len(b)==len(h)==len(reads)>0,(len(b),len(h),len(reads))
def keys(a):
    if a[:4]!='200 ': return a[:3]
    d=json.loads(a[4:]); d=d if isinstance(d,list) else next((v for v in d.values() if isinstance(v,list)),[])
    return [x.get('key') for x in d if isinstance(x,dict)]
kinds=collections.defaultdict(collections.Counter); bad=[]
for r,x,y in zip(reads,b,h):
    if what=='lists':
        k=kinds[r['Kind']]; q=keys(y['answer']); k['with an issue']+=bool(q) and q!=y['answer'][:3]; k['issues']+=len(q) if isinstance(q,list) else 0; k['not 200']+=y['answer'][:4]!='200 '; k['the present listed others']+=keys(r['Now'])!=q
    else:
        k=kinds[('commands too' if r['Commands'] else 'answers alone')+(', attempts beyond the bound' if r['Beyond'] else '')]; k['with an item']+=y['answer'] not in ('[]','null','publication unknown'); k['publication unknown']+=y['answer']=='publication unknown'
    k['pairs']+=1
    if x['answer']!=y['answer']: k['DIFFER']+=1; bad.append((r,x,y))
t=sum(kinds.values(),collections.Counter()); print(f"JUDGED {name}: {len(b)} pairs, {len(bad)} differ | {dict(t)}")
if not name.startswith('BREAK'):
    for k,v in kinds.items(): print(f"KIND {name} | {k}: {dict(v)}")
else: print(f"KIND {name} | differ by kind: {({k:v['DIFFER'] for k,v in kinds.items() if v['DIFFER']})}")
for r,x,y in bad[:3 if not name.startswith('BREAK') else 1]:
    a,c=x['answer'],y['answer']; i=next((i for i in range(min(len(a),len(c))) if a[i]!=c[i]),0); print(f"DIFFER {name} {({k:v for k,v in r.items() if k!='Now'})}\n  base  …{a[max(0,i-160):i+160]!r}\n  other …{c[max(0,i-160):i+160]!r}")
