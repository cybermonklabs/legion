# shrink.py <rows.out> <id> : the shortest text that still differs in spacing, by cutting runs of lines
import json,subprocess,sys,os
sys.path.insert(0,'x'); import judge
W=os.getcwd(); T=os.environ['TMPDIR']
md=next(json.loads(l)['md'] for l in open(sys.argv[1]) if json.loads(l)['id']==sys.argv[2])
for turn in range(8):
    L=md.split('\n'); c=[]
    for n in range(len(L)-1,0,-1):
        for i in range(0,len(L)-n+1): c.append('\n'.join(L[:i]+L[i+n:]))
    c=list(dict.fromkeys(x for x in c if x.strip()))
    open('sh.in','w').writelines(json.dumps({'id':str(i),'md':t})+'\n' for i,t in enumerate(c))
    subprocess.run(['bash','x/run.sh',T+'/er/rt','headless',W+'/sh.in',W+'/sh.out'],check=True,env={**os.environ,'PROBE_BINARY':W+'/pmdoc.test'},stdout=subprocess.DEVNULL)
    bad=[r['md'] for r in map(json.loads,open('sh.out')) if r.get('g') and judge.same(r['g'],r.get('pm'))=='spread']
    if not bad: break
    md=min(bad,key=len); print(turn,json.dumps(md),flush=True)
