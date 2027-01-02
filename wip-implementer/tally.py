import re,glob,json
s=open('rt-reach5.log',errors='replace').read().replace('\x16','')
R={m[1]:(m[2],m[3]) for m in re.finditer(r'^REACHED (//\S+) (\S+) (\S+)',s,re.M)}
miss=json.load(open('missing2.json')); big={l for l in miss if miss[l][0]!='small'}
P,F={}, {}
for f in glob.glob('rt-miss-*.log')+glob.glob('rt-rep-*.log'):
    t=open(f,errors='replace').read().replace('\x16','')
    for m in re.finditer(r'^(//\S+)\s+(PASSED|FAILED|TIMEOUT)\b.*$',t,re.M):
        (P if m[2]=='PASSED' else F).setdefault(m[1],set()).add(f[3:-4])
b=lambda S:len(big&set(S))
print('larger added',len(big),'passed',b(P),'red only',sorted(l for l in big&set(F) if l not in P)[:12])
web={l for l in big if l.startswith('//packages/dispatch:')}; print('web',len(web),'passed',len(web&set(P)),'red',len((web&set(F))-set(P))); rest=big-web; print('other',len(rest),'passed',len(rest&set(P)),'open',len(rest-set(P)-set(F)))
h=[json.loads(x) if False else x for x in []]
print('all reds with no pass:',*sorted(set(F)-set(P)),sep='\n ')
