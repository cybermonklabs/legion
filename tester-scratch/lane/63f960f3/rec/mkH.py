"""mkF.py <full head> <full main in it> <label of the import rule> [--check]: c-stream and c-import at a head of #15475, all from runs at that commit: the job rest (ten cases, s1 to s3) and the job drive (s3 on 2.10.29, the import rule with its three controls, the real listeners)."""
import collections,glob,json,os,re,subprocess,sys
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); C=W+'/trial'; H,MF,RULE=sys.argv[1:4]; S=H[:8]; J=f'{W}/jobs/{S}'
g=lambda *a:subprocess.run(['git','-C',C,*a],capture_output=True,text=True,check=True).stdout.strip(); T,M=g('rev-parse',H+'^{tree}'),MF
ONLY='cstream' if '--cstream' in sys.argv else ''; bad=[]; rd=lambda f:re.sub('[\x00-\x08\x0e-\x1f]','',open(f,errors='replace').read()) if os.path.exists(f) else ''
def url(p):
    l=[x for x in rd(f'{W}/logs/{S}-{p}.log').split('\n') if 'stored as gs://' in x]
    if not l: bad.append(('not ended',p)); return '@'+p.upper()+'@'
    return re.search(r'gs://[^ ,]+artifacts.tar.gz',l[-1])[0]+', sha256 '+re.search(r'sha256 ([0-9a-f]{64})',l[-1])[1]
U={p:url(p) for p in('rest','drive','labelsA2') if p!='labelsA2' or ONLY!='cstream'}; U['labels']=open(f'{W}/arch/{S}/part02/url').read(); U['rule']=open(f'{W}/arch/{S}/part00/url').read(); U.setdefault('labelsA2',''); U['labels3']=U['drive']; X=f'{W}/arch/{S}/drive/tester-proof/'; Y=f'{W}/arch/{S}/labelsA2/tester-proof/'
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
[lab('drive' if n=='legacycap-s3' else 'labelsA2',n,w) for n,w in(('legacycap-s3',3),('orbit-outbox',3),('orbit-nobuild',3),('orbit-under-bus',3)) if not ONLY or n=='legacycap-s3']
for n,ts in(('orbit-head',['TestOnlyTheBusImportsOrbit']),('legacycap-head',['TestOwningStreamHandlesTheLegacyConsumerCap','TestTheListenerServesTheStreamOnA210ServerAsAtTheBase'])):
    d=f'{W}/arch/{S}/heads/'; x=rd(d+n+'/test.xml'); l=rd(d+n+'.log')
    for t in ts:
        if f'name="{t}"' not in x or f'--- PASS: {t} ' not in rd(d+n+'/test.log'): bad.append((n,t))
    if re.search('<(failure|skipped|error)',x) or 'PASSED in' not in l or '(cached)' in l: bad.append((n,'result'))
l3=rd(X+'legacycap-s3/test.log'); f3=re.findall(r'--- FAIL: (Test\w+) ',l3); m3=[re.sub(r'^\s*\S+_test\.go:\d+: ','',x)[:260] for x in l3.split('\n') if re.match(r'\s*\S+_test\.go:\d+: ',x) and 'no fast batch' in x]
if not f3 or not m3: bad.append(('legacycap-s3','names',f3))
import ast
def fails(k): return ', '.join(dict.fromkeys(x.split('/')[0] for x in ast.literal_eval(re.search(r'fail=(\[.*?\]) missing=',ctl[k][1])[1])))
d=rd(X+'drive.txt'); st=re.findall(r'== [0-9:]+ (\d)\. .*?\n(.*?)(?=== |\Z)',d,re.S); steps=[]
for n,b in st:
    s=re.search(r'allow_batched=true .*?generation=(\d+)',b); r=re.search(r'unpublished (\d+); stream holds (\d+) of (\d+), twice (\d+), in order (\w+)',b); p=re.search(r'listener readyz (\d+), dispatch healthz (\d+) readyz (\d+)',b); steps.append((n,s and s[1],r and r.groups(),p and p.groups()))
want=[('1','9','20'),('2','10','40'),('3','10','60'),('4','10','80'),('5','10','100'),('6','10','120')]
ok=len(steps)==6 and "the running listener's setting: ENVOY_STREAMS_OPERATOR_MADE=1" in d and all(x[0]==w[0] and x[1]==w[1] and x[2]==('0',w[2],w[2],'0','yes') and (x[0]=='1' or x[3]==('200','200','200')) for x,w in zip(steps,want))
if not ok: bad.append(('drive',steps))
imp={}
for k,where in(('orbit-outbox','internal/dispatch/outbox'),('orbit-nobuild','a directory with no BUILD file'),('orbit-under-bus','a package under internal/bus')):
    m=re.findall(r'orbit_imports_test\.go:\d+: ([^\n]*zz_tester_import_control\.go imports [^\n]*)',rd(Y+k+'/test.log')); imp[where]=m
    if not m and not ONLY: bad.append((k,'names no file'))
