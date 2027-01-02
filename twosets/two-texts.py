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
names={'TestTheNewServersStop/8s':'The new servers stop. The service changes its connections meanwhile (its login lasts 8 seconds)','TestTheNewServersStop/1h0m0s':'The new servers stop. The service keeps its connections to today\'s servers (its login lasts one hour)','TestTodaysServersStop':"Today's servers stop"}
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
rows='\n'.join(f"| {n} | {num[t]['kept']} | {num[t]['after']:.1f} s | {num[t]['d']} of the daemon, {num[t]['ses']} of the session |" for t,n in names.items())
extra=(' In '+str(len(more))+' of the 12 scenes the holder read one or more messages beyond the kept ones ('+', '.join(f'{r} for {k}' for k,r in more)+'). The test allows it: a message can be stored although its sender heard `unavailable`.') if more else ''
open('two.observed','w').write(f"""`TestTheNewServersStop` and `TestTodaysServersStop` pass at {head[:12]}. The test starts two clusters of three NATS servers: "today's servers" hold the log of messages and the records of who serves a role, "the new servers" hold the leases and the mail of the roles. In each scene one of the two sets stops and comes back. These are not the production servers.

| Scene | Messages kept | Time from the return of the set until more than 50 calls were served | New messages accepted by then |
| --- | --- | --- | --- |
{rows}

- **Kept messages:** "kept" counts a message whose sender heard `delivered` or `stored`. The test compares each of them by its id with what the holder read, and none is missing.{extra} {min(left)} to {max(left)} of the kept messages of a scene were accepted between the two counts, so nearly all were accepted before the stop or after the return.
- **Each sender has new messages accepted after the return,** at least {min(new)} in all 12 scenes of the clean runs. INFRA-7055's architect had asked for that.
- **One holder:** the test fails if the second session, which tries to claim the role during the whole scene, ever gets it, or if the first session no longer holds it with the same epoch at the end. It didn't fail. The logs don't say how often the second session tried.
- **By itself:** nothing restarts the service in the test. Where the new servers stop, one more replica of the service starts while they are away.
- **Two more runs without the race detector and one with it** pass too: {min(kept)} to {max(kept)} messages kept in each scene, and no data race.""")
da,db=min(int(x[3]) for x in a),min(int(x[2]) for x in b)
open('two.negative','w').write(f"""Four faults, each planted alone in `internal/roleservice/server`, run `{verb}`. Each one compiled, and in each run more than 50 calls were served before the set stopped. 1 and 2 are the check's own control, 3 and 4 test what INFRA-7055's architect had asked for.

1. **After one failed try to reach the lost new servers, the service never tries again:** both parts of `TestTheNewServersStop` fail. In the minute after the return the service serves 0 calls. `TestTodaysServersStop` passes.
2. **The same for today's servers:** `TestTodaysServersStop` fails, also with 0 calls in that minute. `TestTheNewServersStop` passes.
3. **After a loss, the service answers `unavailable` to every send of the daemon to the role:** both tests fail. In that minute 0 messages of the daemon are accepted, although {da} or more of the session are.
4. **The same for the sends of the session:** both tests fail. 0 messages of the session are accepted, although {db} or more of the daemon are.

No fault here gives the role to two sessions or loses a kept message.""")
print('ok',bazel,verb)
