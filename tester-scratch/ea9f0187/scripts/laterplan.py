"""laterplan.py <full head>: a later release's send beside a lane's window (zz_tester_later_window_test.go), ten times with -race, and three faults of the suppressed send, as plan-later.json, mutlater.tar.gz and order45b.py at jobs/<8 digits>, uploaded."""
import hashlib,json,os,shutil,subprocess,sys,tarfile,urllib.parse,urllib.request
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); H=sys.argv[1]; S=H[:8]; J=f'{W}/jobs/{S}'; C=W+'/trial'; D=f'{W}/mutlater-{S}'; shutil.rmtree(D,ignore_errors=True)
g=lambda *a:subprocess.run(['git','-C',C,*a],capture_output=True,text=True,check=True).stdout; src=lambda f:g('show',f'{H}:packages/envoy/{f}')
def one(s,a,b): assert s.count(a)==1,(s.count(a),a); return s.replace(a,b)
O='internal/dispatch/outbox/'; T=O+'zz_tester_later_window_test.go'; case=open(W+'/zz_tester_later_window_test.go').read()
pc,pu=src(O+'plan_chains.go'),src(O+'publisher.go')
F={'n0':{},'f1':{O+'plan_chains.go':one(pc,'			if dest.suppressed {\n','			if false && dest.suppressed {\n')},
   'f2':{O+'plan_chains.go':one(pc,'if dest.suppressed {\n				if event.due {\n					event.sends = append(event.sends, &chainSend{event: event, dest: dest, state: skipped})','if dest.suppressed {\n				if event.due {\n					event.sends = append(event.sends, &chainSend{event: event, dest: dest, state: unsent})')},
   'f3':{O+'publisher.go':one(pu,'if dest.suppressed || dest.heldAsARow','if dest.heldAsARow')}}
for n,fs in F.items():
    fs=dict(fs); fs[T]=case
    for f,s in fs.items(): p=f'{D}/{n}/{f}'; os.makedirs(os.path.dirname(p),exist_ok=True); open(p,'w').write(s)
    json.dump({'files':list(fs)},open(f'{D}/{n}/files.json','w'))
R=['TestZZALaterReleasesSendBesideALaneWindow']
json.dump(dict(head=H,tree=g('rev-parse',H+'^{tree}').strip(),positive=[dict(label='later10',laid='n0',pkg='internal/dispatch/outbox',roots=R,args=['-timeout','900s','-count=10','-race'])],
  controls=[dict(label=n,mutant=n,pkg='internal/dispatch/outbox',roots=R,args=['-timeout','300s']) for n in('f1','f2','f3')]),open(J+'/plan-later.json','w'),indent=1)
o=open(J+'/order45.py').read(); open(J+'/order45b.py','w').write(one(o,"assert (root/'packages/envoy'/rel).is_file(),rel;","assert (root/'packages/envoy'/rel).is_file() or '/zz_tester_' in rel,rel;"))
with tarfile.open(J+'/mutlater.tar.gz','w:gz') as t:
    for n in F: t.add(f'{D}/{n}',arcname=n)
r=lambda u,d=None,h={}:json.load(urllib.request.urlopen(urllib.request.Request(u,data=d,headers=h),timeout=40))
tok=r('http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token',h={'Metadata-Flavor':'Google'})['access_token']
for x in('plan-later.json','mutlater.tar.gz','order45b.py'):
    b=open(f'{J}/{x}','rb').read(); n=f'infra/INFRA-9586/tester-{S}/{x}'
    q=r('https://storage.googleapis.com/upload/storage/v1/b/theorem-build-io/o?uploadType=media&name='+urllib.parse.quote('in/'+n,safe=''),b,{'Authorization':'Bearer '+tok}); open(f'{J}/{x}.ref','w').write(f"{n}#{q['generation']}@{hashlib.sha256(b).hexdigest()}\n")
print('uploaded',list(F))
