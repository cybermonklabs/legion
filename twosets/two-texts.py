import sys,re
s,head=sys.argv[1],sys.argv[2]
R='runs/'
def rid(k): return re.findall(r'run (2027[0-9A-Za-z-]+)',open(R+k+'-'+s+'.submit',errors='replace').read())[-1]
bazel,verb=rid('twosets'),rid('twosetsv')
num={}
for l in open(R+'two-numbers-'+s+'.txt'):
    if ' | ' not in l: continue
    t,x=l.split(' | ',1)
    m=re.search(r'once .* back (\d+) calls are served after ([0-9.]+)(ms|s), and of the new messages (\d+) of the daemon and (\d+) of the session',x)
    if m: num.setdefault(t,{}).update(calls=m[1],after=float(m[2])/(1000 if m[3]=='ms' else 1),d=m[4],ses=m[5])
    m=re.search(r'(\d+) messages were kept, and the holder read (\d+)',x)
    if m: num.setdefault(t,{}).update(kept=int(m[1]),read=int(m[2]))
P=open(R+'twosets-'+s+'.log',errors='replace').read()
assert len(re.findall(r'rolescenarios_two_sets_(?:log|native)_test +PASSED',P))>=2
names={'TestTheNewServersStop/8s':'The new servers stop, and the service is due to change its connections every 4 seconds (`8s`)','TestTheNewServersStop/1h0m0s':'The new servers stop, and no change of connections is due (`1h0m0s`)','TestTodaysServersStop':"Today's servers stop, and a change is due every 4 seconds"}
assert set(num)==set(names) and all(v['kept']>0 and v['read']>=v['kept'] for v in num.values()),num
V=open(R+'twosetsv-'+s+'.log',errors='replace').read(); assert 'HEAD '+head in V
part={}
for b in re.split(r'(?m)^== ',V)[1:]: part[b.split()[0]]=b
for p in ('plain1','plain2','race'): assert part[p].startswith(p+' exit 0'),p
kept=[int(x) for p in ('plain1','plain2','race') for x in re.findall(r'(\d+) messages were kept',part[p])]; assert len(kept)==9 and min(kept)>0
assert 'DATA RACE' not in V
def fails(p): return re.findall(r'(once .*? back) the service serves (\d+) calls in 1m0\.\d+s, and keeps (\d+) sends of today\'s servers and (\d+) of the new ones',part[p])
def verdict(p,t): return re.findall(r'--- (PASS|FAIL): '+re.escape(t)+r' ',part[p])[-1]
for p in ('fault-native','fault-log','fault-sends-daemon','fault-sends-session'): assert part[p].startswith(p+' exit 1'),p
assert [verdict('fault-native',t) for t in names]==['FAIL','FAIL','PASS'] and [verdict('fault-log',t) for t in names]==['PASS','PASS','FAIL']
assert all(x[1:]==('0','0','0') for x in fails('fault-native')+fails('fault-log')) and len(fails('fault-native'))==2 and len(fails('fault-log'))==1
a,b=fails('fault-sends-daemon'),fails('fault-sends-session'); assert len(a)==len(b)==3 and all(x[2]=='0' and int(x[3])>0 for x in a) and all(x[3]=='0' and int(x[2])>0 for x in b)
low=min(int(x[1]) for x in a+b)
T='//packages/envoy/rolescenarios:rolescenarios_two_sets_'
before={}
for l in open(R+'two-numbers-'+s+'.txt'):
    m=re.search(r'before the stop \d+ calls .* of the new messages (\d+) of the daemon and (\d+) of the session',l)
    if m: before[l.split(' | ')[0]]=int(m[1])+int(m[2])
