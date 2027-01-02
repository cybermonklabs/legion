import json,collections,sys
for name,path in (('deploys','/tmp/n1/d/a/huma/differing.jsonl'),('acts','/tmp/n1/a/a/huma/differing.jsonl')):
    groups=collections.OrderedDict(); n=0
    for line in open(path):
        r=json.loads(line); n+=len(r['differences'])
        key=[]
        for d in r['differences']:
            b,h=str(d.get('base')),str(d.get('head'))
            key.append((d['where'],d.get('row','')[:40] if 'table' in d['where'] else '',b[:70],h[:70]))
        st=(r['base'].get('status'),r['head'].get('status')) if 'head' in r else ()
        groups.setdefault((r['mount'],st,tuple(sorted({(k[0],k[2] if len(k[2])<40 else k[2][:40],k[3][:40]) for k in key}))[:6]),[]).append((r['request'],r.get('caller'),r.get('setup')))
    print('=====',name,'requests',sum(len(v) for v in groups.values()),'differences',n,'groups',len(groups))
    for k,v in groups.items(): print(len(v),k[0],k[1],v[:2]); [print('      ',x) for x in k[2]]
