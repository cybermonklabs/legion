"""mk2fd6.py: the four records at 2fd67368 from those at 0fcddb6c; @X@ marks what the runs fill."""
import re
H='2fd673682508ec19d27b0cfdf4b85dfcaa0c8264'; T='@TREE@'
D=f"For the head {H} (tree {T}), against Verification v50 and spec v38, 2026-12-28. The head merges main fd17fb18 into 0fcddb6c, where this check passed. Main's part changes no file of internal/dispatch/outbox, internal/bus, internal/dispatch/duty, natsgrant or internal/testnats; it changes files that their tests are built from (store, events, docs, pgmigrate, storetest). One conflict was settled by hand, in infra/core/accounts_test.go, which keeps what both sides assert. An independent reader (List2fd6) challenged what is carried and named one group to add, which ran."
def rd(f): return open(f).read()
def wr(f,s): open(f,'w').write(s.rstrip('\n')+'\n')
CTL="Main's merge changes no function that these controls edit and no test that they must fail: compared function by function in the outbox, bus, cmd/dispatch, natsgrant and duty; the reader read main's changes to the code below them (store, docs, pgmigrate, clocktest) and found none that reaches a carried result."
wr('cburst-obs-2fd6.txt',D+" The test ran at this head. R1's feedback run is c-burst-load, after the merge, as v50 sets it.\nTester's own run on the deployment's remote route, real Postgres and NATS behind a proxy with a 10 ms round trip: TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond passed. @TIMES@ The limits are 1 s for T(200) and 750 ms for T(200)-T(50). The commits of 50 and of 200 went as fast batches, with every event stored once and in order. @POSARCH@")
s=rd('cburst-nc-0fcd.txt'); a=s.split('\n',1)[1]; wr('cburst-nc-2fd6.txt','Carried from c3bfefb3. '+CTL+'\n'+a)
s=rd('cstream-obs-0fcd.txt')
i=s.index('In process, on a real NATS'); j=s.index('They cover:'); k=s.index('Archive: gs',j); l=s.index('On nats-server 2.10.29'); names=s[i:j]; cover=s[j:k]
wr('cstream-obs-2fd6.txt',D+" Everything below ran at this head, by the tester.\n\nGenerations: the head's streamConfigGeneration is 10; main's is 9 at fd17fb18, the main that this head merges.\n\n@LISTENER@\n\n"+names+cover+"Archive: @POSARCH@\n\nOn nats-server 2.10.29, through its Bazel label with --config=ci (the route of decision 30b5198d): @L210BUS@\nArchive: @LABARCH@")
s=rd('cstream-nc-0fcd.txt').split('\n',1)[1]; wr('cstream-nc-2fd6.txt','Carried from c3bfefb3, but the 2.10.29 half of (3), which ran again at this head: @S3@. '+CTL+'\n'+s)
wr('cimport-obs-2fd6.txt',D+" The rule reads every Go file of the repository, so it ran again.\nTester's own run on the deployment's remote route: bazel test --config=ci of //packages/envoy/internal/textcheck:textcheck_orbit_imports_test in a full checkout of the head: @ORBIT@\nArchive: @LABARCH@")
s=rd('cimport-nc-0fcd.txt').split('\n',1)[1]; wr('cimport-nc-2fd6.txt',s.replace('At c3bfefb3: the same label','At this head: the same label'))
s=rd('corder-nc-0fcd.txt'); wr('corder-nc-2fd6.txt','Control (27) ran again at this head, with main fd17fb18 as the other build: @C27@ The rest is carried. '+CTL+'\n'+s.replace('At 0fcddb6c, controls (1) to (5) and (7), whose tests this head changes, ran again','At 0fcddb6c, controls (1) to (5) and (7), whose tests that commit changes, ran again').replace('[1 2 3 4]"; (3)','[1 2 3 4]"; (3)'))
o=rd('corder-obs-0fcd.txt'); L=o.split('\n')
stall=[x for x in L if x.startswith('Three tests of this change')][0]; gap=[x for x in L if x.startswith('The test proxy ends a hold')][0]
whole=[x for x in L if x.startswith('WHOLE PROCESSES')][0]; cut=[x for x in L if x.startswith('A grant withdrawn while a scan')][0]
real=[x for x in L if x.startswith('REAL PROGRAMS')][0]; gcp=[x for x in L if x.startswith('The rendered GCP component')][0]; speed=[x for x in L if x.startswith('Sending one event')][0]
fix=lambda x:x.replace('the last two commits repair them','498529d9 and 0fcddb6c repair them').replace('at this head','at 0fcddb6c')
new=f"""{D} The planted faults and the runs named under "Carried" are from earlier commits, each named there.

AT THIS HEAD, all on the deployment's remote route unless a line says otherwise.
NAMED CASES: @NAMED@ passed, none skipped, no data race in the groups that ran with -race (all but cmd/dispatch and infra): outbox 78, bus 105, cmd/dispatch 20, natsgrant 3, duty 90, containment 2, infra/aws 3, infra/gcp 2. The test of the conflict, TestTheDefaultRenderIsMainsButTheBarrierDenyAndDispatchsControlReads, ten times with -race: @CONFLICT@. @POSARCH@
MAIN'S OTHER OUTBOX TESTS, for R2's "Each fault case that the outbox's tests hold at the base still passes": @BASE@; with the 45 of main's 390 that the 78 above hold, that is every one.
PROCESSES: an api process beside a refused worker: @ROLE@. Two Dispatch processes on one database, the seven outbox cases three times each: @MP@. A whole process with each pool at its floor: @FLOOR@.
WHERE THE TWO SIDES MEET without a conflict: @MEET@
@BASEARCH@
THE ROLL of two real builds, main fd17fb18 and this head, in both directions: @ROLL@ @TWOARCH@
nats-server 2.10.29: //packages/envoy/internal/dispatch/outbox:outbox_natslive_test @L210@ @LABARCH@
REAL PROGRAMS WITH ROLES APART, issue pod (dispatch, listener and natsd of this head): @ROLES@

CARRIED FROM 0fcddb6c.
{fix(stall)}
{fix(gap)}

CARRIED FROM c3bfefb3.
{whole}
{cut}
{real}
{gcp.split(' A whole process with each pool')[0]} gs://theorem-build-io/out/legion/20261228T020645Z-c3bfefb3d8a4-5781/artifacts.tar.gz.

CARRIED FROM 0f3a777d. {speed}
LIMIT: no outbox test, and no run here, uses a stream with more than one copy.
The 2.10-image rows of the merge group's run are not part of this result."""
wr('corder-obs-2fd6.txt',new)
import glob
for f in sorted(glob.glob('*-2fd6.txt')): print(f,len(rd(f)),sorted(set(re.findall(r'@[A-Z0-9]+@',rd(f)))))
