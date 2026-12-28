"""mkA.py: c-stream and c-import at #15475's head, from the runs at that commit (logs and archives of 80176d9f) and the drive of its real programs (pa/drive-steps-final.txt)."""
import collections,glob,json,os,re,subprocess,sys
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); C=W+'/trial'; H='80176d9fd41db4e984fc90377fb5e3c597cf6326'; S=H[:8]; J=f'{W}/jobs/{S}'
g=lambda *a:subprocess.run(['git','-C',C,*a],capture_output=True,text=True,check=True).stdout.strip(); T,M=g('rev-parse',H+'^{tree}'),g('rev-parse',H+'^')
bad=[]; rd=lambda f:re.sub('[\x00-\x08\x0e-\x1f]','',open(f,errors='replace').read()) if os.path.exists(f) else ''
def url(p):
    l=[x for x in rd(f'{W}/logs/{S}-{p}.log').split('\n') if 'stored as gs://' in x]
    if not l: bad.append(('not ended',p)); return '@'+p.upper()+'@'
    return re.search(r'gs://[^ ,]+artifacts.tar.gz',l[-1])[0]+', sha256 '+re.search(r'sha256 ([0-9a-f]{64})',l[-1])[1]
U={p:url(p) for p in('rest','labels','labels3')}
plan=json.load(open(J+'/plan-rest.json')); roots=sorted(plan['positive'][0]['roots']); res=collections.defaultdict(list)
for f in glob.glob(f'{W}/arch/{S}/rest/**/pos-bus-stream.jsonl',recursive=True):
    for l in open(f,errors='replace'):
        if 'DATA RACE' in l: bad.append('race')
        try: e=json.loads(l)
        except ValueError: continue
        if e.get('Test') in roots and e['Action'] in('pass','fail','skip'): res[e['Test']].append(e['Action'])
for t in roots:
    if res[t]!=['pass']: bad.append((t,res[t]))
assert len(roots)==10
ctl={}; cur=None
for l in rd(f'{W}/logs/{S}-rest.log').split('\n'):
    m=re.match(r'(OK|BAD)\s+(\w+) (.*)',l)
    if m: cur=m[2]; ctl[cur]=(m[1],m[3],[])
    elif l.startswith('      ') and cur: ctl[cur][2].append(re.sub(r'^\S+_test\.go:\d+: ','',l.strip()))
for k in('s1','s2','s3'):
    if ctl.get(k,('',))[0]!='OK': bad.append((k,ctl.get(k)))
lab=lambda p,n,w:f'tester: {n} exit={w} want={w}' in rd(f'{W}/logs/{S}-{p}.log') or bad.append((p,n))
lab('labels','orbit-head',0); lab('labels','legacycap-head',0); lab('labels3','legacycap-s3',3)
for n,ts in(('orbit-head',['TestOnlyTheBusImportsOrbit']),('legacycap-head',['TestOwningStreamHandlesTheLegacyConsumerCap','TestTheListenerServesTheStreamOnA210ServerAsAtTheBase'])):
    d=f'{W}/arch/{S}/labels/tester-proof/'; x=rd(d+n+'/test.xml'); l=rd(d+n+'.log')
    for t in ts:
        if f'name="{t}"' not in x or f'--- PASS: {t} ' not in rd(d+n+'/test.log'): bad.append((n,t))
    if re.search('<(failure|skipped|error)',x) or 'PASSED in' not in l or '(cached)' in l: bad.append((n,'result'))
l3=rd(f'{W}/arch/{S}/labels3/tester-proof/legacycap-s3/test.log'); f3=re.findall(r'--- FAIL: (Test\w+) ',l3); m3=[re.sub(r'^\s*\S+_test\.go:\d+: ','',x)[:260] for x in l3.split('\n') if re.match(r'\s*\S+_test\.go:\d+: ',x) and 'no fast batch' in x]
if not f3 or not m3: bad.append(('legacycap-s3','names',f3))
import ast
def fails(k): return ', '.join(dict.fromkeys(x.split('/')[0] for x in ast.literal_eval(re.search(r'fail=(\[.*?\]) missing=',ctl[k][1])[1])))
d=rd(W+'/pa/drive-steps-final.txt'); st=re.findall(r'== [0-9:]+ (\d)\. .*?\n(.*?)(?=== |\Z)',d,re.S); steps=[]
for n,b in st:
    s=re.search(r'allow_batched=true .*?generation=(\d+)',b); r=re.search(r'unpublished (\d+); stream holds (\d+) of (\d+), twice (\d+), in order (\w+)',b); p=re.search(r'listener readyz (\d+), dispatch healthz (\d+) readyz (\d+)',b); steps.append((n,s and s[1],r and r.groups(),p and p.groups()))
