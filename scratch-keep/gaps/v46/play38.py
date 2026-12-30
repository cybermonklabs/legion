"""play38.py BINARY [cases|searches|both] ids...: for each repair the cases of the core that fail, and the default searches; one run at a time under the limits."""
import os,re,subprocess,sys,time
E='/legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy/nativeclient'; binary,what=sys.argv[1:3]
RUN='^Test(Follows|MailCore|Coverage|Inbox|Box|Mailbox|MailJudge|Judge)_'
def run(id,pick):
    began=time.time()
    r=subprocess.run(['bash','-c','ulimit -v 5000000; exec timeout 60 "$@"','x',binary,*pick,'-test.timeout','55s','-test.v'],cwd=E,env=dict(os.environ,NATIVECLIENT_BROKEN=id),capture_output=True,text=True,errors='replace')
    t=r.stdout+r.stderr
    f=re.findall(r'^--- FAIL: (\S+)',t,re.M); n=len(re.findall(r'^--- PASS',t,re.M)); p=re.search(r'^(panic: .*|fatal error: .*)$',t,re.M)
    why=[x[:300] for x in re.findall(r'_test\.go:\d+: (?!\d+ orders)(.*)',t)] if 'EveryOrder' in ' '.join(pick) and '-test.skip' not in pick else []
    return f"{n} pass, fail {f} {p[1][:200] if p else ''} exit {r.returncode} ({time.time()-began:.0f} s)",why
for id in sys.argv[3:] or ['']:
    if id=='-': id=''
    if what in('cases','both'): print(f'[{id}] cases:',run(id,['-test.run',RUN,'-test.skip','EveryOrder'+os.environ.get('SKIP','')])[0],flush=True)
    if what in('searches','both'):
        s,why=run(id,['-test.run','_EveryOrder']); print(f'[{id}] searches:',s,flush=True)
        for x in why[:6]: print('    ',x,flush=True)
