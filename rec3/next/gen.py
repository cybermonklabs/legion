# lc-v-private at the head 42704067: run again, since main changed the sign-in service
import sys,re,glob,xml.etree.ElementTree as E
H,art,run,ctl=sys.argv[1:5]; h=H[:12]; root=art+'/ordinary/testlogs/packages/envoy/'
def cases(t):
    fs=glob.glob(root+t+'/test.xml')+glob.glob(root+t+'_shard_*/test.xml'); assert fs,t
    return [c for f in fs for c in E.parse(f).getroot().iter('testcase')]
A=cases('rolescenarios/rolescenarios_private_test')+cases('internal/roleservice/server/server_lost_cases_test')
bad=[c.get('name') for c in A if any(k.tag in('failure','error','skipped') for k in c)]; assert not bad,bad
def t(n):
    m=[c for c in A if c.get('name')==n]; assert len(m)==1,(n,len(m)); return f"{float(m[0].get('time')):.2f} s"
parts=[c.get('name') for c in A if c.get('name').startswith('TestALostProjectEndsWithItsLastToken/')]; assert len(parts)==2,parts
log=open(ctl,errors='replace').read(); assert 'DOES NOT FIT' not in log and 'NOT AS EXPECTED 0' in log and h in log
assert "Expected error with 'nats: connection closed' in chain but got nil" in log or re.search(r'connection closed.{0,40}but got nil',log,re.S)
fails=sorted(set(re.findall(r'--- FAIL: (TestALostProjectEndsWithItsLastToken/\S+)',log))); assert len(fails)==2,fails
crun=sys.argv[5]
open('next/lc-v-private.run','w').write(f"$LEGION_REMOTE_TEST --ref {H} --bazel //packages/envoy/rolescenarios:rolescenarios_private_test --bazel //packages/envoy/internal/roleservice/server:server_lost_cases_test (run {run})")
open('next/lc-v-private.observed','w').write(f"PASS at {h}, each read in the stored test.xml: TestARoleMessageOfAPrivateProjectStaysPrivate {t('TestARoleMessageOfAPrivateProjectStaysPrivate')}, TestALostProjectEndsWithItsLastToken with both parts ({', '.join(t(p) for p in parts)}), TestALostProjectEndsWithinTenMinutes {t('TestALostProjectEndsWithinTenMinutes')}. None failed, none skipped. I ran this check again here and did not carry it: main changed the sign-in service for NATS that the second test starts, with the function that sets how long a login lasts. What I saw in my own scenes at e085f9c16bf4 and its first parent still counts, since main changed nothing that they call; my result at e085f9c16bf4 tells it in full. KNOWN LIMIT, as there: an event of the public project with a part that the page cannot cut is shown to nobody while a project is private, and still causes 1 push at the send, 10 in five minutes and 1 wake. A push names the role and its epoch alone. The architect decided in comment e389b1c1 on INFRA-8535 that R5 does not cover it; the spec has no entry for it. The ten minutes after a lost project are a sum of limits in the code: no run drives a token that is made from a kept answer.")
open('next/lc-v-private.negative','w').write(f"Planted at this head in the sign-in service (internal/cipher/natscallout/decide.go), run {crun}: the login of a session lasts an hour longer than its token. TestALostProjectEndsWithItsLastToken fails in both parts: after the end of the token the session is not cut off, \"Expected error with 'nats: connection closed' in chain but got nil\". The faults in the role service's own rules were planted at e085f9c16bf4, run 20270102T051633Z-e085f9c16bf4-dba5: each turned its test red, and main changed no line of that code since.")
for k in ('run','observed','negative'): print(k,len(open(f'next/lc-v-private.{k}').read()))
