"""mka508.py <full head>: the four records at a508c79b: what ran there, what ran at a16adbf4 (V), whose product Go code is the same, and the records at c75a7308 (P) carried under their own commit's name."""
import collections,glob,json,os,re,subprocess,sys
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); C=W+'/trial'; H=sys.argv[1]; S=H[:8]; P='c75a7308'; V='a16adbf4'; VF='a16adbf49cc1c2260601edc925cbe91d9cfb76ba'
RES={'cburst':'8e539d14','cstream':'4e2ab659','cimport':'b98dee74','corder':'964a24f0'}
READER=open(W+f'/rec/reader-{V}.txt').read().strip() if os.path.exists(W+f'/rec/reader-{V}.txt') else '@READER@'
g=lambda *a:subprocess.run(['git','-C',C,*a],capture_output=True,text=True,check=True).stdout.strip()
T,M,VM=g('rev-parse',H+'^{tree}'),g('rev-parse',H+'^2'),g('rev-parse',VF+'^2'); assert g('rev-parse',VF+'^1').startswith(P)
gone=sorted(x for x in g('diff','--name-only',VF,H,'--','packages/envoy').split('\n') if x.endswith('.go')); assert gone==['packages/envoy/internal/dispatch/api/delivery_queued_test.go','packages/envoy/internal/dispatch/api/relay_intent_test.go','packages/envoy/internal/dispatch/outbox/prior_sends_test.go'],gone
assert g('diff','--name-only',P,H,'--','packages/envoy/internal/dispatch/outbox')=='packages/envoy/internal/dispatch/outbox/prior_sends_test.go'
for p in ('duty','store','events'): assert not g('diff','--stat',P,H,'--',f'packages/envoy/internal/dispatch/{p}'),p
assert not g('diff','--stat',P,H,'--','packages/envoy/natsgrant','packages/envoy/internal/textcheck','packages/envoy/internal/bus/stream.go')
def url(p):
    l=[x for x in open(f"{W}/logs/{S if p in('labels','late') else V}-{p}.log",errors='replace') if 'stored as gs://' in x][-1]
    return re.search(r'gs://[^ ,]+artifacts.tar.gz',l)[0]+', sha256 '+re.search(r'sha256 ([0-9a-f]{64})',l)[1]
bad=[]; res=collections.defaultdict(list); rows={}
for h,part in ((V,'bus'),(V,'cmd'),(V,'main'),(S,'late')):
    fs=[f for f in glob.glob(f'{W}/arch/{h}/{part}/**/*.jsonl',recursive=True) if part!='late' or os.path.basename(f) in('late10.jsonl','relayrow.jsonl')]
    if not fs: bad.append(('no archive',part))
    for f in fs:
        for l in open(f,errors='replace'):
            if 'DATA RACE' in l: bad.append(('race',f))
            try: e=json.loads(l)
            except ValueError: continue
            if e.get('Test') and '/' not in e['Test'] and e['Action'] in('pass','fail','skip'): res[os.path.basename(f)[:-6],e['Test']].append(e['Action'])
    for x in json.load(open(f'{W}/jobs/{h}/plan-{part}.json'))['positive']:
        rows[x['label']]=sorted(x['roots'])
        for t in x['roots']:
            if not res[x['label'],t] or set(res[x['label'],t])!={'pass'}: bad.append((x['label'],t,res[x['label'],t]))
lt=open(f'{W}/logs/{S}-labels.log',errors='replace').read() if os.path.exists(f'{W}/logs/{S}-labels.log') else ''
for n in ('orbit-head','legacycap-head','outbox-natslive-head'):
    if f'tester: {n} exit=0 want=0' not in lt: bad.append(('label',n))
rt=open(f'{W}/logs/{V}-roll-exact.log',errors='replace').read()
rl=re.search(r'^roll exit=(\d+).*$',rt,re.M); moved=re.findall(r"other build's start moved the event sequence from \d+ to \d+ \(by (\d+)\)",rt)
if not rl or rl[1]!='0' or len(set(re.findall(r'pass:(Test\w+)',rl[0])))!=4 or len(moved)!=2 or f'base build exit=0' not in rt or VM not in rt: bad.append(('roll',rl and rl[0][:200],moved))
ltj=open(f'{W}/logs/{S}-late.log',errors='replace').read() if os.path.exists(f'{W}/logs/{S}-late.log') else ''; ctl={}; cur=None
for l in ltj.split('\n'):
    m=re.match(r'(OK|BAD)\s+(\w+) (.*)',l)
    if m: cur=m[2]; ctl[cur]=(m[1],m[3],[])
    elif l.startswith('      ') and cur: ctl[cur][2].append(re.sub(r'^\S+_test\.go:\d+: ','',l.strip()))
