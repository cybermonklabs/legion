"""resplan.py <full head>: two planted faults of the hand-resolved lines of outbox/lease.go (scan), each against every outbox test: r1 takes main's wake rule alone, r2 leaves out main's wait for the unanswered probe. Uploads plan-res.json and mutres.tar.gz."""
import hashlib,json,os,subprocess,sys,tarfile,urllib.parse,urllib.request
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); H=sys.argv[1]; S=H[:8]; J=f'{W}/jobs/{S}'; C=W+'/trial'; D=f'{W}/mutres-{S}'
f='internal/dispatch/outbox/lease.go'; g=lambda *a:subprocess.run(['git','-C',C,*a],capture_output=True,text=True,check=True).stdout; s=g('show',f'{H}:packages/envoy/{f}')
def one(s,a,b): assert s.count(a)==1,(s.count(a),a); return s.replace(a,b)
F={'r1':one(s,'			if due || missed {\n				o.signal()','			if due {\n				o.signal()'),'r2':one(s,'				end.natsLost = probeFails(ctx, unansweredProbe)\n','				_ = unansweredProbe\n')}
for n,t in F.items(): os.makedirs(f'{D}/{n}/'+os.path.dirname(f),exist_ok=True); open(f'{D}/{n}/{f}','w').write(t); json.dump({'files':[f]},open(f'{D}/{n}/files.json','w'))
roots=sorted({t for p in('outbox','main') for x in json.load(open(f'{J}/plan-{p}.json'))['positive'] if x['pkg']=='internal/dispatch/outbox' and x['label'] in('pos-outbox-order','base-outbox') for t in x['roots']})
json.dump(dict(head=H,tree=g('rev-parse',H+'^{tree}').strip(),positive=[],controls=[dict(label=n,mutant=n,pkg='internal/dispatch/outbox',roots=roots,args=['-timeout','1500s']) for n in F]),open(J+'/plan-res.json','w'))
with tarfile.open(J+'/mutres.tar.gz','w:gz') as t:
    for n in F: t.add(f'{D}/{n}',arcname=n)
r=lambda u,d=None,h={}:json.load(urllib.request.urlopen(urllib.request.Request(u,data=d,headers=h),timeout=40))
tok=r('http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token',h={'Metadata-Flavor':'Google'})['access_token']
for x in('plan-res.json','mutres.tar.gz'):
    b=open(f'{J}/{x}','rb').read(); n=f'infra/INFRA-9586/tester-{S}/{x}'; q=r('https://storage.googleapis.com/upload/storage/v1/b/theorem-build-io/o?uploadType=media&name='+urllib.parse.quote('in/'+n,safe=''),b,{'Authorization':'Bearer '+tok}); open(f'{J}/{x}.ref','w').write(f"{n}#{q['generation']}@{hashlib.sha256(b).hexdigest()}\n")
print('roots',len(roots))
