#!/usr/bin/env python3
"""order45.py: Verification v45's cases by name at the head plan45.json pins, then each control as a Go overlay on its named case."""
import json, os, pathlib, re, subprocess, sys, time
root=pathlib.Path(os.environ['RT_ROOT']); inputs=pathlib.Path(os.environ['RT_INPUTS'])
proof=pathlib.Path('/work/order-proof'); proof.mkdir(parents=True,exist_ok=True)
plan=json.loads((inputs/'plan45.json').read_text())
head=subprocess.check_output(['git','rev-parse','HEAD'],cwd=root,text=True).strip()
assert head==plan['head'],head
assert subprocess.check_output(['git','rev-parse','HEAD^{tree}'],cwd=root,text=True).strip()==plan['tree']
muts=pathlib.Path('/work/tmp/mutants'); muts.mkdir(parents=True,exist_ok=True)
subprocess.check_call(['tar','xzf',str(inputs/'mut45.tar.gz'),'-C',str(muts)])
env=dict(os.environ,GOWORK='off',CGO_ENABLED='1',DISPATCH_TEST_LAZY_TEMPLATES='1',GOMEMLIMIT='10GiB')
for k in ('ENVOY_TEST_BINARIES','DISPATCH_CURRENT_COMMIT'): env.pop(k,None)
print('database url set:',bool(env.get('DISPATCH_TEST_DATABASE_URL')),flush=True)
def overlay(name):
    d=muts/name; rep={}
    for rel in json.loads((d/'files.json').read_text())['files']:
        assert (root/'packages/envoy'/rel).is_file() or pathlib.Path(rel).name.startswith('zz_'),rel; rep[str(root/'packages/envoy'/rel)]=str(d/rel)
    p=d/'job-overlay.json'; p.write_text(json.dumps({'Replace':rep})); return str(p)
rows=[]
def run(label,pkg,roots,args,mutant=None,laid=None,sub=""):
    pat='^('+'|'.join(roots)+')$'; t=time.time()
    cmd=['go','test','-count=1','-json','-ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1',*args]
    e2=dict(env)
    # In GOFLAGS the edit also reaches the server that a test compiles for itself.
    if mutant or laid: e2['GOFLAGS']='-overlay='+overlay(mutant or laid)
    cmd+=['-run',pat,'./'+pkg]
    out,err=proof/f'{label}.jsonl',proof/f'{label}.stderr'
    with open(out,'w') as o,open(err,'w') as e: rc=subprocess.run(cmd,cwd=root/'packages/envoy'/sub,env=e2,stdout=o,stderr=e).returncode
    ev=[]
    for l in out.read_text(errors='replace').splitlines():
        try: ev.append(json.loads(l))
        except ValueError: pass
    top={e['Test']:e['Action'] for e in ev if e.get('Test') and '/' not in e['Test'] and e['Action'] in('pass','fail','skip')}
    fails=sorted(e['Test'] for e in ev if e.get('Test') and e['Action']=='fail')
    text=''.join(e.get('Output','') for e in ev)
    lines=[x.strip()[:300] for x in text.splitlines() if re.search(r'_test\.go:\d+:',x) and 'cloned from' not in x]
    if sub: skips=['database_skips=0 (no database in this module)']
    elif not mutant:
        sk=subprocess.run(['bash','scripts/database-skips.sh','--report',str(out),'-run='+pat,'--package','github.com/sjawhar/envoy/'+pkg],cwd=root/'packages/envoy',env=env,capture_output=True,text=True)
        skips=(sk.stdout+sk.stderr).strip().splitlines()[-1:] or ['']
    else: skips=['']
    r=dict(label=label,mutant=mutant,pkg=pkg,rc=rc,secs=round(time.time()-t),passed=sorted(k for k,v in top.items() if v=='pass'),failed=fails,skipped=sorted(k for k,v in top.items() if v=='skip'),missing=sorted(set(roots)-set(top)),build_failed=not top,timed_out='panic: test timed out' in text,race='DATA RACE' in text,skips=skips[0])
    if mutant:
        failed_top=[f for f in fails if '/' not in f]
        r['ok']=rc!=0 and bool(failed_top) and not r['build_failed'] and not r['timed_out']
    else: r['ok']=rc==0 and not fails and not r['skipped'] and not r['missing'] and 'database_skips=0' in skips[0]
    r['lines']=lines[:9] if mutant or not r['ok'] else []
    rows.append(r); (proof/'summary.json').write_text(json.dumps(rows,indent=1))
    print(('OK  ' if r['ok'] else 'BAD ')+label,f"rc={rc} secs={r['secs']} pass={len(r['passed'])} fail={[f for f in fails][:6]} missing={r['missing']} skipped={r['skipped']} timeout={r['timed_out']} build_failed={r['build_failed']} {skips[0]}",flush=True)
    for l in r['lines']: print('     ',l,flush=True)
for p in plan['positive']: run(p['label'],p['pkg'],p['roots'],p['args'],laid=p.get('laid'),sub=p.get('sub',''))
for c in plan['controls']: run(c['label'],c['pkg'],c['roots'],c['args'],c['mutant'])
bad=[r['label'] for r in rows if not r['ok']]
print('ORDER JOB DONE rows',len(rows),'not ok',bad)
sys.exit(1 if bad else 0)
