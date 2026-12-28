"""mknext.py <full head>: the four records at the head of the wake repair: what ran there from arch/<8 digits>, what is carried from arch/504525e2 (P) and, the second pair of the roll, from efd4ff17 (E)."""
import collections,glob,io,json,os,re,statistics as st,subprocess,sys,tarfile
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); C=W+'/trial'; H=sys.argv[1]; S=HS=H[:8]; P=B='504525e2'; E='efd4ff17'; JOB={'cmd':'rest','bus':'rest','infra':'rest','two':'labels','label':'labels','fix':'faults'}; sp=lambda p:P if p in('bus','infra','mem') else E if p=='roll-before14549' else S; OLD=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); old=lambda n:open(f'{W}/rec/{n}-dfae02ac.txt').read()
def LOG(h,part):
    b=[f'{W}/{d}/{h}-{part}.log' for d in ('logs2','logs')]; h=[x for x in b if os.path.exists(x) and 'stored as gs://' in open(x,errors='replace').read()]; return (h or b[1:])[0]
g=lambda *a:subprocess.run(['git','-C',C,*a],capture_output=True,text=True,check=True).stdout.strip()
T,M=g('rev-parse',H+'^{tree}'),open(f'{W}/jobs/{H[:8]}/ids').read().split()[2]
def url(p,at=None):
    l=[x for x in open(LOG(at or sp(p),JOB.get(p,p)),errors='replace') if 'stored as gs://' in x][-1]
    return re.search(r'gs://[^ ,]+artifacts.tar.gz',l)[0]+', sha256 '+re.search(r'sha256 ([0-9a-f]{64})',l)[1]
bad=[]
# every named test's own result
res=collections.defaultdict(list); races=0
CARRIED=('pos-bus-stream','pos-bus-window','pos-natsgrant','pos-containment','pos-aws','pos-gcp','edited-bus','edited-natsgrant','edited-gcp')
SRC=[(S,'outbox',None),(S,'rest',None),(S,'main',None),(P,'rest',CARRIED)]
for h,part,only in SRC:
  fs=glob.glob(f'{W}/arch/{h}/{part}/**/*.jsonl',recursive=True)
  if not fs: bad.append(('no archive',h,part))
  for p in fs:
    if only and os.path.basename(p)[:-6] not in only: continue
    for l in open(p,errors='replace'):
        races+='DATA RACE' in l
        try: e=json.loads(l)
        except ValueError: continue
        if e.get('Test') and '/' not in e['Test'] and e['Action'] in('pass','fail','skip'): res[h,os.path.basename(p)[:-6],e['Test']].append(e['Action'])
rows={}; pk={}; at={}
for h,p,only in SRC:
    for x in json.load(open(f'{W}/jobs/{h}/plan-{p}.json'))['positive']:
        if only and x['label'] not in only: continue
        assert x['label'] not in rows,x['label']
        for t in x['roots']:
            r=res[h,x['label'],t]
            if not r or set(r)!={'pass'}: bad.append((h,x['label'],t,r))
        rows[x['label']]=sorted(x['roots']); pk[x['label']]=x['pkg']; at[x['label']]=h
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
one_run=[]
for f in glob.glob(f'{W}/arch/{S}/outbox/**/pos-outbox-order.jsonl',recursive=True):
    for l in open(f,errors='replace'):
        m=re.search(r'lane_window_test\.go:\d+: T\((1|50|200)\)=(\S+) lane_window=200',l)
        if m: one_run.append((m[1],ms(m[2].split('\\')[0])))
if [x[0] for x in one_run]!=['1','50','200']: bad.append(('c-burst at the head',one_run))
# logs of the labels and the roll
def lab(p,name):
    t=open(LOG(sp(p),JOB.get(p,p)),errors='replace').read(); m=re.search(rf'tester: {name} exit=(\d+) want=(\d+)',t); ok=bool(m) and m[1]==m[2]=='0'
    if not ok: bad.append((p,name,m and m[0]))
