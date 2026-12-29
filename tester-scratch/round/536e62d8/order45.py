#!/usr/bin/env python3
"""order45.py: Verification v57's cases by name at the head plan45.json pins, then each control as a Go overlay on its named case.

A control passes only when each case it names in `fails` (its roots, where it names none) ended in a failure and the failing test printed each text of `says`. A build failure, a data race, go test's own time limit, a skip, or a root with no result is never an expected failure."""
import json, os, pathlib, re, subprocess, sys, time
ASSERTS=re.compile(r'_test\.go:\d+:')

def pattern(names):
    """go test's -run for whole tests and Test/sub paths. A slash inside one group matches no test, so each subtest is an alternative of its own."""
    if all('/' not in n for n in names): return '^('+'|'.join(names)+')$'
    return '|'.join('/'.join('^'+re.escape(part)+'$' for part in n.split('/')) for n in names)

def judge(spec,events,rc,stderr='',mutant=False,database=None):
    """What one go test -json run came to: spec holds roots and, for a control, fails and says."""
    roots=spec['roots']; ended={}; output={}; build=False
    for e in events:
        build=build or e.get('Action') in('build-fail','build-output') and e.get('Action')=='build-fail' or bool(e.get('FailedBuild'))
        n=e.get('Test')
        if n and e.get('Action') in('pass','fail','skip'): ended.setdefault(n,[]).append(e['Action'])
        if n and e.get('Output'): output.setdefault(n,[]).append(e['Output'])
    text=''.join(e.get('Output','') for e in events); top=[n for n in ended if '/' not in n]
    build=build or not top or '[build failed]' in text or '[setup failed]' in text
    under=lambda n,root:n==root or n.startswith(root+'/')
    asked=sorted(n for n in ended if any(under(n,r) for r in roots))
    r=dict(rc=rc,passed=sorted(n for n in top if set(ended[n])=={'pass'}),failed=sorted(n for n in ended if 'fail' in ended[n]),
        skipped=[n for n in asked if 'skip' in ended[n]],missing=sorted(n for n in roots if n not in ended),build_failed=build,
        timed_out='panic: test timed out' in text,race='DATA RACE' in text or 'race detected during execution of test' in text,
        panicked=bool(re.search(r'^panic: ',text,re.M)) and 'panic: test timed out' not in text)
    broken=[k for k in('build_failed','timed_out','race') if r[k]]+(['missing'] if r['missing'] else [])+(['skipped'] if r['skipped'] else [])
    if mutant:
        want=spec.get('fails') or roots; says=spec.get('says') or []
        r['unfailed']=[n for n in want if set(ended.get(n,[]))!={'fail'}]
        said=lambda n:''.join(o for t,os_ in output.items() if under(t,n) for o in os_)
        r['unasserted']=[n for n in want if not ASSERTS.search(said(n))]
        r['unsaid']=[s for s in says if not any(s in said(n) for n in want)]
        broken+=[k for k in('unfailed','unasserted','unsaid') if r[k]]
        if rc==0: broken.append('rc=0')
    else:
        if r['failed']: broken.append('failed')
        if rc!=0: broken.append(f'rc={rc}')
        if database is not None and not re.search(r'\bdatabase_skips=0\b',database): broken.append('database_skips')
    r['why']=broken; r['ok']=not broken
    r['lines']=[x.strip()[:300] for x in text.splitlines() if ASSERTS.search(x) and 'cloned from' not in x]
    return r

def events_of(text):
    ev=[]
    for l in text.splitlines():
        try: e=json.loads(l)
        except ValueError: continue
        if isinstance(e,dict): ev.append(e)
    return ev

