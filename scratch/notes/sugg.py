import json,collections,re,sys
P='/legion/scratch/tmp/places-return.DoTn/private/check.jsonl'
c=collections.Counter(); out=[]
strip=lambda s: re.sub(r'\s+',' ',re.sub(r'[*`_\\\[\]]','',s))
for line in open(P):
    d=json.loads(line); md=None; ids={b['id'] for b in d['blocks']}
    for b in d['blocks']:
        for r in (b.get('table') or {}).get('rows',[]):
            ids.add(r['id']); ids.update(x['id'] for x in r['cells'])
    for r in d['rows']:
        if r['type']!='proofSuggestion': continue
        k='lost' if r['lost'] else 'placed on other words'
        c[k]+=1
        if md is None: md=strip(d['markdown'])
        q=strip(r['quote'] if r['lost'] else r['first'])
        n=md.count(q) if q.strip() else 0
        c[k,'block stands' if r['block'] in ids else 'block gone','quote %s in document'%('once' if n==1 else 'many' if n else 'none'),'long' if len(q)>=30 else 'short']+=1
        if n==1: out.append((k,r['id'],d['doc'],len(q),r['block'] in ids))
for k,v in sorted(c.items(),key=str): print(v,k)
json.dump(out,open('/legion/scratch/tmp/places-return.DoTn/private/sugg.json','w'))
