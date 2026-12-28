import json,sys,pathlib
root=pathlib.Path(sys.argv[1])
load=lambda f:json.loads((root/(f+'.json')).read_text())
ids=load('main-identities');assert len(ids)==401==len(set(ids)) and ids==load('candidate-identities')
assert sum(x.startswith('result ') for x in ids)==1 and sum(x.startswith('check ') for x in ids)==200 and sum(x.startswith('decision ') for x in ids)==100 and sum(x.startswith('requirement ') for x in ids)==100
arms=['main','candidate','missing-index','missing-both-indexes'];samples={a:load(a) for a in arms}
for a,cols in samples.items():
 assert set(cols)==({'coverage','decisions','results','requirements-reference'} if a=='main' else {'requirements'})
 assert all(len(ns)==50 and min(ns)>0 for ns in cols.values())
for i,v in enumerate(samples['main']['requirements-reference']):assert sum(samples['main'][r][i] for r in ['coverage','decisions','results'])==v
p90={a:sorted(v['requirements-reference' if a=='main' else 'requirements'])[44]/1e6 for a,v in samples.items()};limit=min(200,p90['main']*1.2)
print('REQUIREMENTS',len(ids),'distinct identities, p90_ms',p90,'limit_ms',limit)
def walk(p):
 yield p
 for sub in p.get('Plans',[]):yield from walk(sub)
plans=[load(x+'-plans') for x in ('indexed','missing-index','missing-both-indexes')]
assert len(plans[0])==2 and all(p.keys()==plans[0].keys() for p in plans)
controls=[]
for stmt in plans[0]:
 rows=[list(walk(p[stmt][0]['Plan'])) for p in plans]
 indexes=[{r.get('Index Name') for r in row}for row in rows]
 seq=[any(n['Node Type']=='Seq Scan' and n.get('Relation Name')=='graph_tuples' for n in row)for row in rows]
 fallback='graph_tuples_current_in' in indexes[0] and 'graph_tuples_as_of_in' in indexes[1]
 assert 'graph_tuples_current_in' not in indexes[1] and not {'graph_tuples_as_of_in','graph_tuples_current_in'}&indexes[2]
 controls.append((fallback,not seq[0] and seq[2]));print('PLAN',' '.join(stmt.split())[:75], 'fallback',fallback,'tuple sequential scans',seq)
print('VERDICT','indexed pass',p90['candidate']<=limit,'single drop fails',p90['missing-index']>limit,'both drops fail',p90['missing-both-indexes']>limit)
assert all(x[0] for x in controls) and any(x[1]for x in controls) and p90['candidate']<=limit and p90['missing-both-indexes']>limit
