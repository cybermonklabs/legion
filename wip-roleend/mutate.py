import sys,subprocess,re
w='/legion/scratch/tmp/impl/roleend/wt/packages/'
env=w+'pi-envoy/extensions/envoy.ts'; rem=w+'envoy-client/src/host/removals.ts'
A='topicTurns.removeUnawaited(subjects.filter((subject) => !parentTopicHeld(subject)));'
orig={f:open(f).read() for f in (env,rem)}
def once(s,a,b,n=1,at=None):
    assert s.count(a)==n,(a,s.count(a))
    if at is None: return s.replace(a,b)
    parts=s.split(a); return a.join(parts[:at+1])+b+a.join(parts[at+1:])
plain='topicTurns.removeUnawaited(subjects);'
cap='askedAt ? Math.min(askedAt, Date.now()) : undefined'
opened='''roleTopicFollows.open(launchSpelling(former), vars.sessionID, (topic) =>
        followAsAsked(topic, restored)
      );'''
muts={
 'end-1':(env,lambda s:once(s,A,plain,2,0)),
 'end-2':(env,lambda s:once(s,A,plain,2,1)),
 'start-as-ask':(env,lambda s:once(s,opened,'roleTopicFollows.open(launchSpelling(former), vars.sessionID);')),
 'no-clock-limit':(env,lambda s:once(s,cap,'askedAt || undefined')),
 'position-too':(env,lambda s:once(s,'const askedAt = saved?.lastAskAt.get(subject);\n','const askedAt = saved && topicTurns.lastAskAt(subject);\n')),
}
try:
    for name,(f,m) in muts.items():
        open(f,'w').write(m(orig[f]))
        r=subprocess.run(['bun','test','--timeout','30000','src/host-records-unsubscribe.test.ts','-t','that a role names too'],cwd=w+'pi-envoy',capture_output=True,text=True)
        out=r.stdout+r.stderr
        open(f'/legion/scratch/tmp/impl/roleend/log/mut-{name}.log','w').write(out)
        fails=re.findall(r'^\(fail\) (.*?) \[',out,re.M)
        print('##',name,re.findall(r'^ *(\d+ (?:pass|fail))',out,re.M)); [print('   ',x.replace("a person's unsubscribe from the agent's topic that a role names too, ",'')) for x in fails]
        open(f,'w').write(orig[f])
finally:
    for f,s in orig.items(): open(f,'w').write(s)