lab('two','orbit-head'); lab('two','legacycap-head'); lab('label','outbox-natslive-head')
rolled=[]; moved={}
ROLLS=((S,'roll-exact'),(E,'roll-before14549'))
for h,part in ROLLS:
    t=open(f'{W}/logs/{h}-{part}.log',errors='replace').read(); rl=re.search(r'^roll exit=(\d+).*$',t,re.M); got=re.findall(r'pass:(Test\w+)',rl[0]) if rl else []; rolled+=got; moved[part]=re.findall(r"other build's start moved the event sequence from (\d+) to (\d+) \(by (\d+)\)",t)
    if not rl or rl[1]!='0' or len(set(got))!=4 or len(moved[part])!=2: bad.append((h,part,rl and rl[0][:260],moved[part]))
ctl={}
for h,part,k0 in ((P,'faults','faults'),(P,'res','res'),(S,'faults','wake')):
    cur=None
    for l in open(LOG(h,part),errors='replace').read().split('\n'):
        m=re.match(r'(OK|BAD)\s+(\w+) (.*)',l)
        if m:
            cur=(k0,m[2]); ctl[cur]=(m[1],m[3],[]); continue
        if l.startswith('      ') and cur: ctl[cur][2].append(l.strip())
        elif not l.startswith(' '): cur=None
