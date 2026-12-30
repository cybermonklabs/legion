"""knows.py: for each order with the same events on both libraries, does the host know its list at the end from what it was told? Without a judge."""
import json,collections
O='/legion/scratch/tmp/core62/topics/r2/'
old=[json.loads(l) for l in open(O+'heard-old.jsonl')]; new=[json.loads(l) for l in open(O+'heard-new.jsonl')]
def unknown(x):
    on={'c'}
    for h in x['heard'] or []:
        w=h.replace(':','').split()
        if h=='gone': on=set()
        elif w[0]=='followed' or h.startswith('taken on'): on.add(w[-1] if w[0]=='followed' else w[2])
        elif w[0] in('ended','refused') or h.startswith('taken off'): on.discard(w[1] if w[0]!='taken' else w[2])
    has={t.split('.')[-1] for t in x['topics'] or []}
    return {('has it unheard',t) for t in has-on}|{('believes it',t) for t in on-has}
n=c=0; worse=[]; better=[]; lists=0
for a,b in zip(old,new):
    if a['order']!=b['order'] or a['wrong'] or b['wrong']: continue
    n+=1; u,v=unknown(a),unknown(b)
    lists+=sorted(a['topics'] or [])!=sorted(b['topics'] or [])
    if v-u: worse.append((b,sorted(v-u),a))
    if u-v: better.append((b,sorted(u-v),a))
print(n,'orders; another list at the end:',lists,'; the new host knows less in',len(worse),', more in',len(better))
for name,l in (('LESS',worse),('MORE',better)):
    k=collections.Counter(str([x[0] for x in d]) for _,d,_ in l); print(name,k.most_common())
for b,d,a in sorted(worse,key=lambda x:len(x[0]['order']))[:7]:
    print(b['seed'],b['i'],d,'\n  old',a['heard'],a['topics'],'\n  new',b['heard'],b['topics'],'\n  ','; '.join(e for e in b['order'] if e[0]!='-')[:700])