want=[('1','9','20'),('2','10','40'),('3','10','60'),('4','10','80')]
ok=len(steps)==4 and all(x[0]==w[0] and x[1]==w[1] and x[2]==('0',w[2],w[2],'0','yes') and (x[0]=='1' or x[3]==('200','200','200')) for x,w in zip(steps,want))
if not ok: bad.append(('drive',steps))
same=subprocess.run(["cmp","-s",W+"/pa/bin-f/listener",W+"/pa/bin-a/listener"]).returncode==0
if not same: bad.append('the drive did not use the head\'s listener')
gen=lambda r:re.search(r'streamConfigGeneration = (\d+)',g('show',r+':packages/envoy/internal/bus/stream.go'))[1]
if (gen(H),gen(M))!=('10','9'): bad.append(('generations',gen(H),gen(M)))
OH,OS,OT,OU,ORACE=H,S,T,dict(U),res
H='a504ad61206ff6c8e1d67ac7d079a2bfba68e7d7'; S=H[:8]; T,M=g('rev-parse',H+'^{tree}'),g('rev-parse',H+'^2'); U['A2']=url('labelsA2')
for f in('stream.go','keeper.go','stream_batched_test.go','keeper_test.go','legacycap'):
    if g('diff','--name-only',OH,H,'--','packages/envoy/internal/bus/'+f): bad.append(('changed since the carried controls',f))
n=rd(W+'/n-out/stream.txt')
for t in roots:
    if len(re.findall(r'^--- PASS: '+t+r' ',n,re.M))!=1: bad.append(('at the head',t))
if re.search(r'--- (FAIL|SKIP)',n): bad.append(('stream','fail or skip'))
P=f'{W}/arch/{S}/labelsA2/tester-proof/'
for x,w,ts in(('orbit-head',0,['TestOnlyTheBusImportsOrbit']),('legacycap-head',0,['TestOwningStreamHandlesTheLegacyConsumerCap','TestTheListenerServesTheStreamOnA210ServerAsAtTheBase']),('orbit-outbox',3,[]),('orbit-nobuild',3,[]),('orbit-under-bus',3,[])):
    if rd(P+x+'-exit').strip()!=str(w): bad.append((x,'exit',rd(P+x+'-exit')))
    l=rd(P+x+'/test.log')
    for t in ts:
        if f'--- PASS: {t} ' not in l: bad.append((x,t))
    if '(cached)' in rd(P+x+'.log'): bad.append((x,'cached'))
said={}
for x,f in(('orbit-outbox','internal/dispatch/outbox/zz_tester_import_control.go'),('orbit-nobuild','internal/dispatch/zz-tester/zz_tester_import_control.go'),('orbit-under-bus','internal/bus/zzsub/zz_tester_import_control.go')):
    l=rd(P+x+'/test.log'); m=[r.strip() for r in l.split('\n') if f in r]
    if '--- FAIL: TestOnlyTheBusImportsOrbit' not in l or not m: bad.append((x,'names',m)); m=['?']
    said[x]=m[0][:260]