want={('faults',k) for k in('z0','z1','k1','k2','k3','k4','j01','c22','x01')}|{('res',k) for k in('r1','r2')}|{('wake',k) for k in('wake10','z0','w1','w2')}
W2=ctl.get(('wake','w2'),('?','',[])); W2CAUGHT=W2[0]=='OK'; W2MISSED='rc=0' in W2[1] and 'fail=[]' in W2[1]
if not (W2CAUGHT or W2MISSED): bad.append(('w2',W2))
if set(ctl)!=want or any(v[0]!='OK' for k,v in ctl.items() if k!=('wake','w2')): bad.append(('faults',sorted(want-set(ctl)),{k:v[:2] for k,v in ctl.items() if v[0]!='OK'}))
z=[json.loads(l) for f in glob.glob(f'{W}/arch/{S}/faults/**/z0.jsonl',recursive=True) for l in open(f,errors='replace') if l.startswith('{')]
zp=[e['Test'] for e in z if e.get('Action')=='pass' and '/' in e.get('Test','')]; zr=sum('DATA RACE' in (e.get('Output') or '') for e in z)
if len(zp)!=10 or zr: bad.append(('z0',len(zp),zr))
wk=[json.loads(l) for f in glob.glob(f'{W}/arch/{S}/faults/**/wake10.jsonl',recursive=True) for l in open(f,errors='replace') if l.startswith('{')]
if sum(e.get('Action')=='pass' and bool(e.get('Test')) for e in wk)!=10 or any('DATA RACE' in (e.get('Output') or '') for e in wk): bad.append(('wake10',len(wk)))
print('BAD',bad); print('counts',{k:len(v) for k,v in rows.items()}); print('faults',{k:(v[0],v[1][:200],v[2][:2]) for k,v in ctl.items()}); print('moved',moved)
if '--check' in sys.argv: sys.exit(bool(bad))
assert not bad
head=f"""For the head {H} (tree {T[:8]}), against Verification v50 and spec v38, 2026-12-28. It is 504525e2 and two commits. ce0745fb repairs the outbox's wake at a change of its NATS connection (outbox/lease.go: wakeOnConnectionChange and its call in Run, with one test). The other merges main {M[:8]} without a conflict; main's part changes no file of internal/dispatch/outbox, internal/bus, internal/dispatch/duty, natsgrant or infra.
504525e2 has no record: INFRA-9586's reviewer found the lost wake there while the tester's round ran, and none of the tester's cases had seen it. That round ended with every case passed. What is carried below comes from it, each part with its reason. An independent reader (CarryC75a) read the diff against each carried part and the repair itself, and found that every carry holds but the planted faults of the stop, whose files it did not have; the tester then compared those files byte for byte with the ones run at 504525e2, and they are the same.
"""
o={}
o['cburst-obs']=head+f"""
AT THIS HEAD, once, among the outbox's named cases with -race and NATS's files in memory: TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond passed. T(1) = {one_run[0][1]} ms, T(50) = {one_run[1][1]} ms, T(200) = {one_run[2][1]} ms. {url('outbox')}.

CARRIED FROM 504525e2: the rounds below. The one change to the outbox since acts only when its NATS connection changes, and this test's connection does not change after its start. The same test passed there, with real Postgres, a real NATS server whose file store lies on a memory file system, and the proxy's round trip of 10 ms, in turn with b7d50adb on one machine. The limits are 1 s for T(200) and 750 ms for T(200)-T(50).
- Alone, 20 rounds a side. 504525e2: T(1) median {mm(('alone','new'),1)}, T(50) {mm(('alone','new'),2)}, T(200) {mm(('alone','new'),3)}, T(200)-T(50) {mm(('alone','new'),4)}. b7d50adb: T(1) {mm(('alone','old'),1)}, T(50) {mm(('alone','old'),2)}, T(200) {mm(('alone','old'),3)}, T(200)-T(50) {mm(('alone','old'),4)}.
- In the group of the outbox's named cases, right after its database template is built, 5 rounds a side, with -race. 504525e2: T(200) median {mm(('group','new'),3)}. b7d50adb: {mm(('group','old'),3)}.
- No round failed on either side. The commits of 50 and of 200 went as fast batches, with every event stored once and in order.
{url('mem')}.

WHERE THE FILES LAY, AND WHY: with NATS's files on the machine's disk this test fails now and then, since a slow disk alone can take a commit of 200 past 1 s. At 550e12db 49 of 51 such rounds passed; the two that failed took 1316 ms and 1329 ms. An experiment with one binary showed the cause: on disk 4 of 41 rounds failed, in memory 0 of 40. The record at 550e12db (result 04a742d1) holds those runs, the experiment and its limits. During the rounds above the machine's disk stalled {probe[1]} times for over 100 ms, up to {worst/1000:.1f} s, and no round failed.
ONE MORE FAILED ROUND ON A DISK, at efd4ff17, whose outbox is this head's but for that repair: T(1) = 27 ms, T(50) = 452 ms, T(200) = 1.121 s, want at most 1 s. Both commits went as fast batches. On that machine lines of other tests came up to 960 ms late in the same run. gs://theorem-build-io/out/legion/20261228T154009Z-efd4ff17999d-004d/artifacts.tar.gz.
This check judges the 1 s limit and the round trips, here with NATS's files in memory. The whole path on real disks is c-burst-load's, after the merge.
"""
c=R['control','ctl']; sec=lambda i:', '.join(f'{x[i]/1000:.2f}' for x in c)
o['cburst-nc']=f"""CARRIED FROM 504525e2, where it ran in memory as the observation did; the reason is the observation's. The lane's window set to 1 in the test's fixture (a Go overlay; nothing else changes): the test fails on both limits, 3 of 3 rounds. T(200) = {sec(3)} s, want at most 1 s. T(200)-T(50) = {sec(4)} s, want less than 750 ms. So the fast store does not hide one round trip per event.
{url('mem')}.
"""
orb=sorted({os.path.dirname(x.split(':',1)[1]) for x in g('grep','-l','synadia-io/orbit.go',H,'--','*.go').split('\n')}); assert orb==['packages/envoy/internal/bus','packages/envoy/internal/textcheck'],orb
o['cimport-obs']=head+f"""
AT THIS HEAD: bazel test --config=ci of //packages/envoy/internal/textcheck:textcheck_orbit_imports_test in a full checkout, unedited: PASSED (TestOnlyTheBusImportsOrbit, uncached). git grep, too, finds orbit.go's import path in Go files of internal/bus and in the rule's own test alone.
{url('two')}.
"""
assert not g('diff','--stat','dfae02ac',H,'--','packages/envoy/internal/textcheck')
o['cimport-nc']=old('cimport-nc')
gen=lambda r:re.search(r'streamConfigGeneration = (\d+)',g('show',r+':packages/envoy/internal/bus/stream.go'))[1]
o['cstream-obs']=head+f"""
AT THIS HEAD: bazel test --config=ci of //packages/envoy/internal/bus/legacycap:legacycap_test, with nats-server 2.10.29: PASSED, uncached. {url('two')}.
CARRIED FROM 504525e2: go test -race by name in internal/bus, on a real NATS (nats-server 2.15.4): {n('pos-bus-stream')} of {n('pos-bus-stream')} passed, none skipped, no data race. No file of internal/bus changes since; of what it compiles, only internal/contracts does, by a new GitHub body subject that no stream setting reads. {url('bus')}.
Generations: this head's streamConfigGeneration is {gen(H)}; main's is {gen(M)} at {M[:8]}.

"""+re.search(r'CARRIED: the drive of the real listener binaries\..*?\n\n',old('cstream-obs'),re.S)[0]+'NAMES, each PASS, read from its own output:\n- internal/bus, at 504525e2, on nats-server 2.15.4 ('+str(n('pos-bus-stream'))+'): '+', '.join(rows['pos-bus-stream'])+'\n- internal/bus/legacycap, at this head, on nats-server 2.10.29 (2): TestOwningStreamHandlesTheLegacyConsumerCap, TestTheListenerServesTheStreamOnA210ServerAsAtTheBase\n'
s=old('cstream-nc'); a="One more of my own, at 0f3a777d, whose code and test are this head's:"; assert s.count(a)==1
o['cstream-nc']=s.replace(a,f"The merges since, up to main {M[:8]}, change neither the functions they edit nor the tests they must fail, and the repair is in the outbox. #15225 changes the bus's shared request function beneath the stream's reads, and every test named in the observation passes on it.\nOne more of my own, at 0f3a777d:")
line=lambda t,l:f"- {t} ({n(l)}): "+', '.join(rows[l])+'\n'
def load(r):
    z=subprocess.run(['git','-C',C,'archive',r,'packages/envoy','packages/daemon'],capture_output=True,check=True).stdout; d={}
    with tarfile.open(fileobj=io.BytesIO(z)) as t:
        for m in t.getmembers():
            if m.isfile() and m.name.endswith('_test.go'):
                x=t.extractfile(m).read().decode(errors='replace')
                for q in re.finditer(r'^func (Test\w+)\(\w+ \*testing\.T\) \{\n.*?^\}',x,re.M|re.S): d[os.path.dirname(m.name).replace('packages/envoy/',''),q[1]]=q[0]
    return d
