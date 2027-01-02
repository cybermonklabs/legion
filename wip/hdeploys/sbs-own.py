import json,collections,sys
run=sys.argv[1]; own=[]; noise=collections.Counter(); order=0; doc=0; other=[]
for l in open(f'/tmp/sbs5/a/{run}/differing.jsonl'):
    d=json.loads(l); diffs=d['differences']; mount=d['mount']
    if 'deploys' in mount: own.append((d['request'],mount,d.get('caller'),d.get('drive') or d.get('kind'),[(x['where'],str(x.get('base'))[:160],str(x.get('head'))[:160]) for x in diffs],d['base'],d['head'])); continue
    for x in diffs:
        b,h=str(x.get('base')),str(x.get('head'))
        if x['where'] in('body /error','body /detail') and sorted(b.replace('(',', ').replace(')',', ').split(', '))==sorted(h.replace('(',', ').replace(')',', ').split(', ')): order+=1
        elif 'allowEmptyValue' in x['where']: doc+=1
        else: noise[(mount,x['where'])]+=1
print(run,'names in another order',order,'document',doc,'own',len(own))
for k,v in noise.most_common(45): print('  ',v,k)
if len(sys.argv)>2:
    for o in own: print(o[0],o[1],o[2],o[3]); [print('     ',x) for x in o[4][:5]]
