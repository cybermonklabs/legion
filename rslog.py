import json,glob,sys,datetime
run,job,rnd=sys.argv[1:4]; a,b=float(sys.argv[4]),float(sys.argv[5])
base=f'/legion/scratch/tmp/tester/cfinal/run-{run}/tester-pi-{job}'
o=next(x for x in map(json.loads,open(glob.glob(base+'/**/server-stops-rounds.jsonl',recursive=True)[0])) if x['round']==rnd); t0=o['signalledAt']
print('##',job,rnd,o['signal'],'leader',o['leader'],'next',o['nextLeader'],'stop',datetime.datetime.fromtimestamp(t0/1000,datetime.timezone.utc).time())
for f in sys.argv[6:]:
    for z in open(glob.glob(base+f'/evidence/*/services/logs/{f}.log')[0],errors='replace'):
        try: e=json.loads(z)
        except Exception: continue
        t=datetime.datetime.fromisoformat(e['time'][:26]+'+00:00').timestamp()*1000-t0
        if a*1000<=t<=b*1000: print(f'{f} {t/1000:+7.2f}',e.get('level'),e.get('msg'),{k:str(v)[:230] for k,v in e.items() if k not in('time','level','msg')})