m,h=load(M),load(H); gone=[k for k in m if k not in h]; assert not gone,gone
ran={t for (_,_,t),r in res.items() if set(r)=={'pass'}}|set(rolled)
ed=sorted(k for k in m if m[k]!=h[k]); late=[k for k in ed if k[1] not in ran]; assert not late,late
def by(ks):
    d=collections.defaultdict(list)
    for p,t in ks: d[p].append(t)
    return '; '.join(f"{p} ({len(v)}): {', '.join(v)}" for p,v in sorted(d.items()))
named=n('pos-outbox-order')+n('pos-duty')+n('pos-cmd-dispatch')+sum(n(l) for l in rows if l in('pos-bus-stream','pos-bus-window','pos-natsgrant','pos-containment','pos-aws','pos-gcp'))
oursn=n('pos-outbox-order')-78; assert oursn==4,oursn
mv=lambda p:' and '.join(f'by {int(x[2]):,}' for x in moved[p])
o['corder-obs']=head+f"""
Read test by test, none skipped, no data race in the groups that ran with -race: the named cases of the outbox, duty, the bus and natsgrant, the new wake test and the case of a stop below. RAN AT THIS HEAD: outbox, duty, cmd/dispatch, main's own outbox tests, the stop, the roll with main {M[:8]}, nats-server 2.10.29. CARRIED FROM 504525e2: bus, natsgrant, containment, infra/aws and infra/gcp, since no file of theirs changes and what they compile of internal/contracts changes by one GitHub subject.
THE LOST WAKE THAT THIS HEAD REPAIRS, found by the reviewer, not by this check's cases: the watcher of the outbox's NATS connection signalled the holder and only then took the channel of the next change, so a second change in between woke nobody, and events that a batch had released for it waited for the next commit. main has the same order in its code (outbox/lease.go), by reading. The repair takes the channel first, and the first one before the publisher's first turn. TestAConnectionChangeWhileTheWatcherTakesItsNextChannelWakesTheHolder passed 10 of 10 with -race. {url('faults')}.
NAMED CASES: {named-4} of the {named-4} that v50 names passed, and with them this change's four other outbox tests: outbox {n('pos-outbox-order')-4} and those four, with NATS's files in memory (c-burst's record says why), bus {n('pos-bus-stream')+n('pos-bus-window')}, duty {n('pos-duty')}, cmd/dispatch {n('pos-cmd-dispatch')}, natsgrant {n('pos-natsgrant')}, containment {n('pos-containment')}, infra/aws {n('pos-aws')}, infra/gcp {n('pos-gcp')}. TestAnAPIProcessIsReadyUnderAGrantWithoutTheOutboxsInbox passed too, with two real processes. {url('outbox')}; {url('cmd')}; {url('bus')}; {url('infra')}.
MAIN'S OWN OUTBOX TESTS, for spec v38's R2, "Each fault case that the outbox's tests hold at the base still passes at the head": {n('base-outbox')} of {n('base-outbox')} passed, the new ones of #15225, #14549 and #6965 among them; with those that the named cases above hold, that is every one of main's. main's seven outbox cases with two Dispatch processes on one database passed three times each, 21 of 21. A whole process with each pool at its floor, and main's kill test of a pending delivery, passed. {url('main')}.
A STOP DURING A HANDOVER, a case of the tester's own on Dispatch's own wiring, with real Postgres and NATS under the enforced grant and two processes: the first is stopped while it hands a kept copy to a role's new holder, once at the lane's read and once at the forward, with the owner's next event already written. The second takes the hold, and the holder is sent the kept event and then the next one, once each; the forward that was held is let through late and changes nothing. 10 of 10 passed, with -race. 88a0d00b repaired this: before it, an event was marked published and not sent to the holder. The record at b7d50adb (result d0e171ee) says how it was found, that main has a narrow form of it, and the limit of a failed read, which stays. {url('fix')}.
THE ROLL of two real builds, in both directions, on two pairs: main {M[:8]} and this head, which ran here; and main aa42c095, which is older than #14549, and efd4ff17, CARRIED, since only the repair above changes the outbox from there to here. An event that one build sent and did not mark is stored once after the other takes the hold. main's own rolls, TestThisReleaseSendsEachDeliveryThePreviousReleaseLeftOnce and TestForwardRepairTransitionThroughBrokerCallout, passed too.
A START THAT RAISES THE EVENT IDS WHILE THE OTHER BUILD SENDS (#14549), a case of the tester's own on the same two pairs, in both directions: one process has sent an event and not marked it; the other starts; two more events follow, one written by each; the sender is killed before its mark; the other takes over, and one more event is written. The stream holds all four once and in order. The starts moved the event sequence {mv('roll-exact')} on the first pair, and {mv('roll-before14549')} on the second. {url('roll-exact')}; {url('roll-before14549')}.
nats-server 2.10.29: //packages/envoy/internal/dispatch/outbox:outbox_natslive_test passed (TestAnOldServerGetsNoFastBatchOnA210Server, uncached). {url('label')}.

"""+re.search(r'OLDER RUNS\..*?(?=NAMES, each PASS)',old('corder-obs'),re.S)[0]+'NAMES, each PASS, read from its own output, at this head or, where the line says so, at 504525e2:\n'+line("outbox, the 78 that v50 names and this change's four others",'pos-outbox-order')+line('bus windows and reply path, at 504525e2','pos-bus-window')+line('bus stream, at 504525e2','pos-bus-stream')+line('cmd/dispatch','pos-cmd-dispatch')+line('natsgrant, at 504525e2','pos-natsgrant')+line('duty','pos-duty')+line('infra/core, containment, at 504525e2','pos-containment')+line('infra/aws, at 504525e2','pos-aws')+line('infra/gcp, at 504525e2','pos-gcp')+line('an api process beside a refused worker','pos-roles')+line("main's two processes, three times each",'mp-outbox')+line('each pool at its floor','ext-floor')+line("main's kill test",'meet-kill')+line("main's other outbox tests",'base-outbox')+f"\nMAIN'S TESTS WHOSE BODY THIS CHANGE EDITS, compared function by function between main {M[:8]} and this head: {len(ed)}, each PASS at this head. No test of main is removed. {by(ed)}.\n"
import ast
q=lambda *k:' / '.join(dict.fromkeys(re.sub(r'^\S+_test\.go:\d+: ','',x) for x in ctl[k][2]))[:700]
def fails(*k): return ast.literal_eval(re.search(r'fail=(\[.*?\]) missing=',ctl[k][1])[1])
def cases(*k):
    f=[x.split('/',1)[1].replace('_',' ') for x in fails(*k) if '/' in x]; return f'{len(f)} case{"s"*(len(f)>1)}, '+'; '.join('"'+x+'"' for x in f)
