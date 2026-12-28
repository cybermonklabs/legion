"""stage.py <full head> <older head for the c-burst comparison> [<main commit it merges> [<other merged commit>...]]: plans and inputs of one round at a merge head (main = its second parent unless named). Named cases of v50, every other outbox test of main, main's process cases. Uploads them."""
import json,os,re,subprocess,sys,hashlib,urllib.request,urllib.parse
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); H,O,*X=sys.argv[1:]; S=H[:8]; J=f'{W}/jobs/{S}'; os.makedirs(J,exist_ok=True); C=W+'/trial'; OLD=W+'/jobs/550e12db'; P=W+'/scratch/tester-scratch/99443bc7/scripts'
g=lambda *a:subprocess.run(['git','-C',C,*a],capture_output=True,text=True,check=True).stdout
T=g('rev-parse',H+'^{tree}').strip(); Q=X[0] if X else g('rev-parse',H+'^2').strip()
import io,tarfile,functools
@functools.lru_cache(None)
def tests(r,p):
    z=subprocess.run(['git','-C',C,'archive',r,f'packages/envoy/{p}'],capture_output=True,check=True).stdout; o={}
    with tarfile.open(fileobj=io.BytesIO(z)) as a:
        for m in a.getmembers():
            if m.isfile() and m.name.endswith('_test.go') and os.path.dirname(m.name)==f'packages/envoy/{p}':
                s=a.extractfile(m).read().decode(errors='replace'); tag=re.search(r'^//go:build (.*)$',s,re.M)
                for t in re.findall(r'^func (Test\w+)\(t \*testing\.T\)',s,re.M): o[t]=tag[1] if tag else ''
    return o
load=lambda f:{x['label']:x for x in json.load(open(f))['positive']}
pos,base=load(P+'/plan-pos.json'),load(P+'/plan-base.json')
head=tests(H,'internal/dispatch/outbox'); main={k:v for r in [Q,*X[1:]] for k,v in tests(r,'internal/dispatch/outbox').items()}; named=pos['pos-outbox-order']['roots']
rest=sorted(t for t,k in main.items() if not k and t not in named); was=set(base['base-outbox']['roots'])
print('outbox tests of main',len(main),'| not among the named',len(rest),'| new since the last round',[t for t in rest if t not in was],'| gone from main',sorted(was-set(rest)))
print('of main missing at the head',sorted(set(main)-set(head)),'| tagged',{t:k for t,k in main.items() if k})
mine=sorted(t for t,k in head.items() if not k and t not in main and t not in named); print('ours, not among the named, added to them:',mine); pos['pos-outbox-order']=dict(pos['pos-outbox-order'],roots=named+mine)
base['base-outbox']=dict(base['base-outbox'],roots=[t for t in rest if t in head])
parts={'outbox':[pos['pos-outbox-order'],pos['pos-duty']],'cmd':[pos['pos-cmd-dispatch'],base['pos-roles']],'main':[base[k] for k in('base-outbox','mp-outbox','ext-floor','meet-kill')],'bus':[pos[k] for k in('pos-bus-stream','pos-bus-window','pos-natsgrant')],'infra':[pos[k] for k in('pos-containment','pos-aws','pos-gcp')]}
for n,ps in parts.items():
    for p in ps:
        have=tests(H,('infra/' if p.get('sub') else '')+p['pkg']); miss=[r for r in p['roots'] if r not in have]; print(n,p['label'],len(p['roots']),'missing',miss); GONE={'TestABatchThatAsksEveryLookupKindRunsTenLookupStatements','TestADispatchFormFallbackReclaimedAfterRollbackIsStoredOnce','TestAFallbackPassThatFilledItsClaimLeavesTheHolderDueAgain','TestAFallbackPassWhoseClaimFailedHasTheHolderPassAgain'}; assert set(miss)<=GONE,miss; p['roots']=[r for r in p['roots'] if r not in miss]
    json.dump(dict(head=H,tree=T,positive=ps,controls=[]),open(f'{J}/plan-{n}.json','w'),indent=1)
for f in('order45.py','mut45.tar.gz','roll-remote.sh','labels210.sh','labelstwo.sh','ab-remote.sh','mem-remote.sh'): os.path.dirname(os.path.realpath(f'{OLD}/{f}'))==os.path.realpath(J) or subprocess.run(['cp',f'{OLD}/{f}',J],check=True)
tok=json.load(urllib.request.urlopen(urllib.request.Request('http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token',headers={'Metadata-Flavor':'Google'}),timeout=10))['access_token']
for f in sorted(os.listdir(J)):
    if f.endswith('.ref') or f=='ids': continue
    b=open(f'{J}/{f}','rb').read(); n=f'infra/INFRA-9586/tester-{S}/{f}'
    r=json.load(urllib.request.urlopen(urllib.request.Request('https://storage.googleapis.com/upload/storage/v1/b/theorem-build-io/o?uploadType=media&name='+urllib.parse.quote('in/'+n,safe=''),data=b,headers={'Authorization':'Bearer '+tok,'Content-Type':'application/octet-stream'},method='POST'),timeout=60))
    open(f'{J}/{f}.ref','w').write(f"{n}#{r['generation']}@{hashlib.sha256(b).hexdigest()}\n")
open(J+'/ids','w').write(f'{H} {T} {Q} {O}\n'); print('STAGED',S,'tree',T[:12],'main',Q[:10],'compared with',O[:8])