if set(ctl)!={'late10','relayrow','c28','x03','y1'} or any(v[0]!='OK' for v in ctl.values()): bad.append(('late',{k:v[:2] for k,v in ctl.items()}))
elif len(res['late10','TestAnEarlierTakeThatLandsLateEndsTheTurn'])!=10: bad.append(('late10',res['late10','TestAnEarlierTakeThatLandsLateEndsTheTurn']))
print('BAD',bad[:12],len(bad)); print('counts',{k:len(v) for k,v in rows.items()})
if '--check' in sys.argv: sys.exit(bool(bad))
assert not bad; n=lambda k:len(rows[k])
want={'pos-bus-stream':10,'pos-bus-window':95,'pos-cmd-dispatch':20,'pos-roles':1,'edited-bus':7,'edited-cmd':2,'edited-api':1,'mp-outbox':7,'ext-floor':1,'meet-kill':1,'late10':1,'relayrow':1}; assert {k:n(k) for k in rows}==want,rows.keys()
old=lambda k:open(f'{W}/posted/{k}-{P}.txt').read() if os.path.exists(f'{W}/posted/{k}-{P}.txt') else open(f'{W}/rec/{k}-{P}.txt').read()
def carried(k):
    s=old(k)
    for a,b in (('AT THIS HEAD',f'AT {P}'),('RAN AT THIS HEAD',f'RAN AT {P}'),('THAT THIS HEAD REPAIRS',f'THAT {P} REPAIRS'),("this head's",f"{P}'s"),('this head',P),('ran here',f'ran at {P}')): s=s.replace(a,b)
    assert 'this head' not in s.lower(),re.findall(r'.{30}this head.{20}',s,re.I); return s
