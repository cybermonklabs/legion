"""mknext.py <full head>: the four records at the repaired head: outbox, duty, cmd/dispatch, main's outbox tests and the planted faults of the repair ran there, the rest is carried from c53e09a1: numbers and names from arch/<8 digits>, older runs and carried controls from the dfae02ac records."""
import collections,glob,io,json,os,re,statistics as st,subprocess,sys,tarfile
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); C=W+'/trial'; H=sys.argv[1]; S='88a0d00b'; HS=H[:8]; B='c53e09a1'; HERE=('outbox','cmd','main','fix'); sp=lambda p:S if p in HERE else B; old=lambda n:open(f'{W}/rec/{n}-dfae02ac.txt').read()
g=lambda *a:subprocess.run(['git','-C',C,*a],capture_output=True,text=True,check=True).stdout.strip()
T,M=g('rev-parse',H+'^{tree}'),'6a76014a3c4403e78700641ac699b389d982b8ed'
def url(p):
    l=[x for x in open(f'{W}/logs/{sp(p)}-{p}.log',errors='replace') if 'stored as gs://' in x][-1]
    return re.search(r'gs://[^ ,]+artifacts.tar.gz',l)[0]+', sha256 '+re.search(r'sha256 ([0-9a-f]{64})',l)[1]
bad=[]
# every named test's own result
res=collections.defaultdict(list); races=0
for part in ('outbox','cmd','main','bus','infra','new'):
  for p in glob.glob(f'{W}/arch/{sp(part)}/{part}/**/*.jsonl',recursive=True):
    for l in open(p,errors='replace'):
        races+='DATA RACE' in l
        try: e=json.loads(l)
        except ValueError: continue
        if e.get('Test') and '/' not in e['Test'] and e['Action'] in('pass','fail','skip'): res[os.path.basename(p)[:-6],e['Test']].append(e['Action'])
rows={}; pk={}
for p in ('outbox','cmd','main','bus','infra','new'):
    f=f'{W}/jobs/{sp(p)}/plan-{p}.json'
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
for l in open(f'{W}/logs/{B}-mem.log',errors='replace'):
    m=re.match(r'(alone|group|control) \d+ (new|old|ctl) exit=(\d+) .*?T\(1\)=(\S+) T\(50\)=(\S+) T\(200\)=(\S+) T\(200\)-T\(50\)=(\S+)',l)
    if m: R[m[1],m[2]].append((int(m[3]),*[ms(m[i]) for i in range(4,8)]))
for k,want in {('alone','new'):20,('alone','old'):20,('group','new'):5,('group','old'):5,('control','ctl'):3}.items():
    v=R[k]; ok=all((x[0]!=0) if k[0]=='control' else x[0]==0 for x in v)
    if len(v)!=want or not ok: bad.append((k,len(v),[x for x in v if x[0]]))
mm=lambda k,i:f"{st.median([x[i] for x in R[k]]):.0f} ms (max {max(x[i] for x in R[k])})"
probe=re.search(r'== probes over 100 ms: disk (\d+) memory (\d+) process (\d+)',open(f'{W}/logs/{B}-mem.log',errors='replace').read())
j=glob.glob(f'{W}/arch/{B}/mem/**/jitter.txt',recursive=True); worst=max([float(l.split()[2]) for l in open(j[0]) if len(l.split())>2 and l.split()[1] in('fsync','disk')],default=0) if j else 0
# logs of the labels and the roll
def lab(p,name):
    t=open(f'{W}/logs/{sp(p)}-{p}.log',errors='replace').read(); m=re.search(rf'tester: {name} exit=(\d+) want=(\d+)',t); ok=bool(m) and m[1]==m[2]=='0'
    if not ok: bad.append((p,name,m and m[0]))
