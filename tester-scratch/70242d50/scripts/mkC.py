"""mkC.py [--check]: c-burst, c-order and c-import at #12926's 70242d50: what ran there from arch/70242d50, the bus cases from cdd39d0d and a504ad61, the faults and two cases of the tester's own from the join 5678348a."""
import ast,collections,glob,json,os,re,statistics as st,subprocess,sys
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); C=W+'/trial'; H='70242d5045a51eb43d2fe4944e4918d496a1b4cf'; S=H[:8]; J='5678348a'; D='cdd39d0d'; A='a504ad61'; L='a508c79b'
g=lambda *a:subprocess.run(['git','-C',C,*a],capture_output=True,text=True,check=True).stdout.strip()
T,M=g('rev-parse',H+'^{tree}'),g('rev-parse',H+'^2'); bad=[]
rd=lambda f:re.sub('[\x00-\x08\x0e-\x1f]','',open(f,errors='replace').read()) if os.path.exists(f) else ''
def url(h,p):
    l=[x for x in rd(f'{W}/logs/{h}-{p}.log').split('\n') if 'stored as gs://' in x]
    if not l: bad.append(('not ended',h,p)); return f'@{p.upper()}@'
    return re.search(r'gs://[^ ,]+artifacts.tar.gz',l[-1])[0]+', sha256 '+re.search(r'sha256 ([0-9a-f]{64})',l[-1])[1]
res=collections.defaultdict(list); races=0; rows={}
for h,part,only in((S,'outbox',None),(S,'rest',None),(S,'main',None),(S,'infra',None),(D,'main',('pos-bus-window',))):
    fs=glob.glob(f'{W}/arch/{h}/{part}/**/*.jsonl',recursive=True)
    if not fs: bad.append(('no archive',h,part))
    for p in fs:
        lab=os.path.basename(p)[:-6]
        if only and lab not in only: continue
        for l in open(p,errors='replace'):
            races+='DATA RACE' in l
            try: e=json.loads(l)
            except ValueError: continue
            if e.get('Test') and '/' not in e['Test'] and e['Action'] in('pass','fail','skip'): res[lab,e['Test']].append(e['Action'])
    for x in json.load(open(f'{W}/jobs/{h}/plan-{part}.json'))['positive']:
        if only and x['label'] not in only: continue
        times=3 if '-count=3' in x['args'] else 1; assert x['label'] not in rows
        for t in x['roots']:
            if res[x['label'],t]!=['pass']*times: bad.append((h,x['label'],t,res[x['label'],t]))
        rows[x['label']]=sorted(x['roots'])
if races: bad.append(('data races',races))
want=dict(zip(('pos-outbox-order','pos-duty','pos-cmd-dispatch','pos-roles','edited-api','edited-cmd','pos-natsgrant','edited-natsgrant','base-outbox','mp-outbox','ext-floor','meet-kill','pos-containment','pos-aws','pos-gcp','pos-bus-window'),(78,90,20,1,1,2,3,1,303,7,1,1,2,3,2,95)))
if {k:len(v) for k,v in rows.items()}!=want: bad.append(('counts',{k:len(v) for k,v in rows.items()}))
rows['pos-bus-stream']=sorted(json.load(open(f'{W}/jobs/80176d9f/plan-rest.json'))['positive'][0]['roots']); n=rd(W+'/n-out/stream.txt')
for t in rows['pos-bus-stream']:
    if len(re.findall(rf'^--- PASS: {t} ',n,re.M))!=1: bad.append((A,t))
R=set(json.load(open(f'{W}/jobs/c75a7308/plan-outbox.json'))['positive'][0]['roots']); gone=sorted(R-set(rows['pos-outbox-order']))
if len(gone)!=4 or set(rows['pos-outbox-order'])-R: bad.append(('gone',gone))
for f in('internal/bus','natsgrant','internal/textcheck','internal/testnats','internal/dispatch/duty'):
    if g('diff','--name-only','a504ad61206f',H,'--','packages/envoy/'+f): bad.append(('differs from #15475',f))
for f in('internal/dispatch/outbox','internal/dispatch/duty'):
    d=[x for x in g('diff','--name-only','5678348a5594',H,'--','packages/envoy/'+f).split('\n') if x and not x.endswith(('BUILD.bazel','outbox/role_test.go'))]
    if d: bad.append(('differs from the join',d))
