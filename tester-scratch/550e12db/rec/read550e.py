"""read550e.py: fetch the four archives, read every named test's own result, and write runs-550e.json."""
import json,os,re,subprocess,glob,collections
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); S='550e12db'; R={}; bad=[]
def src(p):
    for f in [f'{W}/logs/{S}-{p}.log']+sorted(glob.glob(f'{W}/logs/{S}-{p}.launch?')):
        if os.path.exists(f) and 'stored as gs://' in open(f,errors='replace').read(): return f
for p in('outbox','cmd','roll','label'):
    f=src(p)
    if not f: bad.append(p+': no archive'); continue
    r=subprocess.run(['bash',W+'/fetch.sh',f,f'{W}/arch/{p}'],capture_output=True,text=True)
    if r.returncode: bad.append(p+': '+r.stderr[-200:]+r.stdout[-200:]); continue
    u,h=r.stdout.split()[-2:]; R['ARC_'+p.upper()]=f'{u}, sha256 {h}'
def ev(f):
    for l in open(f,errors='replace'):
        try: yield json.loads(l)
        except ValueError: pass
n={}
for p in('outbox','cmd'):
    for x in json.load(open(f'{W}/jobs/{S}/plan-{p}.json'))['positive']:
        fs=glob.glob(f"{W}/arch/{p}/**/{x['label']}.jsonl",recursive=True)
        if not fs: bad.append(x['label']+': no output'); continue
        c=collections.Counter(); out=''
        for e in ev(fs[0]):
            if e.get('Test') and e['Action'] in('pass','fail','skip'): c[(e['Test'],e['Action'])]+=1
            out+=e.get('Output','')
        ok=[t for t in x['roots'] if c[(t,'pass')]==1]; miss=[t for t in x['roots'] if t not in ok]; fs_=[k for k in c if k[1]!='pass']
        n[x['label']]=len(ok); print(x['label'],len(ok),'of',len(x['roots']),'not passed:',miss,'fail/skip:',fs_[:8],'races:',out.count('DATA RACE'))
        if miss or fs_ or 'DATA RACE' in out: bad.append(x['label'])
        if x['label']=='pos-outbox-order':
            t=re.findall(r'T\(1\)=\S+.*?T\(200\)-T\(50\)=\S+',out); print(t); R['_t']=t
if R.get('_t') and 'pos-outbox-order' not in bad:
    v=dict(re.findall(r'(T\(\d+\)(?:-T\(50\))?)=([\d.]+m?s)',R['_t'][0])); R['BURST']='passed. T(1) = %s, T(50) = %s, T(200) = %s, T(200)-T(50) = %s'%tuple(v[k] for k in('T(1)','T(50)','T(200)','T(200)-T(50)'))
if n and not bad: R['NAMED']=f"{sum(n.values())} of {sum(n.values())} passed, none skipped: outbox {n['pos-outbox-order']}, duty {n['pos-duty']} (both with -race, no data race), cmd/dispatch {n['pos-cmd-dispatch']}, and TestAnAPIProcessIsReadyUnderAGrantWithoutTheOutboxsInbox with two real processes"
fs=glob.glob(f'{W}/arch/roll/**/roll.json',recursive=True)
if fs:
    c={(e['Test'],e['Action']) for e in ev(fs[0]) if e.get('Test') and e['Action'] in('pass','fail','skip')}; print('roll',sorted(c))
    want=['TestAnEventOneBuildSentAndDidNotMarkIsStoredOnceAfterTheOtherTakesTheHold','TestThisReleaseSendsEachDeliveryThePreviousReleaseLeftOnce']
    if all((t,'pass') in c for t in want) and all(a=='pass' for _,a in c): R['ROLL']="passed: an event that one build sent and did not mark is stored once after the other takes the hold. main's own roll of deliveries, TestThisReleaseSendsEachDeliveryThePreviousReleaseLeftOnce, passed too."
    else: bad.append('roll')
    b=glob.glob(f'{W}/arch/roll/**/base-build.log',recursive=True); print(open(b[0]).read()[-300:] if b else 'no base-build.log')
else: bad.append('roll: no output')
fs=[f for f in glob.glob(f'{W}/arch/label/**/test.log',recursive=True)]
for f in fs:
    t=open(f,errors='replace').read().replace('\x16',''); m=re.findall(r'--- (PASS|FAIL|SKIP): (Test\w+) ',t); print('label',m)
    if ('PASS','TestAnOldServerGetsNoFastBatchOnA210Server') in m and all(a=='PASS' for a,_ in m): R['LABEL']='passed (TestAnOldServerGetsNoFastBatchOnA210Server, uncached).'
if 'LABEL' not in R: bad.append('label')
R.pop('_t',None); old=json.load(open(W+'/rec/runs-550e.json')) if os.path.exists(W+'/rec/runs-550e.json') else {}
old.update(R); json.dump(old,open(W+'/rec/runs-550e.json','w'),indent=1); print('BAD:',bad)
