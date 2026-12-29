import json
import os
from pathlib import Path
import subprocess
import time

root=Path(os.environ['RT_ROOT']); proof=Path('/work/tester-proof'); proof.mkdir(parents=True,exist_ok=True)
head=subprocess.check_output(['git','rev-parse','HEAD'],cwd=root,text=True).strip()
names=['TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond','TestACommitOfManyEventsThatEachWakeAParentReachesTheBusWithinASecond','TestACommitOfManyEventsThatEachCopyASessionReachesTheBusWithinASecond']
env=dict(os.environ,GOWORK='off',CGO_ENABLED='1',DISPATCH_TEST_LAZY_TEMPLATES='1',GOMEMLIMIT='10GiB',TEST_TMPDIR='/dev/shm/nats')
for key in ('ENVOY_TEST_BINARIES','DISPATCH_CURRENT_COMMIT','GOFLAGS'): env.pop(key,None)
Path(env['TEST_TMPDIR']).mkdir(parents=True,exist_ok=True)
if not env.get('DISPATCH_TEST_DATABASE_URL'): raise SystemExit('no isolated PostgreSQL URL')
command=['go','test','-race','-count=1','-json','-timeout=900s','-ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1','-run','^('+'|'.join(names)+')$','./internal/dispatch/outbox']
started=time.monotonic()
with (proof/'burst.jsonl').open('w') as out,(proof/'burst.stderr').open('w') as err:
    status=subprocess.run(command,cwd=root/'packages/envoy',env=env,stdout=out,stderr=err).returncode
events=[]
for line in (proof/'burst.jsonl').read_text().splitlines():
    try: events.append(json.loads(line))
    except ValueError: pass
end={e['Test']:e['Action'] for e in events if e.get('Test') and e.get('Action') in ('pass','fail','skip')}
expected=names+[n+'/'+str(count) for n in names for count in (1,50,200)]
missing=[n for n in expected if n not in end]; bad={n:a for n,a in end.items() if a!='pass'}
text=''.join(e.get('Output','') for e in events)
ok=status==0 and not missing and not bad and 'DATA RACE' not in text and 'panic: test timed out' not in text
row=dict(head=head,status=status,ok=ok,seconds=round(time.monotonic()-started,3),missing=missing,bad=bad,command=command)
(proof/'summary.json').write_text(json.dumps(row,indent=2)); print(json.dumps(row),flush=True)
for e in events:
    line=e.get('Output','')
    if 'T(' in line or 'round trips to ' in line: print(e.get('Test',''),line.strip(),flush=True)
print('BURST JOIN DONE',ok,flush=True)
raise SystemExit(0 if ok else 1)
