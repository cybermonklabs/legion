"""mk550e.py: the four records at 550e12db, from those at 99443bc7 and the runs in runs-550e.json (written by read550e.py)."""
import json,os,re
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); R=json.load(open(W+'/rec/runs-550e.json')) if os.path.exists(W+'/rec/runs-550e.json') else {}
g=lambda k:str(R.get(k,f'@{k}@'))
H='550e12db2a5890e72cad3802b81809693c1c57f5'
old=lambda n:open(f'{W}/{n}-9944.txt').read()
TWO='gs://theorem-build-io/out/legion/20261228T061246Z-550e12db2a58-4175/artifacts.tar.gz, sha256 a2f015eb9259e202c765f8bf53bb6db38dd32d871cca726dd23a93a47479e5d3'
READ='An independent reader (Carry550e) challenged what is carried. It named two Bazel targets to run, since main also changed the test settings in .bazelrc and the build rules; both ran.'
head=(f"For the head {H}, against Verification v50 and spec v38, 2026-12-28. It merges main f18c28cb (#13272's squash) into 99443bc7, where this check passed. Its tree a211b188 equals the clean merge of 746e7a20, the squash's parent, with 99443bc7: no line was settled by hand. So what is new is main's own part, 49 commits from fd17fb18 to 746e7a20. ")
pool="Its #7004 rewrites internal/dispatch/store/pool.go, and every read, take and record of the outbox goes through that pool. So "
low="Main's part changes no file of internal/bus, natsgrant, internal/dispatch/outbox, internal/dispatch/duty or internal/textcheck, and no version of nats-server, nats.go or orbit.go. "
def body(n): 
    s=old(n); return s.split('\n',1)[1].lstrip('\n')
