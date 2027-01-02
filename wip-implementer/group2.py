import json,re,collections
m=json.load(open('missing2.json')); bad=re.compile(r'requires-docker|requires-userns|no-remote-exec-x|external-x')
skip={l:v for l,v in m.items() if bad.search(v[1])}; m={l:v for l,v in m.items() if l not in skip}
D='//packages/envoy/'; out=collections.OrderedDict()
def take(name,n,f):
    ls=sorted(l for l,v in m.items() if f(l,v))
    for l in ls: m.pop(l)
    for i in range(n):
        if ls[i::n]: out[f'{name}{i+1}']=ls[i::n]
big=lambda v: v[0]!='small'
take('p',4,lambda l,v: l.startswith(D+'cmd/dispatch:'))
take('q',3,lambda l,v: big(v) and not l.startswith('//packages/dispatch:') and '/telemetry:' not in l)
take('t',2,lambda l,v: '/telemetry' in l)
take('s',4,lambda l,v: l.startswith(D))
take('w',6,lambda l,v: l.startswith('//packages/dispatch:'))
take('z',4,lambda l,v: True)
for k,v in out.items(): open(f'miss.{k}.txt','w').write('\n'.join(v)+'\n')
print({k:len(v) for k,v in out.items()}); print('left out:',len(skip)); print('\n'.join(f'{l} {v[1]}' for l,v in skip.items())[:1800])