lab('two','orbit-head'); lab('two','legacycap-head'); lab('label','outbox-natslive-head')
rl=re.search(r'^roll exit=(\d+).*$',open(f'{W}/logs/{B}-roll.log',errors='replace').read(),re.M); rolled=re.findall(r'pass:(Test\w+)',rl[0]) if rl else []
if not rl or rl[1]!='0' or len(set(rolled))!=3: bad.append(('roll',rl and rl[0][:200]))
fx=open(f'{W}/logs/{S}-fix.log',errors='replace').read().split('\n'); ctl={}; cur=None
for l in fx:
    m=re.match(r'(OK|BAD)\s+(\w+) (.*)',l)
    if m: cur=m[2]; ctl[cur]=(m[1],m[3],[]); continue
    if l.startswith('      ') and cur: ctl[cur][2].append(l.strip())
    elif not l.startswith(' '): cur=None
if set(ctl)!={'z0','z1','k1','k2','k3','k4','j01'} or any(v[0]!='OK' for v in ctl.values()): bad.append(('fix',{k:v[:2] for k,v in ctl.items()}))
z=[json.loads(l) for f in glob.glob(f'{W}/arch/{S}/fix/**/z0.jsonl',recursive=True) for l in open(f,errors='replace') if l.startswith('{')]
zp=[e['Test'] for e in z if e.get('Action')=='pass' and '/' in e.get('Test','')]; zr=sum('DATA RACE' in (e.get('Output') or '') for e in z)
if len(zp)!=10 or zr: bad.append(('z0',len(zp),zr))
assert g('diff','--name-only','88a0d00b',H)=='packages/daemon/cmd/legiond/BUILD.bazel'
print('BAD',bad); print('counts',{k:len(v) for k,v in rows.items()}); print('controls',{k:(v[0],v[1][:160],v[2][:3]) for k,v in ctl.items()})
if '--check' in sys.argv: sys.exit(bool(bad))
assert not bad
head=f"""For the head {H} (tree {T[:8]}), against Verification v50 and spec v38, 2026-12-28. It is two commits on c53e09a1, which merges main 6a76014a, and #15225 at a3e0cc4a, into dfae02ac, where this check passed: 88a0d00b, the repair of a stop during a role's handover, and #15288's repair of packages/daemon/cmd/legiond/BUILD.bazel, four lines of a build file that keep Bazel from loading main. All runs are the tester's, on the deployment's remote route.
"""
CARRY="""RAN AT c53e09a1, CARRIED TO THIS HEAD. Of the two commits between them, the repair changes two functions of internal/dispatch/outbox, handOverKept (role.go) and judgeSend (send_answer.go), and two of its test files; the other changes that build file alone. """
o={}
o['cburst-obs']=head+CARRY+f"""Neither function is on the path of a lane's topic sends, which this check measures.

PASSED AT c53e09a1: TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond, with real Postgres, a real NATS server whose file store lies on a memory file system, and the proxy's round trip of 10 ms, in turn with dfae02ac on one machine. The limits are 1 s for T(200) and 750 ms for T(200)-T(50).
- Alone, 20 rounds a side. c53e09a1: T(1) median {mm(('alone','new'),1)}, T(50) {mm(('alone','new'),2)}, T(200) {mm(('alone','new'),3)}, T(200)-T(50) {mm(('alone','new'),4)}. dfae02ac: T(1) {mm(('alone','old'),1)}, T(50) {mm(('alone','old'),2)}, T(200) {mm(('alone','old'),3)}, T(200)-T(50) {mm(('alone','old'),4)}.
- In the group of the outbox's named cases, right after its database template is built, 5 rounds a side, with -race. c53e09a1: T(200) median {mm(('group','new'),3)}. dfae02ac: {mm(('group','old'),3)}.
- No round failed on either side. The commits of 50 and of 200 went as fast batches, with every event stored once and in order.
{url('mem')}.

WHERE THE FILES LAY, AND WHY: with NATS's files on the machine's disk this test fails now and then, since a slow disk alone can take a commit of 200 past 1 s. At 550e12db 49 of 51 such rounds passed; the two that failed took 1316 ms and 1329 ms. An experiment with one binary showed the cause: on disk 4 of 41 rounds failed, in memory 0 of 40. The record at 550e12db (result 04a742d1) holds those runs, the experiment and its limits. During the rounds above the machine's disk stalled {probe[1]} times for over 100 ms, up to {worst/1000:.1f} s, and no round failed.
This check judges the 1 s limit and the round trips, here with NATS's files in memory. The whole path on real disks is c-burst-load's, after the merge.
"""
c=R['control','ctl']; sec=lambda i:', '.join(f'{x[i]/1000:.2f}' for x in c)
o['cburst-nc']=f"""Ran at c53e09a1, in memory as the observation did, and carried with it. The lane's window set to 1 in the test's fixture (a Go overlay; nothing else changes): the test fails on both limits, 3 of 3 rounds. T(200) = {sec(3)} s, want at most 1 s. T(200)-T(50) = {sec(4)} s, want less than 750 ms. So the fast store does not hide one round trip per event.
{url('mem')}.
"""
orb=sorted({os.path.dirname(x.split(':',1)[1]) for x in g('grep','-l','synadia-io/orbit.go',H,'--','*.go').split('\n')}); assert orb==['packages/envoy/internal/bus','packages/envoy/internal/textcheck'],orb
o['cimport-obs']=head+CARRY+f"""None of them imports orbit.go, and at this head git grep finds its import path in Go files of internal/bus and in the rule's own test alone.

AT c53e09a1: bazel test --config=ci of //packages/envoy/internal/textcheck:textcheck_orbit_imports_test in a full checkout: PASSED (TestOnlyTheBusImportsOrbit, uncached).
One file of the checkout was edited for the run, as this head now has it: at c53e09a1, as on main 6a76014a, packages/daemon/cmd/legiond/BUILD.bazel names `tools` twice in legiond_test, so Bazel cannot load that package, and this rule reads the Go files of every package. The second list was deleted. The file was then the same as this head's, byte for byte, and the Job checked that no other file was changed.
{url('two')}.
"""
assert not g('diff','--stat','dfae02ac',H,'--','packages/envoy/internal/textcheck')
o['cimport-nc']=old('cimport-nc')
o['cstream-obs']=head+CARRY+f"""Nothing in internal/bus or cmd/listener changes.

AT c53e09a1:
- go test -race by name in internal/bus, on a real NATS (nats-server 2.15.4): {n('pos-bus-stream')} of {n('pos-bus-stream')} passed, none skipped, no data race. {url('bus')}.
- bazel test --config=ci of //packages/envoy/internal/bus/legacycap:legacycap_test, with nats-server 2.10.29: PASSED, uncached. {url('two')}.
Generations: this head's streamConfigGeneration is {re.search(r'streamConfigGeneration = (\d+)',g('show',H+':packages/envoy/internal/bus/stream.go'))[1]}; main's is {re.search(r'streamConfigGeneration = (\d+)',g('show',M+':packages/envoy/internal/bus/stream.go'))[1]} at {M[:8]}, and #15225 does not change it.

"""+re.search(r'CARRIED: the drive of the real listener binaries\..*?\n\n',old('cstream-obs'),re.S)[0]+'NAMES, each PASS at c53e09a1, read from its own output:\n- internal/bus, on nats-server 2.15.4 ('+str(n('pos-bus-stream'))+'): '+', '.join(rows['pos-bus-stream'])+'\n- internal/bus/legacycap, on nats-server 2.10.29 (2): TestOwningStreamHandlesTheLegacyConsumerCap, TestTheListenerServesTheStreamOnA210ServerAsAtTheBase\n'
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
eh=[k for k in ed if any(t==k[1] and set(r)=={'pass'} for (l,t),r in res.items() if l in('pos-outbox-order','pos-duty','pos-cmd-dispatch','pos-roles','base-outbox','mp-outbox','ext-floor','meet-kill'))]; ec=[k for k in ed if k not in eh]
def by(ks):
    d=collections.defaultdict(list)
    for p,t in ks: d[p].append(t)
    return '; '.join(f"{p} ({len(v)}): {', '.join(v)}" for p,v in sorted(d.items()))
