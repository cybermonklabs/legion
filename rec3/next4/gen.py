# lc-v-private and lc-v-faults at a head whose events main changed: gen.py <head> <artifact dir> <pf run> <unseen log> <unseen run> <r5 log> <r5 run> <expiry log> <expiry run>
import sys,re,glob,xml.etree.ElementTree as E
H,art,run,ul,ur,rl,rr,el,er=sys.argv[1:10]; h=H[:12]; root=art+'/ordinary/testlogs/packages/envoy/'
def cases(t):
    fs=glob.glob(root+t+'/test.xml')+glob.glob(root+t+'_shard_*/test.xml'); assert fs,t
    C=[c for f in fs for c in E.parse(f).getroot().iter('testcase')]
    bad=[c.get('name') for c in C if any(k.tag in('failure','error','skipped') for k in c)]; return C,bad
P,b1=cases('rolescenarios/rolescenarios_private_test'); L,b2=cases('internal/roleservice/server/server_lost_cases_test'); F,b3=cases('internal/roleservice/roleservice_test')
assert not(b1 or b2 or b3),(b1,b2,b3)
def t(C,n):
    m=[c for c in C if c.get('name')==n]; assert len(m)==1,(n,len(m)); return f"{float(m[0].get('time')):.2f} s"
def rd(p):
    s=open(p,errors='replace').read(); assert h in s or H in s,p; return s
U,R,X=rd(ul),rd(rl),rd(el)
assert 'UNSEEN exit 0' in U and 'ALLEVENTS exit 0' in U,'scene or comparison not green'
facts=re.findall(r'FACT (.+?), a holder (outside|inside): reads (\d+); pushes (\d+) at the send, (\d+) in five minutes; (\d+) wakes; (\d+) copies',U); kinds={f[0] for f in facts}; assert len(facts)==2*len(kinds),(len(facts),len(kinds))
new=[k for k in kinds if re.match(r'a (taken|withdrawn) (comment|message)\b',k)]; assert len(new)==16,len(new)
ev=re.search(r'FACT (\d+) events for four holders, (\d+) reads, (\d+) where push and read differ',U); assert ev and ev[3]=='0'
made=re.search(r'FACT of (\d+) events made from the known types, the holder who sees everything reads all but (\d+)',U); assert made
assert 'CONTROLS NOT CAUGHT 0' in R, re.findall(r'^CONTROLS.*',R,re.M)
fl=[l.strip() for l in re.search(r'^CONTROL faults .*?(?=^DIFF |^CONTROL |^CONTROLS )',R,re.S|re.M)[0].splitlines() if 'FAIL' in l or re.search(r'_test\.go:\d+:',l)]; assert fl
xf=sorted(set(re.findall(r'--- FAIL: (TestALostProjectEndsWithItsLastToken/\S+)',X))); assert len(xf)==2 and 'NOT AS EXPECTED 0' in X
fl0=next(re.sub(r'^faults_test\.go:\d+: ','',l) for l in fl if 'accepted and is gone' in l)
print('faults control lines:',*fl[:6],sep='\n  ')
parts=[c.get('name') for c in L if c.get('name').startswith('TestALostProjectEndsWithItsLastToken/')]
w=lambda k,v,s:open(f'next4/{k}.{v}','w').write(s)
w('lc-v-private','run',f"$LEGION_REMOTE_TEST --ref {H} --bazel //packages/envoy/rolescenarios:rolescenarios_private_test --bazel //packages/envoy/internal/roleservice/server:server_lost_cases_test (run {run})")
w('lc-v-private','observed',f"PASS at {h}, each read in the stored test.xml: TestARoleMessageOfAPrivateProjectStaysPrivate {t(P,'TestARoleMessageOfAPrivateProjectStaysPrivate')}, TestALostProjectEndsWithItsLastToken with both parts ({', '.join(t(L,p) for p in parts)}), TestALostProjectEndsWithinTenMinutes {t(L,'TestALostProjectEndsWithinTenMinutes')}. None failed, none skipped. I ran this check again here, since main brings two new kinds of receipt (comment.accepted and comment.withdrawn) and changes what a holder may see of a receipt. My own scene on three real servers at this head (run {ur}) has the new kinds: I sent {len(kinds)} kinds of message, each to a holder outside PRIV and to one inside. A comment or a message that was taken or withdrawn, about a role of PRIV, reaches only the holder inside, also when it had reached the session outside; about a role of the public project it reaches both; one that cannot be read reaches nobody. In {len(kinds)-1} of the {len(kinds)} kinds a push and a wake go where a read goes. In the same run I sent {ev[1]} events of Dispatch to a role in the engine's own tests, {made[1]} of them made from the known types with the two new ones: the push at the send and the read never differ. KNOWN LIMIT, the remaining kind: an event of the public project with a part that the page cannot cut is shown to nobody while a project is private, and still causes 1 push at the send, 10 in five minutes and 1 wake. A push names the role and its epoch alone. The architect decided in comment e389b1c1 on INFRA-8535 that R5 does not cover it; the spec has no entry for it. The ten minutes after a lost project are a sum of limits in the code: no run drives a token that is made from a kept answer. What else I saw stands in my result at e085f9c16bf4.")
w('lc-v-private','negative',f"Planted at this head, run {rr}: only the role's own project is tested at a read; a receipt goes by the stored record alone; the stored record leaves out the projects of an undelivered event; or those of a receipt too; a page asks the token for a public project too. Each turned the named test or my scene red. Run {er}: the login of a session lasts an hour longer than its token, and TestALostProjectEndsWithItsLastToken fails in both parts, \"Expected error with 'nats: connection closed' in chain but got nil\".")
w('lc-v-faults','run',f"$LEGION_REMOTE_TEST --ref {H} --bazel //packages/envoy/internal/roleservice:roleservice_test (run {run})")
n=[c for c in F if c.get('name','').startswith('TestEveryStoreFaultOfEveryAct/')]
w('lc-v-faults','observed',f"PASS at {h}, read in the stored test.xml: TestEveryStoreFaultOfEveryAct with {len(n)} parts; all {len(F)} cases of the target passed, none was skipped. I ran it again here, since main changes the events and the cut that the role service calls. What I saw in my own scenes on ends, gaps and lost ids stands in my result at e085f9c16bf4: main changed no line of the role service, its stores or its rules since.")
w('lc-v-faults','negative',f"Planted at this head, run {rr}: the copy of a message is deleted before the notice of its end is stored. TestEveryStoreFaultOfEveryAct fails: \"{fl0}\".")
for k in ('lc-v-private','lc-v-faults'): print(k,*[len(open(f'next4/{k}.{v}').read()) for v in ('run','observed','negative')])
