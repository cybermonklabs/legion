"""mkc53e.py <full head>: the four records at a head whose whole round ran there: numbers and names from arch/<8 digits>, older runs and carried controls from the dfae02ac records."""
import collections,glob,io,json,os,re,statistics as st,subprocess,sys,tarfile
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); C=W+'/trial'; H=sys.argv[1]; S=H[:8]; A=f'{W}/arch/{S}'; old=lambda n:open(f'{W}/rec/{n}-dfae02ac.txt').read()
g=lambda *a:subprocess.run(['git','-C',C,*a],capture_output=True,text=True,check=True).stdout.strip()
T,M=g('rev-parse',H+'^{tree}'),open(f'{W}/jobs/{S}/ids').read().split()[2]
def url(p):
    l=[x for x in open(f'{W}/logs/{S}-{p}.log',errors='replace') if 'stored as gs://' in x][-1]
    return re.search(r'gs://[^ ,]+artifacts.tar.gz',l)[0]+', sha256 '+re.search(r'sha256 ([0-9a-f]{64})',l)[1]
bad=[]
# every named test's own result
res=collections.defaultdict(list); races=0
for p in glob.glob(A+'/*/**/*.jsonl',recursive=True):
    part=os.path.relpath(p,A).split('/')[0]
    if part in('joinctl','mem'): continue
    for l in open(p,errors='replace'):
        races+='DATA RACE' in l
        try: e=json.loads(l)
        except ValueError: continue
        if e.get('Test') and '/' not in e['Test'] and e['Action'] in('pass','fail','skip'): res[os.path.basename(p)[:-6],e['Test']].append(e['Action'])
rows={}; pk={}
for p in ('outbox','cmd','main','bus','infra','new'):
    f=f'{W}/jobs/{S}/plan-{p}.json'
    if not os.path.exists(f): continue
    for x in json.load(open(f))['positive']:
        for t in x['roots']:
            r=res[x['label'],t]
            if not r or set(r)!={'pass'}: bad.append((x['label'],t,r))
        rows[x['label']]=sorted(x['roots']); pk[x['label']]=x['pkg']
if races: bad.append(('data races',races))
n=lambda l:len(rows[l])
# c-burst
R=collections.defaultdict(list)
ms=lambda s:round(float(s[:-2]) if s.endswith('ms') else 1000*float(s[:-1]))
for l in open(f'{W}/logs/{S}-mem.log',errors='replace'):
    m=re.match(r'(alone|group|control) \d+ (new|old|ctl) exit=(\d+) .*?T\(1\)=(\S+) T\(50\)=(\S+) T\(200\)=(\S+) T\(200\)-T\(50\)=(\S+)',l)
    if m: R[m[1],m[2]].append((int(m[3]),*[ms(m[i]) for i in range(4,8)]))
for k,want in {('alone','new'):20,('alone','old'):20,('group','new'):5,('group','old'):5,('control','ctl'):3}.items():
    v=R[k]; ok=all((x[0]!=0) if k[0]=='control' else x[0]==0 for x in v)
    if len(v)!=want or not ok: bad.append((k,len(v),[x for x in v if x[0]]))
mm=lambda k,i:f"{st.median([x[i] for x in R[k]]):.0f} ms (max {max(x[i] for x in R[k])})"
probe=re.search(r'== probes over 100 ms: disk (\d+) memory (\d+) process (\d+)',open(f'{W}/logs/{S}-mem.log',errors='replace').read())
j=glob.glob(A+'/mem/**/jitter.txt',recursive=True); worst=max([float(l.split()[2]) for l in open(j[0]) if len(l.split())>2 and l.split()[1] in('fsync','disk')],default=0) if j else 0
# logs of the labels and the roll
def lab(p,name):
    t=open(f'{W}/logs/{S}-{p}.log',errors='replace').read(); m=re.search(rf'tester: {name} exit=(\d+) want=(\d+)',t); ok=bool(m) and m[1]==m[2]=='0'
    if not ok: bad.append((p,name,m and m[0]))
