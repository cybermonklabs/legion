"""stage-p2.py <full head> <full main in it> <older head for c-burst>: the plans of c-order and c-burst at a head of #12926, from the names of 70242d50's plans and the head's own files. Each named test is grouped by the build tag of its file; every other test of the outbox package at the head is 'main's or older' and runs too. Uploads all. Prints what it cannot place."""
import collections,hashlib,json,os,re,subprocess,sys,urllib.parse,urllib.request
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); H,M,O=sys.argv[1:4]; S=H[:8]; J=f'{W}/jobs/{S}'; C=W+'/trial'; P=W+'/jobs/70242d50'; os.makedirs(J,exist_ok=True)
g=lambda *a,ok=False:subprocess.run(['git','-C',C,*a],capture_output=True,text=True,check=not ok).stdout
T=g('rev-parse',H+'^{tree}').strip(); O=g('rev-parse',O).strip(); M=g('rev-parse',M).strip()
def tests(d,r=H):
    import io,tarfile
    out={}; z=subprocess.run(['git','-C',C,'archive',r,d],capture_output=True,check=True).stdout
    with tarfile.open(fileobj=io.BytesIO(z)) as t:
        for m in t.getmembers():
            if not m.isfile() or not m.name.endswith('_test.go') or os.path.dirname(m.name)!=d: continue
            s=t.extractfile(m).read().decode(errors='replace'); b=re.search(r'^//go:build (.*)$',s,re.M)
            for n in re.findall(r'^func (Test\w+)\(\w+ \*testing\.T\)',s,re.M): out[n]=(b[1] if b and b[1] not in('unix','linux') else '',m.name)
    return out
cache={}; old={n:json.load(open(f'{P}/plan-{n}.json'))['positive'] for n in('outbox','main','rest','infra')}; bad=[]; new=collections.defaultdict(list)
def place(x,roots,group):
    sub=x.get('sub',''); d='packages/envoy/'+(sub+'/' if sub else '')+x['pkg']; t=cache.setdefault(d,tests(d)); by=collections.defaultdict(list)
    for n in roots:
        if n in t: by[t[n][0]].append(n)
        else: bad.append((x['label'],n))
    a=[v for i,v in enumerate(x['args']) if v!='-tags' and (i==0 or x['args'][i-1]!='-tags')]
    for tag,ns in sorted(by.items()):
        if tag and not re.fullmatch(r'\w+( && \w+)*',tag): bad.append((x['label'],'tag '+tag,ns)); continue
        tag=tag.replace(' && ',','); e=dict(x,label=x['label'] if len(by)==1 else x['label']+('-'+tag.replace(',','-') if tag else ''),roots=sorted(ns),args=(['-tags',tag] if tag else [])+a); new[group].append(e)
dd='packages/envoy/internal/dispatch/outbox'; cache[dd]=tests(dd); new['outbox'].append(dict(label='whole-outbox',pkg='internal/dispatch/outbox',roots=sorted(n for n,(b,f) in cache[dd].items() if not b),args=['-timeout','1800s'])); order=next(x for x in old['outbox'] if x['label']=='pos-outbox-order'); place(order,order['roots'],'outbox')
d='packages/envoy/internal/dispatch/duty'; cache[d]=tests(d); duty=next(x for x in old['outbox'] if x['label']=='pos-duty'); place(duty,sorted(set(duty['roots'])|{n for n,(b,f) in cache[d].items() if not b}),'outbox')
d='packages/envoy/internal/dispatch/outbox'; base=next(x for x in old['main'] if x['label']=='base-outbox'); rest=sorted(n for n,(b,f) in cache[d].items() if n not in set(order['roots']) and b in('','testhooks')); other=[(n,b) for n,(b,f) in cache[d].items() if b not in('','testhooks')]
place(base,rest,'main'); gone=sorted(set(base['roots'])-set(rest)); 
for x in old['main']:
    if x['label']!='base-outbox': place(x,x['roots'],'main')
for n in('rest','infra'):
    for x in old[n]: place(x,x['roots'],'rest')
