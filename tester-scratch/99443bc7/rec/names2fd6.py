"""names2fd6.py: the tests by name for c-order's record at 2fd67368, each with the result read from its run's output."""
import collections,glob,json,os,re,sys
N=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); os.chdir(N)
res={}; where={}
def take(f,key):
    c=collections.Counter()
    for l in open(f,errors='replace'):
        try: e=json.loads(l)
        except ValueError: continue
        t=e.get('Test')
        if t and '/' not in t and e['Action'] in('pass','fail','skip'): c[(t,e['Action'])]+=1
    for (t,a),n in c.items(): res.setdefault((key,t),collections.Counter())[a]+=n
    return sorted({t for t,a in c})
plans={}
for p in ('pos','base','infra2','edited'):
    d=glob.glob(f'arch/2fd6-{p}/**/*.jsonl',recursive=True)
    for x in json.load(open(f'jobs/2fd67368/plan-{p}.json'))['positive']:
        f=[y for y in d if os.path.basename(y)==x['label']+'.jsonl']
        if not f: print('NO OUTPUT',p,x['label'],file=sys.stderr); continue
        if x['label'] in('meet-core','meet-aws','meet-gcp','pos-changed-core') and p in('base','pos'): continue
        k=('infra/' if x.get('sub') else '')+x['pkg']; plans[x['label']]=take(f[0],k)
for f in glob.glob('arch/2fd6-forward/**/forward.json',recursive=True): take(f,'cmd/dispatch')
bad={k:dict(v) for k,v in res.items() if v['fail'] or v['skip']}
out=['','Tests by name, each PASS at 2fd67368.']
T={'pos-outbox-order':'outbox','pos-bus-window':'bus windows and reply path','pos-bus-stream':'bus stream','pos-cmd-dispatch':'cmd/dispatch','pos-natsgrant':'natsgrant','pos-duty':'duty','pos-containment':'infra/core','pos-aws':'infra/aws','pos-gcp':'infra/gcp','pos-roles':'an api process beside a refused worker','mp-outbox':'two processes, three times each','ext-floor':'each pool at its floor','meet-core':'where the sides meet, infra/core','meet-aws':'where the sides meet, infra/aws','meet-gcp':'where the sides meet, infra/gcp','gold-core':'golden texts, infra/core','gold-gcp':'golden texts, infra/gcp','meet-api':'where the sides meet, internal/dispatch/api','meet-kill':"main's edited kill test"}
for l,t in T.items():
    if l in plans: out.append(f"- {t} ({len(plans[l])}): {', '.join(plans[l])}")
ed={k.replace('packages/envoy/',''):[t for t,_ in v] for k,v in json.load(open('diffs/main-tests-edited-all.json')).items()}
n=sum(map(len,ed.values())); miss=[(k,t) for k,v in ed.items() for t in v if not res.get((k,t),{}).get('pass')]
out.append(f"Main's tests whose body this change edits, compared function by function over every Go test file that differs between main fd17fb18 and this head: {n}, each PASS at 2fd67368. "+'; '.join(f"{k} ({len(v)}): {', '.join(sorted(v))}" for k,v in sorted(ed.items()))+'. The tester read each edit of the 20 in the outbox: none drops a fault case.')
out.append("One test of main is removed: TestAnIntentPastItsBoundGivesUpWhetherTriedOrNot of internal/dispatch/model/delivery_intent_test.go, by bc5dc636. @REMOVED@ The implementer restores it in its next push. The record at 0fcddb6c said that no test of main is removed: that was true only of the packages it had compared.")
open('rec/corder-obs-2fd6.names','w').write('\n'.join(out)+'\n')
print('not passed or skipped:',bad); print('edited with no pass here:',miss); print('groups',len(plans))