def main():
    root=pathlib.Path(os.environ['RT_ROOT']); inputs=pathlib.Path(os.environ['RT_INPUTS'])
    proof=pathlib.Path('/work/order-proof'); proof.mkdir(parents=True,exist_ok=True)
    plan=json.loads((inputs/'plan45.json').read_text())
    head=subprocess.check_output(['git','rev-parse','HEAD'],cwd=root,text=True).strip()
    assert head==plan['head'],head
    assert subprocess.check_output(['git','rev-parse','HEAD^{tree}'],cwd=root,text=True).strip()==plan['tree']
    muts=pathlib.Path('/work/tmp/mutants'); muts.mkdir(parents=True,exist_ok=True)
    subprocess.check_call(['tar','xzf',str(inputs/'mut45.tar.gz'),'-C',str(muts)])
    env=dict(os.environ,GOWORK='off',CGO_ENABLED='1',DISPATCH_TEST_LAZY_TEMPLATES='1',GOMEMLIMIT='10GiB')
    for k in ('ENVOY_TEST_BINARIES','DISPATCH_CURRENT_COMMIT','GOFLAGS'): env.pop(k,None)
    print('database url set:',bool(env.get('DISPATCH_TEST_DATABASE_URL')),flush=True)
    def overlay(name):
        d=muts/name; rep={}
        for rel in json.loads((d/'files.json').read_text())['files']:
            assert (root/'packages/envoy'/rel).is_file() or pathlib.Path(rel).name.startswith('zz_'),rel; rep[str(root/'packages/envoy'/rel)]=str(d/rel)
        p=d/'job-overlay.json'; p.write_text(json.dumps({'Replace':rep})); return str(p)
    rows=[]
    def run(spec,mutant=None):
        label,pkg,sub=spec['label'],spec['pkg'],spec.get('sub',''); pat=pattern(spec['roots']); t=time.time()
        cmd=['go','test','-count=1','-json','-ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1',*spec['args']]
        e2=dict(env); laid=mutant or spec.get('laid')
        # In GOFLAGS the edit also reaches the server that a test compiles for itself.
        if laid: e2['GOFLAGS']='-overlay='+overlay(laid)
        cmd+=['-run',pat,'./'+pkg]
        out,err=proof/f'{label}.jsonl',proof/f'{label}.stderr'
        with open(out,'w') as o,open(err,'w') as e: rc=subprocess.run(cmd,cwd=root/'packages/envoy'/sub,env=e2,stdout=o,stderr=e).returncode
        skips=None
        if not sub and not mutant:
            tops=sorted({n.split('/')[0] for n in spec['roots']})
            sk=subprocess.run(['bash','scripts/database-skips.sh','--report',str(out),'-run=^('+'|'.join(tops)+')$','--package','github.com/sjawhar/envoy/'+pkg],cwd=root/'packages/envoy',env=env,capture_output=True,text=True)
            skips=' '.join(re.findall(r'^database_skips=\S+$',sk.stdout,re.M)) or 'database_skips=UNREAD'
        r=dict(label=label,mutant=mutant,pkg=pkg,secs=round(time.time()-t),skips=skips or '',**judge(spec,events_of(out.read_text(errors='replace')),rc,err.read_text(errors='replace'),bool(mutant),skips))
        r['lines']=r['lines'][:9] if mutant or not r['ok'] else []
        rows.append(r); (proof/'summary.json').write_text(json.dumps(rows,indent=1))
        print(('OK  ' if r['ok'] else 'BAD ')+label,f"rc={rc} secs={r['secs']} pass={len(r['passed'])} fail={r['failed'][:6]} missing={r['missing']} skipped={r['skipped']} timeout={r['timed_out']} build_failed={r['build_failed']} race={r['race']} why={r['why']} {r['skips']}",flush=True)
        for k in('unfailed','unsaid'):
            if r.get(k): print('      '+k,r[k],flush=True)
        for l in r['lines']: print('     ',l,flush=True)
    for p in plan['positive']: run(p)
    for c in plan['controls']: run(c,c['mutant'])
    bad=[r['label'] for r in rows if not r['ok']]
    print('ORDER JOB DONE rows',len(rows),'not ok',bad)
    sys.exit(1 if bad or not rows else 0)

if __name__=='__main__': main()