ms=lambda s:round(float(s[:-2]) if s.endswith('ms') else 1000*float(s[:-1])); Q=collections.defaultdict(list); mem=rd(f'{W}/logs/{S}-mem.log')
for l in mem.split('\n'):
    m=re.match(r'(alone|group|control) \d+ (new|old|ctl) exit=(\d+) .*?T\(1\)=(\S+) T\(50\)=(\S+) T\(200\)=(\S+) T\(200\)-T\(50\)=(\S+)',l)
    if m: Q[m[1],m[2]].append((int(m[3]),*[ms(m[i]) for i in range(4,8)]))
for k,w in {('alone','new'):20,('alone','old'):20,('group','new'):5,('group','old'):5,('control','ctl'):3}.items():
    v=Q[k]
    if len(v)!=w or not all((x[0]!=0) if k[0]=='control' else x[0]==0 for x in v): bad.append((k,len(v),[x for x in v if x[0]]))
mm=lambda k,i:f"{st.median([x[i] for x in Q[k]]):.0f} ms (max {max(x[i] for x in Q[k])})" if Q[k] else '?'
one=[]
for f in glob.glob(f'{W}/arch/{S}/outbox/**/pos-outbox-order.jsonl',recursive=True):
    for l in open(f,errors='replace'):
        m=re.search(r'lane_window_test\.go:\d+: T\((1|50|200)\)=(\S+) lane_window=200',l)
        if m: one.append((m[1],ms(m[2].split('\\')[0])))
if [x[0] for x in one]!=['1','50','200']: bad.append(('c-burst among the cases',one)); one=[('1',0),('50',0),('200',0)]
lb=rd(f'{W}/logs/{S}-labels.log')
for x in('outbox-natslive-head','orbit-head','legacycap-head'):
    if f'tester: {x} exit=0 want=0' not in lb: bad.append(('label',x))
rl=rd(f'{W}/logs/{S}-roll-exact.log'); r=re.search(r'^roll exit=(\d+).*$',rl,re.M); got=set(re.findall(r'pass:(Test\w+)',r[0])) if r else set(); mv=re.findall(r"event sequence from \d+ to \d+ \(by (\d+)\)",rl)
if not r or r[1]!='0' or len(got)!=4 or len(mv)!=2 or M not in rl: bad.append(('roll',r and r[0][:200],mv)); mv=(mv+['?','?'])[:2]
ctl={}
for p in('faults','waiting'):
    cur=None
    for l in rd(f'{W}/logs/{J}-{p}.log').split('\n'):
        m=re.match(r'(OK|BAD)\s+(\w+) (.*)',l)
        if m: cur=m[2]; ctl[cur]=(m[1],m[3],[])
        elif l.startswith('      ') and cur: ctl[cur][2].append(re.sub(r'^\S+_test\.go:\d+: ','',l.strip()))
        elif not l.startswith(' '): cur=None
F=('z0','c21','c22','x10','x01','j01','z1','k1','k2','k3','k4','r1','r2','w1','waiting10','g2')
for k in F:
    if ctl.get(k,('',))[0]!='OK': bad.append(('fault',k,ctl.get(k)))
BF=[]
for k,t in(('c15','(15)'),('c19','(19)'),('x11','x11'),('x13','x13'),('x15','x15')):
    m=re.search(rf"^(OK|BAD)\s+{k} rc=\d+ .*?fail=(\[.*?\]) missing=",rd(f'{W}/logs/{D}-main.log'),re.M)
    if not m or m[1]!='OK': bad.append(('bus fault',k)); continue
    BF.append(f"{t} fails {', '.join(dict.fromkeys(x.split('/')[0] for x in ast.literal_eval(m[2])))}")
if '--- PASS: TestASendLeavesRoomForTheReplyOfTheOutboxsInboxPrefix ' not in rd(W+'/n-out/keys.txt'): bad.append('key limit case')
for f in('BUILD.bazel','bazel/tree_files.bzl'):
    if g('diff','--name-only','a504ad61206f',H,'--',f): bad.append(('the rule\'s tree',f))
