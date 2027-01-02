import json,sys,collections
conf={}; summ={}; done={}
for l in open(sys.argv[1]):
    if not any(k in l[:200] for k in ('"targetConfigured"','"testSummary"','"targetCompleted"')): continue
    e=json.loads(l); i=e.get('id',{})
    if 'targetConfigured' in i and 'configured' in e:
        c=e['configured']; conf[i['targetConfigured']['label']]=(c.get('targetKind',''),c.get('testSize',''),c.get('tag',[]))
    elif 'testSummary' in i: summ[i['testSummary']['label']]=e.get('testSummary',{}).get('overallStatus')
    elif 'targetCompleted' in i: done[i['targetCompleted']['label']]=e.get('completed',{}).get('success',False)
t={k:v for k,v in conf.items() if v[1]}
print(len(conf),'configured,',len(t),'tests,',len(summ),'with a result')
print(collections.Counter((v[1],'ran' if k in summ else 'not run') for k,v in t.items()))
print(collections.Counter(summ.values()))
json.dump({k:[v[0],v[1],v[2],summ.get(k),done.get(k)] for k,v in t.items()},open('reached.json','w'))
