"""lastword.py: orders at whose end the agent's own last word was "follow T" and T is off the host's list, by the last word that the host heard of T."""
import json,collections,sys
O='/legion/scratch/tmp/core62/topics/r2/'
R={n:[json.loads(l) for l in open(O+f'heard-{n}.jsonl')] for n in('old','new')}
def off(x):
    ev=[e for e in x['order'] if e[0]!='-']; last={}
    if 'the host ends the session' in ev: return {}
    for e in ev:
        for t in 'ABC':
            if e in('the agent follows '+t,'the agent ends '+t): last[t]=e.split()[2]
    has={t[-1].upper() for t in x['topics'] or []}; out={}
    for t,w in last.items():
        if w=='follows' and t not in has:
            said=[h for h in x['heard'] or [] if h=='gone' or f' {t.lower()}' in h.split(':')[0]]
            out[t]=(said[-1] if said else 'nothing').replace(' '+t.lower(),' T')
    return out
for n in R:
    k=collections.Counter(w for x in R[n] if not x['wrong'] for w in off(x).values()); print(n,k.most_common())
print('\norders where only the new one has it off, by the last word heard:')
d=collections.defaultdict(list)
for i,(a,b) in enumerate(zip(R['old'],R['new'])):
    if a['order']!=b['order'] or a['wrong'] or b['wrong']: continue
    x,y=off(a),off(b)
    for t in y:
        if t not in x and t.lower() in {u[-1] for u in a['topics'] or []}: d[y[t]].append((i,t))
for w,l in d.items():
    print(len(l),w)
    for i,t in l[:6]: print('  ',R['new'][i]['seed'],R['new'][i]['i'],t,'\n     old',R['old'][i]['heard'],R['old'][i]['topics'],'\n     new',R['new'][i]['heard'],R['new'][i]['topics'],'\n     ','; '.join(e for e in R['new'][i]['order'][:] if e[0]!='-'))