lab('two','orbit-head'); lab('two','legacycap-head'); lab('label','outbox-natslive-head')
rl=re.search(r'^roll exit=(\d+).*$',open(f'{W}/logs/{S}-roll.log',errors='replace').read(),re.M); rolled=re.findall(r'pass:(Test\w+)',rl[0]) if rl else []
if not rl or rl[1]!='0' or len(set(rolled))!=3: bad.append(('roll',rl and rl[0][:200]))
ctl=[l.strip() for l in open(f'{W}/logs/{S}-joinctl.log',errors='replace') if re.match(r'(OK|BAD) ',l)]
if len(ctl)!=1 or not ctl[0].startswith('OK'): bad.append(('joinctl',ctl))
print('BAD',bad); print('counts',{k:len(v) for k,v in rows.items()}); print('controls',ctl)
if '--check' in sys.argv: sys.exit(bool(bad))
assert not bad
head=f"""For the head {H} (tree {T[:8]}), against Verification v50 and spec v38, 2026-12-28. It merges main {M[:8]}, and #15225 at a3e0cc4a, which merges to main before it, into dfae02ac, where this check passed. The one conflict was in a comment of outbox/role.go. The one new line of this change's code is ReplyPath.NextKeptMessage, which calls the client's method of that name.
EVERYTHING UNDER "AT THIS HEAD" RAN AT THIS COMMIT, by the tester, on the deployment's remote route.
"""
o={}
o['cburst-obs']=head+f"""
PASSED AT THIS HEAD: TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond, with real Postgres, a real NATS server whose file store lies on a memory file system, and the proxy's round trip of 10 ms, in turn with dfae02ac on one machine. The limits are 1 s for T(200) and 750 ms for T(200)-T(50).
- Alone, 20 rounds a side. This head: T(1) median {mm(('alone','new'),1)}, T(50) {mm(('alone','new'),2)}, T(200) {mm(('alone','new'),3)}, T(200)-T(50) {mm(('alone','new'),4)}. dfae02ac: T(1) {mm(('alone','old'),1)}, T(50) {mm(('alone','old'),2)}, T(200) {mm(('alone','old'),3)}, T(200)-T(50) {mm(('alone','old'),4)}.
- In the group of the outbox's named cases, right after its database template is built, 5 rounds a side, with -race. This head: T(200) median {mm(('group','new'),3)}. dfae02ac: {mm(('group','old'),3)}.
- No round failed on either side. The commits of 50 and of 200 went as fast batches, with every event stored once and in order.
{url('mem')}.

WHERE THE FILES LAY, AND WHY: with NATS's files on the machine's disk this test fails now and then, since a slow disk alone can take a commit of 200 past 1 s. At 550e12db 49 of 51 such rounds passed; the two that failed took 1316 ms and 1329 ms. An experiment with one binary showed the cause: on disk 4 of 41 rounds failed, in memory 0 of 40. The record at 550e12db (result 04a742d1) holds those runs, the experiment and its limits. During the rounds above the machine's disk stalled {probe[1]} times for over 100 ms, up to {worst/1000:.1f} s, and no round failed.
This check judges the 1 s limit and the round trips, here with NATS's files in memory. The whole path on real disks is c-burst-load's, after the merge.
"""
c=R['control','ctl']; sec=lambda i:', '.join(f'{x[i]/1000:.2f}' for x in c)
o['cburst-nc']=f"""Ran at this head, in memory as the observation did. The lane's window set to 1 in the test's fixture (a Go overlay; nothing else changes): the test fails on both limits, 3 of 3 rounds. T(200) = {sec(3)} s, want at most 1 s. T(200)-T(50) = {sec(4)} s, want less than 750 ms. So the fast store does not hide one round trip per event.
{url('mem')}.
"""
orb=sorted({os.path.dirname(x.split(':',1)[1]) for x in g('grep','-l','synadia-io/orbit.go',H,'--','*.go').split('\n')}); assert orb==['packages/envoy/internal/bus','packages/envoy/internal/textcheck'],orb
o['cimport-obs']=head+f"""
AT THIS HEAD: bazel test --config=ci of //packages/envoy/internal/textcheck:textcheck_orbit_imports_test in a full checkout: PASSED (TestOnlyTheBusImportsOrbit, uncached). git grep, too, finds orbit.go's import path in Go files of internal/bus and in the rule's own test alone.
One file of the checkout was edited for the run: main 6a76014a names `tools` twice in the legiond_test target of packages/daemon/cmd/legiond/BUILD.bazel, so Bazel cannot load that package, and this rule reads the Go files of every package. The second list was deleted there. No Go file was changed, and the Job checked that no other file was. The fault is main's and not this change's.
{url('two')}.
"""
assert not g('diff','--stat','dfae02ac',H,'--','packages/envoy/internal/textcheck')
o['cimport-nc']=old('cimport-nc')
o['cstream-obs']=head+f"""
AT THIS HEAD:
- go test -race by name in internal/bus, on a real NATS (nats-server 2.15.4): {n('pos-bus-stream')} of {n('pos-bus-stream')} passed, none skipped, no data race. {url('bus')}.
- bazel test --config=ci of //packages/envoy/internal/bus/legacycap:legacycap_test, with nats-server 2.10.29: PASSED, uncached. {url('two')}.
Generations: this head's streamConfigGeneration is {re.search(r'streamConfigGeneration = (\d+)',g('show',H+':packages/envoy/internal/bus/stream.go'))[1]}; main's is {re.search(r'streamConfigGeneration = (\d+)',g('show',M+':packages/envoy/internal/bus/stream.go'))[1]} at {M[:8]}, and #15225 does not change it.

"""+re.search(r'CARRIED: the drive of the real listener binaries\..*?\n\n',old('cstream-obs'),re.S)[0]+'NAMES, each PASS at this head, read from its own output:\n- internal/bus, on nats-server 2.15.4 ('+str(n('pos-bus-stream'))+'): '+', '.join(rows['pos-bus-stream'])+'\n- internal/bus/legacycap, on nats-server 2.10.29 (2): TestOwningStreamHandlesTheLegacyConsumerCap, TestTheListenerServesTheStreamOnA210ServerAsAtTheBase\n'
s=old('cstream-nc'); a="One more of my own, at 0f3a777d, whose code and test are this head's:"; assert s.count(a)==1
o['cstream-nc']=s.replace(a,"The merge of main 6a76014a and #15225 changes neither the functions they edit nor the tests they must fail. #15225 does change the bus's shared request function beneath the stream's reads, and every test named above passes on it.\nOne more of my own, at 0f3a777d:")
line=lambda t,l:f"- {t} ({n(l)}): "+', '.join(rows[l])+'\n'
def load(r):
    z=subprocess.run(['git','-C',C,'archive',r,'packages/envoy','packages/daemon'],capture_output=True,check=True).stdout; d={}
    with tarfile.open(fileobj=io.BytesIO(z)) as t:
        for m in t.getmembers():
            if m.isfile() and m.name.endswith('_test.go'):
                x=t.extractfile(m).read().decode(errors='replace')
                for q in re.finditer(r'^func (Test\w+)\(\w+ \*testing\.T\) \{\n.*?^\}',x,re.M|re.S): d[os.path.dirname(m.name).replace('packages/envoy/',''),q[1]]=q[0]
    return d