tops=lambda *k:', '.join(dict.fromkeys(x for x in fails(*k) if '/' not in x))
s=old('corder-nc'); a='The functions they edit and the tests they must fail are the same at 550e12db, f43e903b and this head'; assert s.count(a)==1
w2t=(f"{tops('wake','w2')} fails: {q('wake','w2')[:300]}" if W2CAUGHT else f"NO TEST FAILS, of all {n('pos-outbox-order')+n('base-outbox')} outbox tests. So nothing in the repository guards this half of the repair. The tester and the reader CarryC75a read it, and it is right. By reading, it closes a gap that exists once in a process: from the start of the watcher's goroutine to its first take")
o['corder-nc']=f"""AT THIS HEAD, the repair of the lost wake taken out, each half a Go overlay:
- the signal before the take of the next channel, as at 504525e2 and on main: {tops('wake','w1')} fails: {q('wake','w1')[:300]}
- the first channel taken in the watcher's own goroutine, not before the publisher's first turn: {w2t}.
{url('faults')}.

CARRIED FROM 504525e2: the faults below, each a Go overlay, and each made its test fail there. None of them edits wakeOnConnectionChange or Run, and no test that they must fail changes since.
THE HAND-MADE LINES OF THE MERGE, against every one of the outbox's tests at efd4ff17, and against the tests they name at 504525e2:
- main's rule for a wake taken alone (a wake spent on a batch that read past held owners is not given back): TestAStoppedScanGivesBackTheWakeOfABatchThatReadPastAHeldOwner, new at 504525e2, fails within 0.1 s: "the scan kept the wake that its second batch spent, so nothing reads the event its first batch released". Beside it TestABatchCutOffInFlightKeepsItsOrder hangs with its backlog unsent until its limit; at efd4ff17, before the new test, that hang of 23 minutes was the one sign of this fault in all 440 outbox tests.
- main's wait for the unanswered probe left out: {tops('res','r2')}. {q('res','r2')[:300]}
TWO OF v50'S AND THE TESTER'S OLDER FAULTS, since #6965 changes the functions they edit:
- (22): {tops('faults','c22')}: {q('faults','c22')}
- x01, of the tester's own: {tops('faults','x01')}: {q('faults','x01')}
THE REPAIR OF THE STOP. In the first four the keep settles in state 1 (reached), want 4 (lost), in TestAStoppedPassSettlesEachSendByWhatCameBeforeTheStop:
- the repair taken out: {cases('faults','k1')}.
- the repair in the stop's own code alone: {cases('faults','k2')}.
- the stop looked at before the handover's probe and not after it: {cases('faults','k3')}.
- the refusals of the hold's deadline and of the shut reply path left out: {cases('faults','k4')}.
- the repair taken out, the tester's own case on Dispatch's wiring, both ways: {q('faults','z1')}.
THE OUTBOX'S KEPT-LANE READS on Dispatch's shared connection, TestAKeptCopyReachesItsHolderInOrderWhileDispatchsSharedConnectionIsCut: {q('faults','j01')}.
{url('res',P)}; {url('faults',P)}.

"""+s.replace(a,a.replace('f43e903b and this head','f43e903b, dfae02ac, c53e09a1, b7d50adb and, but for (22) and x01 above, 504525e2 and this head'))
for k,v in o.items():
    open(f'{W}/rec/{k}-{HS}.txt','w').write(v); print(k,len(v),re.findall(r'@[A-Z0-9_]+@',v))
