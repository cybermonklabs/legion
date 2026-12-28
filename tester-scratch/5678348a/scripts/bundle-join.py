"""bundle-join.py <full head>: the parts main (with the grant cases), rest (cmd/dispatch), faults and waiting of the round at the join with #14935, uploaded."""
import hashlib,json,os,shutil,subprocess,sys,tarfile,urllib.parse,urllib.request
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); H=sys.argv[1]; S=H[:8]; J=f'{W}/jobs/{S}'; C=W+'/trial'; D=f'{W}/mutjn-{S}'; shutil.rmtree(D,ignore_errors=True); os.makedirs(D)
L=lambda n:json.load(open(f'{J}/plan-{n}.json')); O='internal/dispatch/outbox/'
g=lambda f:subprocess.run(['git','-C',C,'show',f'{H}:packages/envoy/{f}'],capture_output=True,text=True,check=True).stdout
def one(s,a,b): assert s.count(a)==1,(s.count(a),a); return s.replace(a,b)
def put(n,fs):
    for f,s in fs.items(): p=f'{D}/{n}/{f}'; os.makedirs(os.path.dirname(p),exist_ok=True); open(p,'w').write(s)
    json.dump({'files':list(fs)},open(f'{D}/{n}/files.json','w'))
lease,batch,copy=g(O+'lease.go'),g(O+'batch.go'),g(O+'intents_copy.go'); case=open(W+'/zz_tester_waiting_window_test.go').read(); T=O+'zz_tester_waiting_window_test.go'
put('r1',{O+'lease.go':one(lease,'			if due || missed {\n				o.signal()','			if due {\n				o.signal()')})
put('r2',{O+'lease.go':one(lease,'				end.natsLost = probeFails(ctx, unansweredProbes)\n','				_ = unansweredProbes\n')})
put('w1',{O+'lease.go':one(lease,'			changed = o.deps.Publisher.ConnectionChanged()\n			o.signal()\n','			o.signal()\n			changed = o.deps.Publisher.ConnectionChanged()\n')})
put('n1',{T:case}); put('g1',{T:case,O+'batch.go':one(batch,'		case send.state == failed, send.state == waiting:\n			holdRest','		case send.state == failed:\n			holdRest')})
put('g2',{T:case,O+'intents_copy.go':one(copy,'		return waiting, nil\n	case err != nil:','		return skipped, nil\n	case err != nil:')})
m=L('main'); m['positive']=[x for x in L('bus')['positive'] if x['label']=='pos-natsgrant']+[x for x in L('new')['positive'] if x['label']=='edited-natsgrant']+m['positive']
r=L('cmd'); r['positive']+=[x for x in L('new')['positive'] if x['label'] in('edited-cmd','edited-api')]
f,jc=L('fix'),L('joinctl'); P='internal/dispatch/outbox'; ctl=lambda n,t:dict(label=n,mutant=n,pkg=P,roots=t,args=['-timeout','180s'])
fa=dict(jc); fa['positive']=[x for x in f['positive'] if x['label']=='z0']; have={c['label'] for c in jc['controls']}
fa['controls']=jc['controls']+[c for c in f['controls'] if c['label'] not in have]+[ctl('r1',['TestAStoppedScanGivesBackTheWakeOfABatchThatReadPastAHeldOwner']),ctl('r2',['TestAScanAnotherBatchsFailureEndsStillNamesNATSLost']),ctl('w1',['TestAConnectionChangeWhileTheWatcherTakesItsNextChannelWakesTheHolder'])]
R=['TestZZACopyThatWaitsOnItsMentionBesideALaneWindow']; w=dict(head=H,tree=jc['tree'],positive=[dict(label='waiting10',laid='n1',pkg=P,roots=R,args=['-timeout','900s','-count=10','-race'])],controls=[dict(label=n,mutant=n,pkg=P,roots=R,args=['-timeout','300s']) for n in('g1','g2')])
for n,p in (('main',m),('rest',r),('faults',fa),('waiting',w)): json.dump(p,open(f'{J}/plan-{n}.json','w'),indent=1); print(n,[(x['label'],len(x['roots'])) for x in p['positive']],[x['label'] for x in p['controls']])
own={'r1','r2','w1'}
with tarfile.open(J+'/mutfaults.tar.gz','w:gz') as t:
    for k in sorted({c['mutant'] for c in fa['controls']}|{'z0'}): t.add(f'{D}/{k}' if k in own else f'{W}/mutfix-{S}/{k}' if os.path.isdir(f'{W}/mutfix-{S}/{k}') else f'{W}/mut-{S}/{k}',arcname=k)
with tarfile.open(J+'/mutlater.tar.gz','w:gz') as t:
    for k in ('n1','g1','g2'): t.add(f'{D}/{k}',arcname=k)
o=open(J+'/order45.py').read(); open(J+'/order45b.py','w').write(one(o,"assert (root/'packages/envoy'/rel).is_file(),rel;","assert (root/'packages/envoy'/rel).is_file() or '/zz_tester_' in rel,rel;"))
q=lambda u,d=None,h={}:json.load(urllib.request.urlopen(urllib.request.Request(u,data=d,headers=h),timeout=40))
tok=q('http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token',h={'Metadata-Flavor':'Google'})['access_token']
for x in('plan-main.json','plan-rest.json','plan-faults.json','plan-waiting.json','mutfaults.tar.gz','mutlater.tar.gz','order45b.py'):
    d=open(f'{J}/{x}','rb').read(); n=f'infra/INFRA-9586/tester-{S}/{x}'
    z=q('https://storage.googleapis.com/upload/storage/v1/b/theorem-build-io/o?uploadType=media&name='+urllib.parse.quote('in/'+n,safe=''),d,{'Authorization':'Bearer '+tok}); open(f'{J}/{x}.ref','w').write(f"{n}#{z['generation']}@{hashlib.sha256(d).hexdigest()}\n")
open(J+'/bundled','w').write('yes\n'); print('uploaded')