named=n('pos-outbox-order')+n('pos-duty')+n('pos-cmd-dispatch')+sum(n(l) for l in rows if l in('pos-bus-stream','pos-bus-window','pos-natsgrant','pos-containment','pos-aws','pos-gcp'))
oursn=n('pos-outbox-order')-78; assert oursn==2,oursn
o['corder-obs']=head+f"""88a0d00b repairs a fault that no case and no planted fault of v50 showed, found by the reviewer: a stop of the outbox while a kept copy was being handed over to the role's new holder. handOverKept answered nil for a handover that the stop had cut, so the event was marked published, and the holder could get the next event before it. At c53e09a1 that happened at every such stop, 20,000 of 20,000 in process, since the stop's own code (stop_pass.go) waits for that answer. The heads 0fcddb6c, 550e12db and dfae02ac, where this check was recorded as a pass, have the same code. main 6a76014a has it too, rarely: 23 of 60,000, and every time where its loop settles another owner as the stop comes. The earlier passes of this check did not look there.

AT 88a0d00b, whose Go code is this head's in every file, read test by test, none skipped, no data race in the groups that ran with -race (the named cases of the outbox and duty, and the case below).
A STOP DURING A HANDOVER, a case of the tester's own on Dispatch's own wiring, with real Postgres and NATS under the enforced grant and two processes: the first is stopped while its handover is held, once at the lane's read and once at the forward to the holder, with the owner's next event already written. The second takes the hold, and the holder is sent the kept event and then the next one, once each. The forward that was held is then let through late, and a third event follows: the stream and the holder have each event once and in order. 10 of 10 passed (5 of each), with -race. With the repair taken out, the holder is sent event 2 alone (negative control). {url('fix')}.
LIMIT, by reading and not by a run: where a read of the handover fails and the connection still answers, the outbox warns and marks the event published, and the kept copy waits for the listener. main does so too, and says so beside handOverKept. A grant of the reply inbox that is withdrawn between the keep's answer and those reads is a new way to such a failed read.
NAMED CASES of the outbox (78, and this change's two others), duty ({n('pos-duty')}) and cmd/dispatch ({n('pos-cmd-dispatch')}) passed. TestAStoppedPassSettlesEachSendByWhatCameBeforeTheStop has eight new cases of a stop, a deadline and a shut reply path during a handover. TestAnAPIProcessIsReadyUnderAGrantWithoutTheOutboxsInbox passed too, with two real processes. {url('outbox')}; {url('cmd')}.
MAIN'S OWN OUTBOX TESTS, for spec v38's R2, "Each fault case that the outbox's tests hold at the base still passes at the head": {n('base-outbox')} of {n('base-outbox')} passed, #15225's new ones among them; with those that the named cases above hold, that is every one of main's. main's seven outbox cases with two Dispatch processes on one database passed three times each, 21 of 21. A whole process with each pool at its floor, and main's kill test of a pending delivery, passed. {url('main')}.

AT c53e09a1, CARRIED: the repair changes nothing that these run, but for the outbox inside the roll's own programs and in the 2.10.29 case. There its two functions act only in a role's handover and in the fallback and expiry passes, and neither run cuts one of those by a stop. An independent reader followed their callers and found no carried result that they can change.
NAMED CASES of the bus ({n('pos-bus-stream')+n('pos-bus-window')}), natsgrant ({n('pos-natsgrant')}), containment ({n('pos-containment')}), infra/aws ({n('pos-aws')}) and infra/gcp ({n('pos-gcp')}) passed: with those above, 303 of the 303 that v50 names. {url('bus')}; {url('infra')}.
WHERE #15225 MEETS THIS CHANGE: the {n('new-bus')} tests of the bus and {n('new-listener')} of the listener that #15225's branch adds or changes passed, with -race. {url('new')}.
THE ROLL of two real builds, main {M[:8]} and c53e09a1, in both directions, passed: an event that one build sent and did not mark is stored once after the other takes the hold. main's own roll of deliveries, TestThisReleaseSendsEachDeliveryThePreviousReleaseLeftOnce, and its roll of the NATS sign-in, TestForwardRepairTransitionThroughBrokerCallout, passed too. {url('roll')}.
nats-server 2.10.29: //packages/envoy/internal/dispatch/outbox:outbox_natslive_test passed (TestAnOldServerGetsNoFastBatchOnA210Server, uncached). {url('label')}.

"""+re.search(r'OLDER RUNS\..*?(?=NAMES, each PASS)',old('corder-obs'),re.S)[0]+'NAMES, each PASS at 88a0d00b, read from its own output:\n'+line("outbox, the 78 that v50 names and this change's two others",'pos-outbox-order')+line('cmd/dispatch','pos-cmd-dispatch')+line('duty','pos-duty')+line('an api process beside a refused worker','pos-roles')+line("main's two processes, three times each",'mp-outbox')+line('each pool at its floor','ext-floor')+line("main's kill test",'meet-kill')+line("main's other outbox tests",'base-outbox')+'NAMES, each PASS at c53e09a1, read from its own output:\n'+line('bus windows and reply path','pos-bus-window')+line('bus stream','pos-bus-stream')+line('natsgrant','pos-natsgrant')+line('infra/core, containment','pos-containment')+line('infra/aws','pos-aws')+line('infra/gcp','pos-gcp')+line("#15225's, bus",'new-bus')+line("#15225's, listener",'new-listener')+f"\nMAIN'S TESTS WHOSE BODY THIS CHANGE EDITS, compared function by function between main {M[:8]}, #15225 and this head: {len(ed)}. No test of main is removed.\n- {len(eh)} passed at 88a0d00b: {by(eh)}.\n- {len(ec)} passed at c53e09a1, and the repair changes nothing that they run: {by(ec)}.\n"
s=old('corder-nc'); a='The functions they edit and the tests they must fail are the same at 550e12db, f43e903b and this head'; assert s.count(a)==1
import ast
q=lambda k:' / '.join(dict.fromkeys(re.sub(r'^\S+_test\.go:\d+: ','',x) for x in ctl[k][2]))[:700]
def cases(k):
    f=[x.split('/',1)[1].replace('_',' ') for x in ast.literal_eval(re.search(r'fail=(\[.*?\]) missing=',ctl[k][1])[1]) if '/' in x]; return f'{len(f)} case{"s"*(len(f)>1)}, '+'; '.join('"'+x+'"' for x in f)