def one(s,a,b): assert s.count(a)==1,(s.count(a),a[:60]); return s.replace(a,b)
o={}
o['cburst-obs']=head+pool+"""this test ran again at this head. It failed once, and then passed 25 of 25 in a comparison whose rule the architect set before any number was known.

PASSED: TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond, the tester's own run on the deployment's remote route, real Postgres and NATS behind a proxy with a 10 ms round trip, at this head and at 99443bc7 (before the new pool) in turn on one machine. The limits are 1 s for T(200) and 750 ms for T(200)-T(50).
- Alone, 20 rounds a side. This head: T(1) median 29 ms (max 57), T(50) 75 ms (max 642), T(200) 221 ms (max 307). 99443bc7: 29 ms (max 114), 73 ms (max 208), 226 ms (max 295).
- In the group of the outbox's 78 named cases, with the database template built anew before each, 5 rounds a side. This head: T(200) median 220 ms (max 298). 99443bc7: 210 ms (max 254).
- No round failed on either side. The greatest T(200)-T(50) at this head was 221 ms. The commits of 50 and of 200 went as fast batches, with every event stored once and in order.
- The rule: this change is clear if its median and spread are like the older head's and it fails no more often. The one round that lost more than 300 ms, T(50) = 642 ms at this head, fell on a disk sync that took 537 ms.
gs://theorem-build-io/out/legion/20261228T061144Z-550e12db2a58-1065/artifacts.tar.gz, sha256 1a69060e796088346238ad87d3781e9efdb6ceedf029d090ab1e5914c0156687.

THE FAILED RUN before it (result 1be03714): T(1) = 956 ms, T(50) = 68 ms, T(200) = 1.316 s, T(200)-T(50) = 1.249 s, over both limits. Its cause is a stall outside the database pool, most likely of the machine's disk. That is inferred:
- Half a second after T(200) ended, another test's line "took the publisher hold" came out 860 ms after the program had written it, against 0.1 ms for a usual line. No database work lies between the two moments, and the program had gone on to its next step 40 ms after it wrote the line. The fail record called that stall work of the database alone, which was wrong.
- The outbox's 78 cases took 31.1 s, and 31.5 s at 2fd67368, so nothing was slower in general.
- The comparison above shows the same median times with and without the new pool. Its probes noted 47 pauses over 100 ms: all were disk syncs, and none was a pause of the whole machine.
Not measured: that run had no probes, so what held its two slow sizes is not known for certain. 25 rounds without a failure do not rule out a rare stall.
"""+f"{g('ARC_OUTBOX')}.\n"
o['cburst-nc']="Carried from c3bfefb3, on the architect's word that no planted fault runs again. The control sets the lane's window to 1 and edits nothing else. Main's part changes no file of internal/dispatch/outbox. The new pool can only be passed through more often there: a window of 1 waits for one answer over the 10 ms round trip for each publish.\n"+old('cburst-nc').split('\n',1)[1]
o['cstream-obs']=head+low+"It changes no product file of cmd/listener, and the new database pool is not in the bus's tests. "+READ+"\n\nAT THIS HEAD, on the deployment's remote route, uncached: bazel test --config=ci of //packages/envoy/internal/bus/legacycap:legacycap_test, with nats-server 2.10.29: PASSED (TestTheListenerServesTheStreamOnA210ServerAsAtTheBase, TestOwningStreamHandlesTheLegacyConsumerCap). "+TWO+".\nGenerations: this head's streamConfigGeneration is 10; main's is 9 at f18c28cb, the main that this head merges.\n\nCARRIED: the rest, which ran at 2fd67368, by the tester.\n"+body('cstream-obs').split('\n',1)[1].lstrip('\n')
o['cstream-nc']=one(old('cstream-nc'),"The merge of main fd17fb18, and the commit after it, change no function","The merges of main fd17fb18 and f18c28cb, and the commit between them, change no function")
o['cimport-obs']=head+"The rule reads every Go file of the repository, so it ran again at this head.\nTester's own run on the deployment's remote route: bazel test --config=ci of //packages/envoy/internal/textcheck:textcheck_orbit_imports_test in a full checkout of this head: PASSED (TestOnlyTheBusImportsOrbit, uncached). At this head git grep finds orbit.go's import path in Go files of internal/bus and in the rule's own test alone.\nArchive: "+TWO+".\n"
o['cimport-nc']='Carried from 2fd67368. Main changed no file of internal/textcheck since. '+one(old('cimport-nc'),'Archive: that of the observation.','Archive: gs://theorem-build-io/out/legion/20261228T040246Z-2fd673682508-8117/artifacts.tar.gz, sha256 db562d759b5c36aff2d809aa9a18bd5210df7bb276e4f297d223e88c5ecf4cb6.')
c=old('corder-obs'); L=c.split('\n')
named=[x for x in L if x.startswith('NAMED CASES:')][0]; car0=c.index('CARRIED FROM 0fcddb6c.')
rest=c[car0:].replace('CARRIED FROM 0fcddb6c.','AT 0fcddb6c.').replace('CARRIED FROM c3bfefb3.','AT c3bfefb3.').replace('CARRIED FROM 0f3a777d.','AT 0f3a777d.')
sec=lambda k:[x for x in L if x.startswith(k)][0]
meet=sec('WHERE THE TWO SIDES MEET'); arcs='gs://theorem-build-io/out/legion/20261228T042610Z-99443bc78499-f3c3/artifacts.tar.gz and gs://theorem-build-io/out/legion/20261228T044542Z-99443bc78499-ec24/artifacts.tar.gz'
o['corder-obs']=(head+pool+"the cases that use it ran again at this head, and the rest is carried. "+low+READ+"\n\n"
"AT THIS HEAD, on the deployment's remote route.\n"
f"NAMED CASES that use the pool: {g('NAMED')}. {g('ARC_OUTBOX')}; {g('ARC_CMD')}. The outbox's group also holds c-burst's timed test, which failed in that run and is judged under c-burst; the whole group of 78 then passed 5 of 5 times at this head, with -race (gs://theorem-build-io/out/legion/20261228T061144Z-550e12db2a58-1065/artifacts.tar.gz, sha256 1a69060e796088346238ad87d3781e9efdb6ceedf029d090ab1e5914c0156687).\n"
f"THE ROLL of two real builds, main f18c28cb and this head, in both directions: {g('ROLL')} {g('ARC_ROLL')}.\n"
f"nats-server 2.10.29: //packages/envoy/internal/dispatch/outbox:outbox_natslive_test {g('LABEL')} {g('ARC_LABEL')}.\n\n"
"CARRIED FROM 2fd67368: the named cases outside the pool's reach: bus 105, natsgrant 3, containment 2, infra/aws 3, infra/gcp 2, each passed, none skipped. gs://theorem-build-io/out/legion/20261228T035853Z-2fd673682508-b0ac/artifacts.tar.gz, sha256 53da53156390f52bc82f9bef4a3cd60897ca8d071e8d2c617860d263d0f1fce1.\n"
f"CARRIED FROM 99443bc7: main's tests of infra behind build tags, which no sentence of v50 names: 16 of 16 passed, none skipped (the 11 of infra/aws/dispatch_scripts_live_test.go, three of infra/core, two of infra/gcp). {arcs}. The record at 99443bc7 said that they had not run yet.\n\n"
f"MAIN'S OWN OUTBOX TESTS, for spec v38's R2, \"Each fault case that the outbox's tests hold at the base still passes at the head\": {g('MAIN')} {g('ARC_MAIN')}.\n\n"
"BEFORE THE NEW POOL. The runs below are the tester's own beside the named cases. They stand at the commit that each heading names and are not claimed for this head.\n\n"+rest)
o['corder-nc']="Carried, all 31, on the architect's word that no planted fault runs again. Main's part changes no file of internal/dispatch/outbox, internal/bus, internal/dispatch/duty or natsgrant, and none of the three files of cmd/dispatch that a fault edits. Fault (27) ran with main fd17fb18 as the other build; the roll without a fault ran again with f18c28cb.\n"+old('corder-nc')
for k,v in o.items():
    open(f'{W}/rec/{k}-550e.txt','w').write(v); print(k,len(v),sorted(set(re.findall(r'@[A-Z_0-9]+@',v))))