head=f"""For the head {H} (tree {T[:8]}), against Verification v50 and spec v38, 2026-12-28. The last head with a record is c75a7308, where this check passed (result %s). Since then: a16adbf4, a merge of main {VM[:8]}, by hand only .dispatch/architecture/dispatch-outbox.md, now main's file; two commits of tests; and a merge of main {M[:8]} without a conflict. From a16adbf4 to this head no product Go file changes, only three test files of ours and build files, so what ran at a16adbf4 holds here.
From c75a7308 on, main changes no file of internal/dispatch/outbox, duty, store or events, of natsgrant, or of the stream's writer (bus/stream.go). It does change the bus's session consumers, the listener, cmd/dispatch/startup_delivery.go and parts of the API, so what rests on those ran again, at a16adbf4.
{READER}
"""
o={}
o['cburst-obs']=head%RES['cburst']+f"""
CARRIED FROM c75a7308, and through it from 504525e2: the pod test and its 50 rounds. Neither the outbox nor what the bus uses for a fast batch or a single publish changes since. The record there, in full:

"""+carried('cburst-obs')
o['cburst-nc']=f"Carried from c75a7308 (result {RES['cburst']}), for the observation's reason. "+carried('cburst-nc')
o['cimport-obs']=head%RES['cimport']+f"""
AT THIS HEAD: bazel test --config=ci of //packages/envoy/internal/textcheck:textcheck_orbit_imports_test in a full checkout, unedited: PASSED (TestOnlyTheBusImportsOrbit, uncached).
{url('labels')}.
"""
o['cimport-nc']=old('cimport-nc')
gen=lambda r:re.search(r'streamConfigGeneration = (\d+)',g('show',r+':packages/envoy/internal/bus/stream.go'))[1]
s=old('cstream-obs'); drive=re.search(r'CARRIED: the drive of the real listener binaries\..*?\n\n',s,re.S)[0]
o['cstream-obs']=head%RES['cstream']+f"""
- AT a16adbf4: go test -race by name in internal/bus, on a real NATS (nats-server 2.15.4): {n('pos-bus-stream')} of {n('pos-bus-stream')} passed, none skipped, no data race. {url('bus')}.
- AT THIS HEAD: bazel test --config=ci of //packages/envoy/internal/bus/legacycap:legacycap_test, with nats-server 2.10.29: PASSED, uncached. {url('labels')}.
Generations: this head's streamConfigGeneration is {gen(H)}; main's is {gen(M)} at {M[:8]}.

{drive}NAMES, each PASS, read from its own output:
- internal/bus, at a16adbf4, on nats-server 2.15.4 ({n('pos-bus-stream')}): {', '.join(rows['pos-bus-stream'])}
- internal/bus/legacycap, at this head, on nats-server 2.10.29 (2): TestOwningStreamHandlesTheLegacyConsumerCap, TestTheListenerServesTheStreamOnA210ServerAsAtTheBase
"""
o['cstream-nc']=f"Carried from c75a7308 (result {RES['cstream']}): bus/stream.go, which these controls edit, does not change since, nor do the tests they must fail. "+carried('cstream-nc')
import ast
fl=lambda k:', '.join(x for x in ast.literal_eval(re.search(r'fail=(\[.*?\]) missing=',ctl[k][1])[1]) if '/' not in x)+' fail'
line=lambda t,k:f"- {t} ({n(k)}): "+', '.join(rows[k])+'\n'
o['corder-obs']=head%RES['corder']+f"""
RAN AT THIS HEAD: TestAnEarlierTakeThatLandsLateEndsTheTurn, a named case whose text changes here: the turn now runs under the second take and the hold's row gets the first take's id, where it wrote a later take before. It still shows that such a turn ends as lost with nothing sent, and that the next outbox sends the events alone. 10 of 10 passed, with -race. {url('late')}.
RAN AT a16adbf4, read test by test, none skipped, with -race: {n('pos-bus-stream')+n('pos-bus-window')+n('pos-cmd-dispatch')} of the 303 cases that v50 names, all passed: bus {n('pos-bus-stream')+n('pos-bus-window')} and cmd/dispatch {n('pos-cmd-dispatch')}. TestAnAPIProcessIsReadyUnderAGrantWithoutTheOutboxsInbox passed too, with two real processes, and the {n('edited-bus')+n('edited-cmd')+n('edited-api')} tests of main in these packages whose body this change edits. {url('bus')}; {url('cmd')}.
nats-server 2.10.29: //packages/envoy/internal/dispatch/outbox:outbox_natslive_test passed (TestAnOldServerGetsNoFastBatchOnA210Server, uncached), at this head. {url('labels')}.
WHOLE PROCESSES AT a16adbf4, since both start the cmd/dispatch server, which main's part changes: main's seven outbox cases with two Dispatch processes on one database passed three times each, 21 of 21; a whole process with each pool at its floor, and main's kill test of a pending delivery, passed. {url('main')}.
THE ROLL AT a16adbf4, main {VM[:8]} and a16adbf4, both ways: an event that one build sent and did not mark is stored once after the other takes the hold; main's own two rolls passed; and a start that raises the event ids (#14549, by {int(moved[0]):,} and by {int(moved[1]):,}) while the other build sends loses, repeats and reorders nothing. {url('roll-exact')}.
CARRIED FROM c75a7308 AND THE COMMITS ITS RECORD NAMES: the other {302-n('pos-bus-stream')-n('pos-bus-window')-n('pos-cmd-dispatch')} named cases (outbox 77, with the one above 78; duty 90, natsgrant 3, containment 2, infra/aws 3, infra/gcp 2), main's own outbox tests in process, the stop during a handover, the second pair of the roll and every planted fault.

NAMES, each PASS, read from its own output, at a16adbf4 but for the first:
"""+line('outbox, ten times','late10')+line('bus windows and reply path','pos-bus-window')+line('bus stream','pos-bus-stream')+line('cmd/dispatch','pos-cmd-dispatch')+line('an api process beside a refused worker','pos-roles')+line("main's two processes, three times each",'mp-outbox')+line('each pool at its floor','ext-floor')+line("main's kill test",'meet-kill')+line("main's edited tests, bus",'edited-bus')+line("main's edited tests, cmd/dispatch",'edited-cmd')+line("main's edited test, dispatch/api",'edited-api')+"""
THE RECORD AT c75a7308 (result 964a24f0), in full, with the names of the carried cases:

"""+carried('corder-obs')
o['corder-nc']=f"Carried from c75a7308 (result {RES['corder']}): of the functions these faults edit and the tests they must fail, none changes since but the late-take case, compared function by function.\nAT THIS HEAD, the two faults that rest on that case, each a Go overlay, each caught:\n- (28), the record and the read compare the process and not the take: {fl('c28')}: {' / '.join(dict.fromkeys(ctl['c28'][2]))[:420]}\n- x03, of the tester's own, the read goes on although it found the hold's row another take's: {fl('x03')}: {' / '.join(dict.fromkeys(ctl['x03'][2]))[:420]}\n{url('late')}.\n\n"+carried('corder-nc')
for k,v in o.items():
    open(f'{W}/rec/{k}-{S}.txt','w').write(v); print(k,len(v),re.findall(r'@[A-Z0-9_]+@',v))