if rd(P+'source').split()[:1]!=[H]: bad.append(('source',rd(P+'source')[:60]))
if (gen(H),gen(M))!=('10','9'): bad.append(('generations',gen(H),gen(M)))
print('BAD',bad)
if '--check' in sys.argv: sys.exit(bool(bad))
assert not bad
head=f"""For the head {H} of cybermonklabs/legion#15475 (tree {T[:8]}), against Verification v51 and spec v38, 2026-12-28. It is the first part of #12926: the bus with the stream's writer, the grant, the hold's take id and the rule on orbit.go. Dispatch's outbox and its start are not in it. The head is {OS}, the repair 9132ec5c of the key limits in bus/kv.go, and a merge of main {M[:8]}, which changes no file of internal/bus, internal/store or cmd/listener.
"""
o={}
o['cstream-obs']=head+f"""
AT THIS HEAD:
- go test by name in internal/bus, in the issue pod, on a real NATS (nats-server 2.15.4): 10 of 10 passed, none skipped.
- bazel test --config=ci of //packages/envoy/internal/bus/legacycap:legacycap_test, with nats-server 2.10.29: PASSED, uncached. {U['A2']}.
Generations: this head's streamConfigGeneration is {gen(H)}; main's is {gen(M)} at {M[:8]}.

CARRIED FROM {OS}: the same ten with -race, 10 of 10, no data race: {OU['rest']}. The stream's writer, its keeper and these tests are the same files; an independent reader (CarryA504) read the repair for what they call.

CARRIED FROM {OS}, what a roll and a rollback do, with real programs in the issue pod: that commit's listener, and the listener and the Dispatch of main 8705a3ad, whose generation is 9 too, on one natsd. Main's Dispatch ran through all four steps.
1. main's listener made ENVOY_NOTIFICATIONS: generation 9, limits retention. allow_batched was then set on by an update of the stream alone.
2. {OS}'s listener took over: generation 10, allow_batched still on.
3. main's listener came back, as in a rollback: the stream stayed at generation 10 with allow_batched on.
4. {OS}'s listener again: the same.
After each change of the listener its /readyz and Dispatch's /healthz and /readyz answered 200. After each step 20 messages were written on one issue: 80 of 80 are stored once and in order, and none stayed unpublished. The drive covers limits retention; interest retention is covered by the named tests, whose stream of the generation before is made from this head's settings.

NAMES, each PASS at this head, read from its own output:
- internal/bus, on nats-server 2.15.4 (10): {', '.join(roots)}
- internal/bus/legacycap, on nats-server 2.10.29 (2): TestOwningStreamHandlesTheLegacyConsumerCap, TestTheListenerServesTheStreamOnA210ServerAsAtTheBase
Outputs and scripts: scratch/INFRA-9586-tester, tester-scratch/{OS} and tester-scratch/{S}.
"""
q=lambda k:' / '.join(dict.fromkeys(ctl[k][2]))[:520]
o['cstream-nc']=f"""CARRIED FROM {OS}, whose stream writer, keeper, tests and legacycap are the same files as this head's: three controls, the tester's own edits as Go overlays, each failing as the check says.
1. The writer updates the stream through nats.go's legacy StreamConfig: {fails('s1')} fail: {q('s1')}
2. The writer sets allow_batched itself: {fails('s2')} fails: {q('s2')}
3. The listener fails its start where the server knows no fast batch. In process: {fails('s3')} fails: {q('s3')}. On nats-server 2.10.29, through the label with the same edit in the checkout: //packages/envoy/internal/bus/legacycap:legacycap_test FAILED (bazel exit 3), {', '.join(f3)}: {m3[0]}
{OU['rest']} (1, 2 and 3 in process), and {OU['labels3']} (3 on 2.10.29).
"""
o['cimport-obs']=head+f"""
AT THIS HEAD: bazel test --config=ci of //packages/envoy/internal/textcheck:textcheck_orbit_imports_test in a full checkout, unedited: PASSED (TestOnlyTheBusImportsOrbit, uncached).
{U['A2']}.
"""
o['cimport-nc']=f"""AT THIS HEAD: the same label, run once for each of three files that import github.com/synadia-io/orbit.go/jetstreamext, each removed afterwards. Each run failed (bazel exit 3), and TestOnlyTheBusImportsOrbit named the file:
- the outbox package: {said['orbit-outbox']}
- a directory with no BUILD file: {said['orbit-nobuild']}
- a package under the bus's directory: {said['orbit-under-bus']}
{U['A2']}.
"""
for k,v in o.items():
    open(f'{W}/rec/{k}-{S}.txt','w').write(v); print(k,len(v),re.findall(r'@[A-Z0-9_]+@',v))