left=[v['kept']-before[t]-int(v['d'])-int(v['ses']) for t,v in num.items()]; assert len(before)==3 and min(left)>=0
new=[int(x) for p in ('plain1','plain2','race') for m in re.findall(r'once .* back .*?of the new messages (\d+) of the daemon and (\d+) of the session',part[p]) for x in m]+[int(v[k]) for v in num.values() for k in ('d','ses')]; assert len(new)==24 and min(new)>0
more=[(k,r) for p in ('plain1','plain2','race') for k,r in re.findall(r'(\d+) messages were kept, and the holder read (\d+)',part[p]) if int(r)>int(k)]+[(str(v['kept']),str(v['read'])) for v in num.values() if v['read']>v['kept']]
open('two.run','w').write(f"""1. `$LEGION_REMOTE_TEST --ref {head} --bazel {T}native_test --bazel {T}log_test`, run `{bazel}`. The first target runs `TestTheNewServersStop`, the second `TestTodaysServersStop`. I read the numbers from `test.log` of each target in the run's artifacts.
2. A second Job at the same commit, run `{verb}`: both tests with `go test -v` two times and once with the race detector, then once with each of four planted faults. Their edits are in `plant.py`, packed in the Job's command.""")
C='[condition](dispatch://INFRA-8535/comment/fd12d055-9095-485f-9aed-e6836d6cbab0)'
rows='\n'.join(f"| {n} | {num[t]['kept']} | {num[t]['after']:.1f} s | {num[t]['d']} of the daemon, {num[t]['ses']} of the session |" for t,n in names.items())
assert all(int(r)==int(k)+1 for k,r in more)
extra=(f" In {len(more)} scenes the holder read one message more than was kept ("+', '.join(f'{r} for {k}' for k,r in more)+"). The test allows that: a message can be stored although its sender heard `unavailable`. The logs don't show what these senders heard.") if more else ''
open('two.observed','w').write(f"""`TestTheNewServersStop` and `TestTodaysServersStop` pass at {head[:12]}. The test starts two clusters of three NATS servers. "Today's servers" hold the log of messages and the records that say whether the service or a listener serves a role. "The new servers" hold the leases and the mail of the roles. In each scene one of the two sets stops and comes back. These are not the production servers.

Run 1, the Bazel run:

| Scene | Messages kept | Time from when the set was ready again until more than 50 calls were served and each sender had a new message accepted | New messages accepted in that time |
| --- | --- | --- | --- |
{rows}

In the three other runs without a fault all nine scenes pass too: {min(kept)} to {max(kept)} messages kept in each, and no data race. So there are 12 scenes in all.

- **Kept messages:** "kept" counts a message whose sender heard `delivered` or `stored`. The test looks for the id of each one in what the holder read, and none is missing.{extra}
- **Each sender goes on after the return:** at least {min(new)} new messages from each sender in each scene. That was the {C} of INFRA-7055's architect. The daemon sends over today's servers, the session over the new ones.
- **One holder:** the second session sends soft claims during the whole scene, and the test fails if it ever hears that it holds the role. It also fails if the first session, which keeps repeating its claim, hears anything but `unavailable` or its own epoch. Neither happened. A hard claim takes a role by design, and the test sends none.
- **By itself:** nothing restarts the service. Two replicas run from the start, and where the new servers stop, a third one starts while they are away. After the return the test waits until every replica is connected to both sets again.
- **Not shown here:** a set is away for seconds only. And nearly all kept messages were accepted before the stop or after the return, so this says little about a message that is accepted just as a set goes down.""")
da,db=min(int(x[3]) for x in a),min(int(x[2]) for x in b)
open('two.negative','w').write(f"""Four faults, each planted alone in `internal/roleservice/server`, run `{verb}`. Each one compiled, and in each run more than 50 calls were served before the set stopped. 1 and 2 are the check's own control, 3 and 4 test the {C} of INFRA-7055's architect.

1. **After one failed try to reach the lost new servers, the service never tries again:** both parts of `TestTheNewServersStop` fail. In the minute after the return the service serves 0 calls. `TestTodaysServersStop` passes.
2. **The same for today's servers:** `TestTodaysServersStop` fails, also with 0 calls in that minute. `TestTheNewServersStop` passes.
3. **After a loss, the service answers `unavailable` to every send of the daemon to the role:** both tests fail. In that minute 0 messages of the daemon are accepted, although {da} or more of the session are.
4. **The same for the sends of the session:** both tests fail. 0 messages of the session are accepted, although {db} or more of the daemon are.

None of these faults is made to give the role to two sessions or to lose a kept message. So this record doesn't show that the test would catch either one.""")
print('ok',bazel,verb)
