"""mkfinal.py <head sha>: the four records at #12926's final head, from the rehearsal at f43e903b, the runs at the head (runs-final.json) and the older records."""
import json,os,re,subprocess,sys
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); H=sys.argv[1]; S=H[:8]; C=W+'/trial'; R='f43e903be54930b2d09a1a1ac7180814adde2d5a'
g=lambda *a:subprocess.run(['git','-C',C,*a],capture_output=True,text=True,check=True).stdout.strip()
J=json.load(open(W+'/rec/runs-final.json')) if os.path.exists(W+'/rec/runs-final.json') else {}
k=lambda x:str(J.get(x,f'@{x}@'))
U={l.split()[0]:f'{l.split()[1]}, sha256 {l.split()[2]}' for l in open(W+'/arch/f43e903b.urls') if 'gs://' in l}; U['mem']='gs://theorem-build-io/out/legion/20261228T124347Z-f43e903be549-ee65/artifacts.tar.gz, sha256 a97a1fef3266fed46d67aa42dc9f84b0794a74332aa8737cfac4e7acfd06f59f'
A=lambda p:U[p]; ob='gs://theorem-build-io/out/legion/'
head=f"""For the head {H} (tree {g('rev-parse',H+'^{tree}')[:8]}), against Verification v50 and spec v38, 2026-12-28. It merges main e03b6e09, with #14688, into 550e12db, where this check passed, and adds one test. One conflict was settled by hand, in outbox/batch_read.go: both sides add a field, and both stay.
RUN AT f43e903b, CARRIED TO THIS HEAD. f43e903b is the same change and the same test on main a7b587c1 with #14688. From it to this head main gains 15 commits. Compared file by file, they change no product code that this check reaches. Three shared files that the tests are built from did change: bus/bustest/fixture.go gains one new function, cistore/suites_whole.go loses one that nothing called, and testnats/callout_image.go changes one that no test here calls. @READER@
""".replace('@READER@',k('READER'))
o={}
o['cburst-obs']=head+f"""
PASSED at f43e903b: TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond, the tester's own run on the deployment's remote route, with real Postgres, a real NATS server whose file store lies on a memory file system, and the proxy's round trip of 10 ms, in turn with 550e12db on one machine. The limits are 1 s for T(200) and 750 ms for T(200)-T(50).
- Alone, 20 rounds a side. f43e903b: T(1) median 28 ms (max 30), T(50) 64 ms (max 68), T(200) 194 ms (max 207). 550e12db: 29 ms (max 33), 65 ms (max 90), 194 ms (max 214).
- In the group of the outbox's named cases, right after its database template is built, 5 rounds a side, with -race. f43e903b: T(200) median 189 ms (max 190). 550e12db: 188 ms (max 193).
- No round failed on either side. The commits of 50 and of 200 went as fast batches, with every event stored once and in order.
{U['mem']}.

WHERE THE FILES LAY, AND WHY: with NATS's files on the machine's disk this test fails now and then, since a slow disk alone can take a commit of 200 past 1 s. At 550e12db 49 of 51 such rounds passed; the two that failed took 1316 ms (06:07Z) and 1329 ms (09:03Z). An experiment with one binary showed the cause: on disk 4 of 41 rounds failed, in memory 0 of 40. The record at 550e12db (result 04a742d1) holds those runs, the experiment and its limits. During the rounds above the machine's disk stalled 885 times for over 100 ms, up to 1.7 s, and no round failed.
This check judges the 1 s limit and the round trips, here with NATS's files in memory. The whole path on real disks is c-burst-load's, after the merge.
"""
o['cburst-nc']=f"""Ran at f43e903b, in memory as the observation did. The lane's window set to 1 in the test's fixture (a Go overlay; nothing else changes): the test fails on both limits, 3 of 3 rounds. {k('CTL')} So the fast store does not hide one round trip per event.
{U['mem']}.
"""
o['cimport-obs']=head+f"""
The rule reads every Go file of the repository. It ran at f43e903b: bazel test --config=ci of //packages/envoy/internal/textcheck:textcheck_orbit_imports_test in a full checkout, on the deployment's remote route: {k('ORBIT')} At this head git grep finds orbit.go's import path in Go files of internal/bus and in the rule's own test alone.
Archive: {A('two')}.
"""
o['cimport-nc']=open(W+'/rec/cimport-nc-550e.txt').read()
o['cstream-obs']=head+f"""
AT f43e903b, on the deployment's remote route:
- go test -race by name in internal/bus, on a real NATS (nats-server 2.15.4): {k('STREAM')} {A('bus')}.
- bazel test --config=ci of //packages/envoy/internal/bus/legacycap:legacycap_test, with nats-server 2.10.29: {k('LEGACY')} {A('two')}.
Generations: this head's streamConfigGeneration is 10; main's is 9 at e03b6e09, the main that this head merges. Main changed only constants and a comment in internal/bus/stream.go since 550e12db's main.

CARRIED: the drive of the real listener binaries. The stream's writer has not changed since, though other parts of the listener have.
"""+open(W+'/rec/cstream-obs-550e.txt').read().split('CARRIED: the rest, which ran at 2fd67368, by the tester.\n',1)[1].split('\n\n',1)[0]+'\n'
o['cstream-nc']=open(W+'/rec/cstream-nc-550e.txt').read().replace("The merges of main fd17fb18 and f18c28cb, and the commit between them, change no function","The merges of main fd17fb18, f18c28cb and e03b6e09, and the commits between and after them, change no function")
old=open(W+'/rec/corder-obs-550e.txt').read(); before=old[old.index('BEFORE THE NEW POOL.'):].replace('BEFORE THE NEW POOL. The runs below','OLDER RUNS. The runs below')
o['corder-obs']=head+f"""
AT f43e903b, all on the deployment's remote route, read test by test, none skipped, no data race in the groups that ran with -race (all but cmd/dispatch and infra).
NAMED CASES: {k('NAMED')} {A('outbox')}; {A('cmd')}; {A('bus')}; {A('infra')}.
MAIN'S OWN OUTBOX TESTS, for spec v38's R2, "Each fault case that the outbox's tests hold at the base still passes at the head": {k('MAIN')} {A('main')}.
THE ROLL of two real builds, main a7b587c1 and f43e903b, in both directions: {k('ROLL')} {A('roll')}.
nats-server 2.10.29: //packages/envoy/internal/dispatch/outbox:outbox_natslive_test {k('LABEL')} {A('label')}.

"""+before
nc=open(W+'/rec/corder-nc-550e.txt').read()
o['corder-nc']=f"""Of the 31 planted faults, (24) and (28) ran again at f43e903b, since #14688 changes the function they edit. (24), the read does not ask who holds the sending: "the paused holder sent 1 batches and 0 single publishes beside its successor", and without the variable "0 batches and 40 single publishes". (28), the record and the read compare the process and not the take: "the turn whose take was written over ended "stopping", want "lost"", and "the first take's scan ended {{fenced:false ...}}, want it fenced by its record". {U['ctl']}.
The rest is carried. The functions they edit and the tests they must fail are the same at 550e12db, f43e903b and this head, compared function by function.
"""+nc.split('\n',1)[1]
for n,v in o.items():
    open(f'{W}/rec/{n}-{S}.txt','w').write(v); print(n,len(v),sorted(set(re.findall(r'@[A-Z_0-9]+@',v))))