X='a3e0cc4ae06f116658b59141de76fca2502bfa50'; m,x,h=load(M),load(X),load(H)
gone=[k for k in m if k not in h]; assert not gone,gone
ran={t for (_,t),r in res.items() if set(r)=={'pass'}}|set(rolled)
ed=sorted(k for k in m if m[k]!=h[k] and x.get(k)!=h[k]); late=[k for k in ed if k[1] not in ran]; assert not late,late
def by(ks):
    d=collections.defaultdict(list)
    for p,t in ks: d[p].append(t)
    return '; '.join(f"{p} ({len(v)}): {', '.join(v)}" for p,v in sorted(d.items()))
named=n('pos-outbox-order')+n('pos-duty')+n('pos-cmd-dispatch')+sum(n(l) for l in rows if l in('pos-bus-stream','pos-bus-window','pos-natsgrant','pos-containment','pos-aws','pos-gcp'))
o['corder-obs']=head+f"""
AT THIS HEAD, read test by test, none skipped, no data race in the groups that ran with -race: the named cases of the outbox, duty, the bus and natsgrant, and the tests of #15225.
NAMED CASES: {named-1} of the {named-1} that v50 names passed, and with them this change's test of the unsubscribe request: outbox {n('pos-outbox-order')-1} and that test, bus {n('pos-bus-stream')+n('pos-bus-window')}, duty {n('pos-duty')}, cmd/dispatch {n('pos-cmd-dispatch')}, natsgrant {n('pos-natsgrant')}, containment {n('pos-containment')}, infra/aws {n('pos-aws')}, infra/gcp {n('pos-gcp')}. TestAnAPIProcessIsReadyUnderAGrantWithoutTheOutboxsInbox passed too, with two real processes. {url('outbox')}; {url('cmd')}; {url('bus')}; {url('infra')}.
MAIN'S OWN OUTBOX TESTS, for spec v38's R2, "Each fault case that the outbox's tests hold at the base still passes at the head": {n('base-outbox')} of {n('base-outbox')} passed, #15225's new ones among them; with those that the named cases above hold, that is every one of main's. main's seven outbox cases with two Dispatch processes on one database passed three times each, 21 of 21. A whole process with each pool at its floor, and main's kill test of a pending delivery, passed. {url('main')}.
WHERE #15225 MEETS THIS CHANGE: #15225 changes how the outbox reads a role's kept copies and hands them over, and those reads go on the outbox's own connection. TestAKeptCopyReachesItsHolderInOrderWhileDispatchsSharedConnectionIsCut, on Dispatch's own wiring under the enforced grant, passes, and fails with the reads on the shared connection (negative control). The {n('new-bus')} tests of the bus and {n('new-listener')} of the listener that #15225's branch adds or changes passed, with -race. {url('new')}.
THE ROLL of two real builds, main {M[:8]} and this head, in both directions, passed: an event that one build sent and did not mark is stored once after the other takes the hold. main's own roll of deliveries, TestThisReleaseSendsEachDeliveryThePreviousReleaseLeftOnce, and its roll of the NATS sign-in, TestForwardRepairTransitionThroughBrokerCallout, passed too. {url('roll')}.
nats-server 2.10.29: //packages/envoy/internal/dispatch/outbox:outbox_natslive_test passed (TestAnOldServerGetsNoFastBatchOnA210Server, uncached). {url('label')}.

"""+re.search(r'OLDER RUNS\..*?(?=NAMES, each PASS)',old('corder-obs'),re.S)[0]+'NAMES, each PASS at this head, read from its own output:\n'+line("outbox, the 78 that v50 names and this change's test of the unsubscribe request",'pos-outbox-order')+line('bus windows and reply path','pos-bus-window')+line('bus stream','pos-bus-stream')+line('cmd/dispatch','pos-cmd-dispatch')+line('natsgrant','pos-natsgrant')+line('duty','pos-duty')+line('infra/core, containment','pos-containment')+line('infra/aws','pos-aws')+line('infra/gcp','pos-gcp')+line('an api process beside a refused worker','pos-roles')+line("main's two processes, three times each",'mp-outbox')+line('each pool at its floor','ext-floor')+line("main's kill test",'meet-kill')+line("#15225's, bus",'new-bus')+line("#15225's, listener",'new-listener')+line("main's other outbox tests",'base-outbox')+f"\nMAIN'S TESTS WHOSE BODY THIS CHANGE EDITS, compared function by function between main {M[:8]}, #15225 and this head: {len(ed)}, each PASS at this head. No test of main is removed. {by(ed)}.\n"
s=old('corder-nc'); a='The functions they edit and the tests they must fail are the same at 550e12db, f43e903b and this head'; assert s.count(a)==1
o['corder-nc']=f"""One of my own ran at this head, for the join with #15225: the outbox's kept-lane reads given Dispatch's shared connection (KeptLanes = the shared client): TestAKeptCopyReachesItsHolderInOrderWhileDispatchsSharedConnectionIsCut fails, @J01@. {url('joinctl')}.
"""+s.replace(a,a.replace('f43e903b and this head','f43e903b, dfae02ac and this head'))
for k,v in o.items():
    open(f'{W}/rec/{k}-{S}.txt','w').write(v); print(k,len(v),re.findall(r'@[A-Z0-9_]+@',v))