o['corder-nc']=f"""THE REPAIR OF THE STOP, at 88a0d00b, whose Go code is this head's. Each fault is a Go overlay, and each made its test fail. In the first four the keep settles in state 1 (reached), want 4 (lost):
- The repair taken out (a cut handover answers nil again), TestAStoppedPassSettlesEachSendByWhatCameBeforeTheStop: {cases('k1')}.
- The repair in the stop's own code alone (stopPass gives a keep back, the source still answers nil), the same test: {cases('k2')}.
- The stop looked at before the handover's probe and not after it: {cases('k3')}.
- The refusals of the hold's deadline and of the shut reply path left out: {cases('k4')}.
- The repair taken out, the tester's own case on Dispatch's wiring, both ways: {q('z1')}. Event 1 was marked published, and the outbox never sent it to the holder.
And for the join with #15225, the outbox's kept-lane reads given Dispatch's shared connection, TestAKeptCopyReachesItsHolderInOrderWhileDispatchsSharedConnectionIsCut: {q('j01')}.
{url('fix')}.

"""+s.replace(a,a.replace('f43e903b and this head','f43e903b, dfae02ac, c53e09a1, 88a0d00b and this head'))
for k,v in o.items():
    open(f'{W}/rec/{k}-{HS}.txt','w').write(v); print(k,len(v),re.findall(r'@[A-Z0-9_]+@',v))
