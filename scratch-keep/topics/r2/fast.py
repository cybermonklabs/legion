"""fast.py: the 59 orders that end with another list, once as found and once with a host that saves at once, on both libraries."""
import json,subprocess,os,re,collections
O='/legion/scratch/tmp/core62/topics/r2/'; W='/legion/scratch/tmp/infra9024-r12.Vz7asB/topics/packages/envoy/nativeclient'
old=[json.loads(l) for l in open(O+'seed11/heard-old.jsonl')]; new=[json.loads(l) for l in open(O+'seed11/heard-new.jsonl')]
I=[i for i,(a,b) in enumerate(zip(old,new)) if a['order']==b['order'] and not a['wrong'] and not b['wrong'] and set(a['topics'] or [])!=set(b['topics'] or [])]
real=lambda x:[e for e in x['order'] if e[0]!='-']
def ends(b,orders):
    t=subprocess.run([O+b+'.test','-test.run','TestSteps$','-test.v'],cwd=W,env=dict(os.environ,STEPS='|'.join('; '.join(o) for o in orders)),capture_output=True,text=True).stdout
    out=[]
    for part in re.split(r'end: judge (".*")\n',t)[:-1]:
        if part.startswith('"'): out[-1]=(out[-1],part); continue
        out.append(re.findall(r'host has \[([^\]]*)\]',part)[-1])
    return out
slow=[real(new[i]) for i in I]; fast=[['the host saves' if e=='the host puts it off' else e for e in o] for o in slow]
r={(b,n):ends(b,o) for b in('sb-3','one-3') for n,o in(('slow',slow),('fast',fast))}
k=collections.Counter()
for j,i in enumerate(I):
    s=lambda b,n:''.join(sorted(r[b,n][j][0].replace(' ','')))
    row=(s('sb-3','slow'),s('one-3','slow'),s('sb-3','fast'),s('one-3','fast'))
    put='the host puts it off' in slow[j]
    k[(put,)+row]+=1
print(len(I),'orders. (a save was put off, old slow, new slow, old fast, new fast)')
for x,n in k.most_common(): print(n,x)
print('judge:',collections.Counter((b,n,p[1]!='""') for (b,n),v in r.items() for p in v))