for n in('TestTheOutboxReadsDispatchsFormAsItsSessionAndEveryOtherFormAsBefore','TestTheOutboxReadsEachFormAsTheSQLReadersDo'): bad[:]=[x for x in bad if x!=('pos-outbox-order',n)]
place(dict(label='exit-deadline',pkg='internal/dispatch/api',roots=[],args=['-timeout','900s']),['TestDispatchQueuedPublishesStopWaitingAtExitDeadline'],'rest')
for n,ps in new.items(): json.dump(dict(head=H,tree=T,positive=ps,controls=[]),open(f'{J}/plan-{n}.json','w'),indent=1); print(n,[(x['label'],len(x['roots']),x['args'][:2]) for x in ps])
print('outbox tests in all',len(cache[d]),'new beside the old plan',sorted(set(rest)-set(base['roots'])),'gone',gone,'other tags',other); print('NOT PLACED',bad)
import io,shutil,tarfile
for f in('order45.py','mem-remote.sh'): shutil.copy(f'{W}/p2/{f}',f'{J}/{f}')
print(subprocess.run([sys.executable,W+'/remut.py',H,f'{W}/mut-{S}'],capture_output=True,text=True).stdout[:1500]); X=f'{W}/mut-{S}'
os.makedirs(f'{X}/counts/internal/dispatch/outbox',exist_ok=True); shutil.copy(W+'/p2/zz_tester_counts_test.go',f'{X}/counts/internal/dispatch/outbox/'); json.dump({'files':['internal/dispatch/outbox/zz_tester_counts_test.go']},open(f'{X}/counts/files.json','w'))
cs=json.load(open(X+'/plan-ctl.json')); 
Z=open(W+'/p2/zz_tester_counts_test.go').read(); O2='internal/dispatch/outbox/'; src=lambda f:g('show',f'{H}:packages/envoy/{O2}{f}')
for k,f,old,neu in(('m1','lane_batch.go','send.answer, send.batched, send.published = sends.Answers[i], true, sendOwnerTopic','send.answer, send.batched = sends.Answers[i], true'),('m2','batch.go','if err == nil && send.published != ""','if send.published != ""'),('m3','publisher.go','deps.EventsPublished.Add(closed)','deps.EventsPublished.Add(max(closed, int64(len(outcomes))))')):
    t=src(f); assert t.count(old)==1,(k,t.count(old)); os.makedirs(f'{X}/{k}/{O2}',exist_ok=True); open(f'{X}/{k}/{O2}{f}','w').write(t.replace(old,neu)); open(f'{X}/{k}/{O2}zz_tester_counts_test.go','w').write(Z); json.dump({'files':[O2+f,O2+'zz_tester_counts_test.go']},open(f'{X}/{k}/files.json','w'))
    cs.append(dict(label=k,mutant=k,pkg='internal/dispatch/outbox',roots=['TestZZAWindowCountsEachEventOnceAsOneAtATimeDoes','TestZZAStoppedWindowCountsEachEventOnce'],args=['-timeout','600s']))
for k,f,old,neu,root in(('p1','plan_chains.go','hold.named[recordedKeyLane(key)] = struct{}{}','hold.named[destinationKey(key)] = struct{}{}','TestAnEventBehindAnotherThatIsNotDueIsHeldOnlyOnTheKeysTheOtherCouldStillOwe'),('p2','batch.go','send.answer, send.published = publishCopy(sender, routed),','send.answer, send.published = sender.PublishAsync(routed),','TestAStoredCopyKeepsTheOldFormsIdAndOrder')):
    t=src(f)
    if t.count(old)!=1: print('NO #10623 LINE',k,f,t.count(old)); continue
    os.makedirs(f'{X}/{k}/{O2}',exist_ok=True); open(f'{X}/{k}/{O2}{f}','w').write(t.replace(old,neu)); json.dump({'files':[O2+f]},open(f'{X}/{k}/files.json','w')); cs.append(dict(label=k,mutant=k,pkg='internal/dispatch/outbox',roots=[root],args=['-timeout','600s']))
counts=dict(label='counts',pkg='internal/dispatch/outbox',roots=['TestZZAWindowCountsEachEventOnceAsOneAtATimeDoes','TestZZAStoppedWindowCountsEachEventOnce'],args=['-race','-timeout','900s'],laid='counts')
for i in(1,2,3): new[f'ctl{i}']=[]; json.dump(dict(head=H,tree=T,positive=[counts] if i==1 else [],controls=cs[i-1::3]),open(f'{J}/plan-ctl{i}.json','w'),indent=1)
with tarfile.open(J+'/mut45.tar.gz','w:gz') as t:
    for k in sorted(os.listdir(X)):
        if os.path.isdir(f'{X}/{k}'): t.add(f'{X}/{k}',arcname=k)
print('faults in three parts',[len(cs[i::3]) for i in range(3)])
open(J+'/labelsall.sh','w').write(open(W+'/dr/labelsall.sh').read().replace('run_label legacycap-head 0 //packages/envoy/internal/bus/legacycap:legacycap_test','run_label legacycap-head 0 //packages/envoy/internal/bus/legacycap:legacycap_test\nrun_label outbox-natslive-head 0 //packages/envoy/internal/dispatch/outbox:outbox_natslive_test'))
open(J+'/ids','w').write(f'{H} {T} {M} {O}\n')
if '--dry' in sys.argv: sys.exit()
q=lambda u,d=None,h={}:json.load(urllib.request.urlopen(urllib.request.Request(u,data=d,headers=h),timeout=40))
tok=q('http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token',h={'Metadata-Flavor':'Google'})['access_token']
for x in('plan-outbox.json','plan-main.json','plan-rest.json','plan-ctl1.json','plan-ctl2.json','plan-ctl3.json','order45.py','mem-remote.sh','mut45.tar.gz','labelsall.sh'):
    b=open(f'{J}/{x}','rb').read(); n=f'infra/INFRA-9586/tester-{S}/{x}'
    y=q('https://storage.googleapis.com/upload/storage/v1/b/theorem-build-io/o?uploadType=media&name='+urllib.parse.quote('in/'+n,safe=''),b,{'Authorization':'Bearer '+tok}); open(f'{J}/{x}.ref','w').write(f"{n}#{y['generation']}@{hashlib.sha256(b).hexdigest()}\n")
print('STAGED',S,T[:8],'main',M[:8],'older',O[:8])