print('BAD',bad); print('rows',{k:len(v) for k,v in rows.items()},'gone',gone,'moved',mv)
if '--check' in sys.argv: sys.exit(bool(bad))
assert not bad
said=lambda k:' / '.join(dict.fromkeys(ctl[k][2]))[:330]; failed=lambda k:', '.join(dict.fromkeys(x.split('/')[0] for x in ast.literal_eval(re.search(r'fail=(\[.*?\]) missing=',ctl[k][1])[1])))
U=lambda p,h=S:url(h,p)
head=f"""For the head {H} of cybermonklabs/legion#12926 (tree {T[:8]}), against Verification v51 and spec v38, 2026-12-28. The last head of it with a record is {L}. Since then: main 8705a3ad, with #15338; the bound of a KV key by its request, as on #15475's {A}; one line of a test; and main {M[:8]}, which holds #14935, so the old fallback copies are out of the outbox. internal/bus, natsgrant, internal/dispatch/duty and internal/textcheck are the same files as #15475's {A}.
"""
o={}
o['cburst-obs']=head+f"""
AT THIS HEAD: TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond, with real Postgres, a real NATS server whose file store lies on a memory file system, and the proxy's round trip of 10 ms, in turn with {L} on one machine. The limits are 1 s for T(200) and 750 ms for T(200)-T(50).
- Alone, 20 rounds a side. {S}: T(1) median {mm(('alone','new'),1)}, T(50) {mm(('alone','new'),2)}, T(200) {mm(('alone','new'),3)}, T(200)-T(50) {mm(('alone','new'),4)}. {L}: T(1) {mm(('alone','old'),1)}, T(50) {mm(('alone','old'),2)}, T(200) {mm(('alone','old'),3)}, T(200)-T(50) {mm(('alone','old'),4)}.
- In the group of the outbox's cases, right after its database template is built, 5 rounds a side, with -race. {S}: T(200) median {mm(('group','new'),3)}. {L}: {mm(('group','old'),3)}.
- Once more in c-order's run: T(1) = {one[0][1]} ms, T(50) = {one[1][1]} ms, T(200) = {one[2][1]} ms. {U('outbox')}.
No round failed on either side. The commits of 50 and of 200 went as fast batches, with every event stored once and in order.
{U('mem')}.

WHERE THE FILES LAY, AND WHY: with NATS's files on the machine's disk this test fails now and then, since a slow disk alone can take a commit of 200 past 1 s; result 04a742d1, at 550e12db, holds the experiment that shows it. The whole path on real disks is c-burst-load's, after the merge.
"""
c=Q['control','ctl']
o['cburst-nc']=f"""AT THIS HEAD: the lane's window set to 1 in the test's fixture (a Go overlay; nothing else changes): the test fails on both limits, {len(c)} of {len(c)} rounds. T(200) = {', '.join(f'{x[3]/1000:.2f}' for x in c)} s, want at most 1 s. T(200)-T(50) = {', '.join(f'{x[4]/1000:.2f}' for x in c)} s, want less than 750 ms. So the fast store does not hide one round trip per event.
{U('mem') if c else ''}.
"""
ln=lambda t,k:f"- {t} ({len(rows[k])}): {', '.join(rows[k])}\n"
o['corder-obs']=head+f"""An independent reader (Carry70242) read what changed against each carried part.

RAN AT THIS HEAD, read test by test, none skipped:
- The cases of this check, no data race in the groups with -race: outbox 78 with NATS's files in memory (c-burst's record says why), duty 90, cmd/dispatch 20, an api process beside a refused worker, natsgrant 3, containment 2, infra/aws 3, infra/gcp 2. {U('outbox')}; {U('rest')}; {U('infra')}.
- Main's own outbox tests, for spec v38's R2, "Each fault case that the outbox's tests hold at the base still passes at the head": the 303 that the list above does not hold, in process; its seven cases with two Dispatch processes on one database, three times each, 21 of 21; a whole process with each pool at its floor; the kill of a pending delivery. {U('main')}.
- The roll of two real builds, main {M[:8]} and this head, both ways: an event that one build sent and did not mark is stored once after the other takes the hold; main's own two rolls passed; and a start that raises the event ids (by {mv[0]} and by {mv[1]}) while the other build sends loses, repeats and reorders nothing. {U('roll-exact')}.
- nats-server 2.10.29: //packages/envoy/internal/dispatch/outbox:outbox_natslive_test passed, uncached (TestAnOldServerGetsNoFastBatchOnA210Server). {U('labels')}.
Four names of the list at {L} are gone with #14935: three tested its fallback pass, and TestABatchThatAsksEveryLookupKindRunsTenLookupStatements now counts nine and is among main's own. Verification v51 names none of them.

CARRIED, the bus of #15475: the windows and the reply path 95, at {D}, since when only the KV key limits and the tests of KV keys and of the CI pull changed in internal/bus: {url(D,'main')}. One of them reads a KV key at its limit, TestASendLeavesRoomForTheReplyOfTheOutboxsInboxPrefix; it passed on the repaired limits too, at {A}. The stream 10, at {A} (result 183b8142).
CARRIED FROM {J}, a trial merge with #14935 whose outbox differs from this head's in one test helper: two cases of the tester's own.
- A stop during a handover, two outboxes in one test process on Dispatch's own wiring, with real Postgres and NATS under the enforced grant: the holder is sent the kept event and then the next one, once each. 10 of 10, with -race. {U('faults',J)}.
- A session's copy that waits on its mention, beside a lane's fast batch, a batch that loses the comment, and a stop: the session gets nothing while the mention is being sent, then the owner's events in order, once each. 10 of 10, with -race. {U('waiting',J)}.
CARRIED FROM {L} (result 65628437), which holds the older runs in full: the stalls planted in tests, a grant withdrawn from running processes, the drives of real programs through a kill, a pause and NATS restarts, and the limits of all of them.
LIMIT: no outbox test, and no run here, uses a stream with more than one copy.

NAMES, each PASS, read from its own output, at this head or where the line says:
"""+ln("outbox, this check's and this change's own",'pos-outbox-order')+ln('publisher hold','pos-duty')+ln('cmd/dispatch','pos-cmd-dispatch')+ln('an api process beside a refused worker','pos-roles')+ln('natsgrant','pos-natsgrant')+ln('containment','pos-containment')+ln('infra/aws','pos-aws')+ln('infra/gcp','pos-gcp')+ln(f'bus windows and reply path, at {D}','pos-bus-window')+ln(f'bus stream, at {A}','pos-bus-stream')+ln("main's two processes, three times each",'mp-outbox')+ln('each pool at its floor','ext-floor')+ln("main's kill test",'meet-kill')+ln("main's edited tests, cmd/dispatch",'edited-cmd')+ln("main's edited test, dispatch/api",'edited-api')+ln("main's edited test, natsgrant",'edited-natsgrant')+ln("main's other outbox tests",'base-outbox')
o['corder-nc']=f"""Every planted fault is a Go overlay of the tester's. Each made its case fail but two of the tester's own, named below. Compared function by function, the code they edit and the tests they must fail are the same from {L} to this head, but for the four that #14935 and #15338 reach: (21), (22), x01 and x10.

AT {J}, whose outbox differs from this head's in one test helper: those four, and every fault of the lines merged by hand.
"""+''.join(f"- {t}: {failed(k)}: {said(k)}\n" for k,t in(('c21','(21), the highest id read in the statement that takes the hold'),('c22','(22), an event whose record failed is forgotten'),('x01','x01, an unanswered single publish is forgotten'),('x10','x10, a send to a session does not wait for an earlier topic send'),('j01',"the kept lanes read on Dispatch's shared connection"),('k1','the repair of the stop taken out'),('k2',"the repair in the stop's own code alone"),('k3',"the stop looked at before the handover's probe alone"),('k4',"the refusals of the hold's deadline and of the shut reply path left out"),('z1',"the repair of the stop taken out, on Dispatch's wiring"),('r1','a wake spent on a batch that read past held owners is not given back'),('r2','the wait for the unanswered probe left out'),('w1','the watcher signals before it takes the next channel'),('g2','a waiting copy counts as delivered')))+f"""{U('faults',J)}; {U('waiting',J)}.
No test noticed two. The first channel of the connection watcher taken in its own goroutine, not before the publisher's first turn, at c75a7308: a gap in the tests, reported as defect 1089; the code itself is right, by reading. And with a waiting copy left out of the line that holds the rest of its chain, another part of the send loop still holds the session's later sends back, so nothing changes.

IN THE BUS, at {D}, whose windows and reply path are this head's: {', '.join(BF)}. {url(D,'main')}.

THE REST OF (1) TO (31), and the tester's others: carried from {L}, result 65628437, which gives for each the case that failed, its words and its run. (28) and x03 ran at {L} itself.
"""
o['cimport-obs']=head+f"""
AT THIS HEAD: bazel test --config=ci of //packages/envoy/internal/textcheck:textcheck_orbit_imports_test in a full checkout, unedited: PASSED (TestOnlyTheBusImportsOrbit, uncached).
{U('labels')}.
"""
o['cimport-nc']=f"CARRIED FROM {A} (result b181dab0): the rule, its BUILD file and the build files that give it its tree are the same at this head. The record there: "+rd(W+'/rec/cimport-nc-a504ad61.txt').replace('AT THIS HEAD: ',f'at {A}, ')
for k,v in o.items():
    open(f'{W}/rec/{k}-{S}.txt','w').write(v); print(k,len(v),re.findall(r'@[A-Z0-9_-]+@',v))