gen=lambda r:re.search(r'streamConfigGeneration = (\d+)',g('show',r+':packages/envoy/internal/bus/stream.go'))[1]
if (gen(H),gen(M))!=('10','9'): bad.append(('generations',gen(H),gen(M)))
print('BAD',bad)
if '--check' in sys.argv: sys.exit(bool(bad))
assert not bad
head=f"""For the head {H} of cybermonklabs/legion#15475 (tree {T[:8]}), against Verification v51 and spec v38, 2026-12-28. It is the first part of #12926, the pull request merged with main {M[:8]}, which holds #11820's change of the stream's file and of how a listener starts: the bus with the stream's writer, the grant, the hold's take id and the rule on orbit.go. Dispatch's outbox and its start are not in it.
"""
o={}
o['cstream-obs']=head+f"""
AT THIS HEAD:
- go test -race by name in internal/bus, on a real NATS (nats-server 2.15.4): 10 of 10 passed, none skipped, no data race. {U['rest']}.
- bazel test --config=ci of //packages/envoy/internal/bus/legacycap:legacycap_test, with nats-server 2.10.29: PASSED, uncached. {U['labels']}.
Generations: this head's streamConfigGeneration is {gen(H)}; main's is {gen(M)} at {M[:8]}.

WHAT A ROLL AND A ROLLBACK DO, with real programs, each built from its commit in that job: this head's listener, and the listener and the Dispatch of main {M[:8]}, whose generation is 9, on one natsd. Main's Dispatch ran through all six steps.
1. main's listener made ENVOY_NOTIFICATIONS: generation 9, limits retention. allow_batched was then set on by an update of the stream alone.
2. This head's listener took over: generation 10, allow_batched still on.
3. main's listener came back, as in a rollback: the stream stayed at generation 10 with allow_batched on.
4. This head's listener again: the same.
5. This head's listener with ENVOY_STREAMS_OPERATOR_MADE=1, #11820's mode in which it makes no stream: the same.
6. main's listener again after that: the same.
After each change of the listener its /readyz and Dispatch's /healthz and /readyz answered 200. After each step 20 messages were written on one issue: 120 of 120 are stored once and in order, and none stayed unpublished. The drive covers limits retention; interest retention is covered by the named tests. {U['drive']}.

NAMES, each PASS at this head, read from its own output:
- internal/bus, on nats-server 2.15.4 (10): {', '.join(roots)}
- internal/bus/legacycap, on nats-server 2.10.29 (2): TestOwningStreamHandlesTheLegacyConsumerCap, TestTheListenerServesTheStreamOnA210ServerAsAtTheBase
"""
q=lambda k:' / '.join(dict.fromkeys(ctl[k][2]))[:520]
o['cstream-nc']=f"""AT THIS HEAD, three controls, the tester's own edits as Go overlays, each failing as the check says.
1. The writer updates the stream through nats.go's legacy StreamConfig: {fails('s1')} fail: {q('s1')}
2. The writer sets allow_batched itself: {fails('s2')} fails: {q('s2')}
3. The listener fails its start where the server knows no fast batch. In process: {fails('s3')} fails: {q('s3')}. On nats-server 2.10.29, through the label with the same edit in the checkout: //packages/envoy/internal/bus/legacycap:legacycap_test FAILED (bazel exit 3), {', '.join(f3)}: {m3[0] if m3 else ''}
{U['rest']} (1, 2 and 3 in process), and {U['labels3']} (3 on 2.10.29).
"""
o['cimport-obs']=head+f"""
AT THIS HEAD: bazel test --config=ci of {RULE} in a full checkout, unedited: PASSED (TestOnlyTheBusImportsOrbit, uncached).
{U['rule']}.
"""
o['cimport-nc']="AT THIS HEAD, three planted imports of the tester's, each in a file zz_tester_import_control.go, each making the check fail (bazel exit 3) and name the file:\n"+''.join(f"- {w}: {m[0][:260]}\n" for w,m in imp.items() if m)+U['labelsA2']+'.\n'
if ONLY: o={k:v for k,v in o.items() if k.startswith('cstream')}
for k,v in o.items():
    open(f'{W}/rec/{k}-{S}.txt','w').write(v); print(k,len(v),re.findall(r'@[A-Z0-9_]+@',v))
