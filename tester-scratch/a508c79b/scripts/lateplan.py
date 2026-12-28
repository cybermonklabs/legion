"""lateplan.py <full head> <plan45 json of that head> <mutants dir of that head>: the late-take case ten times with faults 28 and x03, and INFRA-7344's row of the relay test with the line it guards taken out, as plan-late.json and mutlate.tar.gz at jobs/<8 digits>, uploaded."""
import hashlib,json,os,shutil,subprocess,sys,tarfile,urllib.parse,urllib.request
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); H,PL,MD=sys.argv[1:]; S=H[:8]; J=f'{W}/jobs/{S}'; C=W+'/trial'; D=f'{W}/mutlate-{S}'; shutil.rmtree(D,ignore_errors=True); os.makedirs(D); os.makedirs(J,exist_ok=True)
g=lambda *a:subprocess.run(['git','-C',C,*a],capture_output=True,text=True,check=True).stdout
f='internal/dispatch/api/relay_intent.go'; s=g('show',f'{H}:packages/envoy/{f}'); a='	*sendMade = outcome.sendMade\n'; assert s.count(a)==1
os.makedirs(f'{D}/y1/'+os.path.dirname(f)); open(f'{D}/y1/{f}','w').write(s.replace(a,'')); json.dump({'files':[f]},open(f'{D}/y1/files.json','w'))
p=json.load(open(PL)); late='TestAnEarlierTakeThatLandsLateEndsTheTurn'; row='TestARelayAnswerSaysWhetherItsListenerSendWasMade'
cs=[c for c in p['controls'] if c['label'] in('c28','x03')]; assert len(cs)==2 and all(late in c['roots'] for c in cs)
for c in cs: shutil.copytree(f"{MD}/{c['mutant']}",f"{D}/{c['mutant']}")
json.dump(dict(head=H,tree=g('rev-parse',H+'^{tree}').strip(),positive=[dict(label='late10',pkg='internal/dispatch/outbox',roots=[late],args=['-timeout','600s','-count=10','-race']),dict(label='relayrow',pkg='internal/dispatch/api',roots=[row],args=['-timeout','600s','-race'])],
  controls=cs+[dict(label='y1',mutant='y1',pkg='internal/dispatch/api',roots=[row],args=['-timeout','300s'])]),open(J+'/plan-late.json','w'),indent=1)
with tarfile.open(J+'/mutlate.tar.gz','w:gz') as t:
    for n in ('c28','x03','y1'): t.add(f'{D}/{n}',arcname=n)
r=lambda u,d=None,h={}:json.load(urllib.request.urlopen(urllib.request.Request(u,data=d,headers=h),timeout=40))
tok=r('http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token',h={'Metadata-Flavor':'Google'})['access_token']
for x in('plan-late.json','mutlate.tar.gz'):
    b=open(f'{J}/{x}','rb').read(); n=f'infra/INFRA-9586/tester-{S}/{x}'
    q=r('https://storage.googleapis.com/upload/storage/v1/b/theorem-build-io/o?uploadType=media&name='+urllib.parse.quote('in/'+n,safe=''),b,{'Authorization':'Bearer '+tok}); open(f'{J}/{x}.ref','w').write(f"{n}#{q['generation']}@{hashlib.sha256(b).hexdigest()}\n")
print('uploaded',[c['label'] for c in cs]+['y1'])
