import re,sys,datetime
def ts(s): return datetime.datetime.fromisoformat(s[:26].rstrip('Z')).timestamp()
for p in sys.argv[1:]:
    print('==',p[-48:]); cur=None; first=None; res=[]; last=None; steps=[]
    for line in open(p,errors='replace'):
        g=re.search(r'process (\d), (current|previous) build',line)
        if g:
            cur=g[2]; first=None; steps=[]
            continue
        g=re.search(r'"time":"([^"]+)".*?"message":"([^"]*)"',line)
        if not g or not cur: continue
        t=ts(g[1])
        if first is None: first=t; last=t
        steps.append((round(t-last,2),g[2][:70])); last=t
        if g[2]=='dispatch: listening':
            steps.sort(reverse=True); res.append((cur,round(t-first,2),steps[:2])); cur=None
    for r in res: print('  ',r)
