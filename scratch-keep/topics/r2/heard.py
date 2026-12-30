"""heard.py: orders where both libraries met the same events, the old one is right by the judge, and the host hears something else from the new one."""
import json,re,collections
O='/legion/scratch/tmp/core62/topics/r2/'
old=[json.loads(l) for l in open(O+'heard-old.jsonl')]; new=[json.loads(l) for l in open(O+'heard-new.jsonl')]
assert len(old)==len(new); same=ok=0; kinds=collections.defaultdict(list); stops=[]
word=lambda h: re.sub(r'\b[abc]\b','T',h)
for a,b in zip(old,new):
    if b['wrong'] and not a['wrong']: stops.append(b)
    if a['order']!=b['order']: continue
    same+=1
    if a['wrong']: continue
    ok+=1
    x,y=collections.Counter(a['heard'] or []),collections.Counter(b['heard'] or [])
    if x!=y: kinds[(tuple(sorted(word(w) for w in (x-y).elements())),tuple(sorted(word(w) for w in (y-x).elements())))].append(b)
print(len(old),'orders,',same,'with the same events on both,',ok,'of them right on the old library;',sum(map(len,kinds.values())),'tell something else')
print('the new one stops and the old one does not:',len(stops))
for b in stops[:6]: print('   ',b['wrong'][:200],'|',b['seed'],b['i'])
for (gone,added),v in sorted(kinds.items(),key=lambda k:-len(k[1])):
    s=min(v,key=lambda b:len(b['order'])); print(len(v),'times, seeds',sorted({b['seed'] for b in v}),': only old',list(gone),'only new',list(added),'\n      e.g.',s['seed'],s['i'],'; '.join(e for e in s['order'] if e[0]!='-'))
