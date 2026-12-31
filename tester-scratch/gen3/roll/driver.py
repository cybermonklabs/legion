import json
import os
from pathlib import Path
import re
import subprocess
import sys

head,base=sys.argv[1:3]
root=Path(os.environ['RT_ROOT']); proof=Path('/work/tester-proof'); proof.mkdir(parents=True,exist_ok=True)
assert subprocess.check_output(['git','rev-parse','HEAD'],cwd=root,text=True).strip()==head
(proof/'commits').write_text(head+'\n'+base+'\n')
env=dict(os.environ,GOWORK='off',CGO_ENABLED='1',DISPATCH_TEST_LAZY_TEMPLATES='1',GOMEMLIMIT='10GiB')
for key in ('ENVOY_TEST_BINARIES','DISPATCH_CURRENT_COMMIT','GOFLAGS'): env.pop(key,None)
subprocess.run(['git','fetch','--quiet','--no-tags','origin','refs/tags/legion-envoy-v56.2.3:refs/tags/legion-envoy-v56.2.3'],cwd=root,check=True)
if subprocess.run(['git','cat-file','-e',base+'^{commit}'],cwd=root,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL).returncode:
    subprocess.run(['git','fetch','--quiet','--no-tags','origin',base],cwd=root,check=True)
previous=Path('/work/tmp/previous-dispatch'); previous.mkdir(parents=True,exist_ok=True)
with (proof/'base-build.log').open('w') as output:
    status=subprocess.run(['bash','packages/envoy/scripts/build-dispatch-build.sh','--commit',base,'--out',str(previous)],cwd=root,env=env,stdout=output,stderr=subprocess.STDOUT).returncode
if status:
    print((proof/'base-build.log').read_text()[-5000:],flush=True)
    raise SystemExit(status)
env['DISPATCH_PREVIOUS_BUILD']=str(previous)
package=root/'packages/envoy'; source=package/'internal/dispatch/outbox/batch.go'
old=source.read_text()
mutated=old
for was,now in ((
    'MsgID: bus.StoredMsgID(old)}', 'MsgID: "own-"+subject+"-"+item.SourceEventID}'),(
    '\tif subjectnames.OldForm(subject) == subject {\n\t\treturn sender.PublishAsync(item)\n\t}\n', '')):
    assert mutated.count(was)==1,(was,mutated.count(was)); mutated=mutated.replace(was,now)
mutated=mutated.replace('\told := item\n\told.Topic = subjectnames.OldForm(subject)\n','') if mutated.count('\told := item\n\told.Topic = subjectnames.OldForm(subject)\n')==1 else sys.exit('the copy of the item is written another way')
changed=proof/'c27-batch.go'; changed.write_text(mutated)
overlay=proof/'c27-overlay.json'; overlay.write_text(json.dumps({'Replace':{str(source):str(changed)}}))
name='TestAnEventOneBuildSentAndDidNotMarkIsStoredOnceAfterTheOtherTakesTheHold'
rows=[]
for label,mutant in [('roll',False),('c27',True)]:
    active=dict(env)
    if mutant: active['GOFLAGS']='-overlay='+str(overlay)
    command=['go','test','-tags','twobuild,testhooks','-parallel','1','-count=1','-json','-timeout','30m','-run','^'+name+'$','./cmd/dispatch']
    with (proof/(label+'.jsonl')).open('w') as out,(proof/(label+'.stderr')).open('w') as err:
        status=subprocess.run(command,cwd=package,env=active,stdout=out,stderr=err).returncode
    events=[]
    for line in (proof/(label+'.jsonl')).read_text().splitlines():
        try: events.append(json.loads(line))
        except ValueError: pass
    end={e['Test']:e['Action'] for e in events if e.get('Test') and e.get('Action') in ('pass','fail','skip')}
    text=''.join(e.get('Output','') for e in events)
    errors=[e.get('Output','').strip() for e in events if e.get('Test')==name and 'want once' in e.get('Output','')]
    safe=bool(end) and not any(v=='skip' for v in end.values()) and 'DATA RACE' not in text and 'panic: test timed out' not in text
    if mutant: ok=safe and status!=0 and end.get(name)=='fail' and bool(errors)
    else: ok=safe and status==0 and end.get(name)=='pass' and all(v=='pass' for v in end.values())
    row=dict(label=label,head=head,base=base,status=status,ok=ok,terminal=end,errors=errors,command=command)
    rows.append(row); (proof/'summary.json').write_text(json.dumps(rows,indent=2)); print(json.dumps(row),flush=True)
    for line in text.splitlines():
        if '_test.go:' in line and 'cloned from' not in line: print(line,flush=True)
    if not ok: print((proof/(label+'.stderr')).read_text()[-4000:],flush=True)
print('ROLL27 DONE bad='+str(sum(not r['ok'] for r in rows)),flush=True)
raise SystemExit(0 if all(r['ok'] for r in rows) else 1)
