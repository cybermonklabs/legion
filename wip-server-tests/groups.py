"""groups.py <head> <sha>: for each api/tests package, the test groups with a test that changed or that calls a changed helper (main = the sharded test)."""
import json,re,subprocess,sys,collections
head,sha=sys.argv[1:3]; A='packages/envoy/internal/dispatch/api/'; P=A+'tests/'; G=['git','--git-dir=qf.git']
run=lambda *a,**k: subprocess.run(G+list(a),capture_output=True,text=True,**k).stdout
e=json.load(open(f'/tmp/srv-10462/edit.{head}.json')); src=json.load(open('/tmp/srv-10462/t.json'))
fn=re.compile(r'(?ms)^func (?:\([^)]*\) )?(\w+).*?^}')
def cat(names):
    r=subprocess.run(G+['cat-file','--batch'],input='\n'.join(f'{sha}:{n}' for n in names).encode(),capture_output=True).stdout; i=0
    for n in names:
        j=r.index(b'\n',i); k=int(r[i:j].split()[-1]); yield n,r[j+1:j+1+k].decode('utf8','replace'); i=j+1+k+1
changed={}
for p,t in e.items():
    old={m[1]:m[0] for m in fn.finditer(src.get(p,''))}
    changed[p]={m[1] for m in fn.finditer(t) if old.get(m[1])!=m[0] and m[1]!='DecodeItems'}
ls=run('ls-tree','-r','--name-only',sha,A+'apitest',P).split()
helpers=set().union(*[v for p,v in changed.items() if '/apitest/' in p] or [set()])
api=dict(cat([f for f in ls if f.startswith(A+'apitest/') and f.endswith('.go')]))
for _ in range(0):
    rx=re.compile(r'\b(?:'+'|'.join(helpers)+r')[\[(]')
    for t in api.values():
        for m in fn.finditer(t):
            if m[1] not in helpers and '\n' in m[0] and rx.search(m[0].split('\n',1)[1]): helpers.add(m[1])
grp={}
for f in ls:
    m=re.match(re.escape(P)+r'([^/]+)/test_membership/([^/]+)/(\w+)',f)
    if m: grp[m[1],m[3]]=m[2]
by=collections.defaultdict(dict)
for p,t in cat([f for f in ls if f.startswith(P) and f.endswith('_test.go')]):
    d=p[len(P):].split('/')[0]; nd='/no_database_tests/' in p
    for m in fn.finditer(t): by[d][m[1]]=(m[0],nd,p)
out=collections.Counter()
for d,fs in by.items():
    hot={k for k,(b,nd,p) in fs.items() if k in changed.get(p,())}
    hit=set(hot)
    for r in range(4):
        rx=re.compile(r'\b(?:'+'|'.join(helpers|hit)+r')[\[(]')
        more={k for k,(b,nd,p) in fs.items() if k not in hit and '\n' in b and rx.search(b.split('\n',1)[1])}
        if not more: break
        hit|=more
    for k in hit:
        if k.startswith('Test'): out[d,grp.get((d,k)) or ('no_database' if fs[k][1] else 'main')]+=1
print(len(helpers),'helpers')
for k,v in sorted(out.items()): print(*k,v)
