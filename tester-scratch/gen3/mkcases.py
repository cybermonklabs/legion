"""mkcases.py MAP HEAD BASE: cases.json = my cases of the last merge that still exist, every test the change adds, and every test whose body it edits. Then pos/*.tsv."""
import json,sys,re,subprocess,collections,os
G=os.path.dirname(os.path.abspath(__file__)); T='/legion/scratch/tmp/infra9586-tester-next-XAoNBp/trial'
m=json.load(open(sys.argv[1])); H,B=sys.argv[2:4]
def git(*a): return subprocess.run(['git','-C',T,*a],capture_output=True,text=True).stdout
def bodies(rev,f):
    s=git('show',f'{rev}:{f}'); return {x[1]:x[0] for x in ((q[0],q[1]) for q in re.finditer(r'^func (Test\w*)\(.*?^}$',s,re.S|re.M))}
at=collections.defaultdict(dict)
for l in git('grep','-nE',r'^func (Test[A-Za-z0-9_]*)\(',H,'--','packages/envoy').splitlines():
    _,f,n,t=l.split(':',3)
    if f.endswith('_test.go'): at[re.search(r'func (Test\w*)',t)[1]][f.rsplit('/',1)[0].replace('packages/envoy/','')]=f
rows=collections.OrderedDict()
for r in m['rows']:
    p=r.get('pkg_now') or r['pkg']; t=r['root']
    if t in at and p not in at[t] and len(at[t])==1: p=list(at[t])[0]
    if t in at and p in at[t]: rows[(p,t)]=('multiprocess' if 'multiprocess' in (r.get('tags') or '') else '', '-race' in (r.get('args_now') or r['args']))
new,edited=[],[]
for f in git('diff','--name-only',B,H,'--','packages/envoy').splitlines():
    if not f.endswith('_test.go') or not git('ls-tree',H,f): continue
    b,h=bodies(B,f),bodies(H,f); p=f.rsplit('/',1)[0].replace('packages/envoy/','')
    for t in h:
        if b.get(t)==h[t]: continue
        (edited if t in b else new).append((p,t))
        tag=re.search(r'^//go:build (.*)$',git('show',f'{H}:{f}'),re.M); tag=tag[1] if tag else ''
        if 'natslive' in tag or 'twobuild' in tag: print('own label:',p,t,tag); continue
        rows.setdefault((p,t),('multiprocess' if 'multiprocess' in tag else '', not p.startswith('cmd/dispatch')))
lost=[r['root'] for r in m['rows'] if r['root'] not in at]
json.dump([dict(pkg=p,root=t,mp=a,race=r,file=at[t][p]) for (p,t),(a,r) in rows.items()],open(G+'/cases.json','w'),indent=0)
json.dump(dict(new=new,edited=edited,lost=lost),open(G+'/tests-diff.json','w'))
print('cases',len(rows),'new',len(new),'edited',len(edited),'lost',sorted(set(lost)))
g=collections.OrderedDict()
for (p,t),(a,r) in rows.items(): g.setdefault((p,'multiprocess,testhooks' if a else 'testhooks','race' if r else '-'),[]).append(t)
for f in os.listdir(G+'/pos'): os.remove(G+'/pos/'+f)
out=collections.defaultdict(list)
for (p,t,r),roots in g.items():
    part='outbox-race' if p.endswith('/outbox') and r=='race' else 'outbox-plain' if p.endswith('/outbox') else 'cmd' if p=='cmd/dispatch' else 'rest'
    n=40 if p.endswith('/outbox') else 60
    for i in range(0,len(roots),n): out[part].append('\t'.join([f"{p.replace('/','-')}{'-race' if r=='race' else ''}{'-mp' if 'multi' in t else ''}-{i//n:02d}",p,t,r,'^('+'|'.join(roots[i:i+n])+')$']))
for k,v in out.items(): open(f'{G}/pos/{k}.tsv','w').write('\n'.join(v)+'\n'); print(' ',k,len(v),'runs',sum(x.count('|')+1 for x in v),'cases')
