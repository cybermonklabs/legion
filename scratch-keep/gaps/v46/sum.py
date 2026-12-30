import json,re
G='/legion/scratch/tmp/core62/gaps/v46/'; t=open(G+'search.txt').read(); L=t.split('\n')
print(L[2])
ids=[b['id'] for b in json.load(open(G+'builds.json'))]; r=dict(re.findall(r"^\[([\w.-]+)\] cases: \d+ pass, fail \[('?)",t,re.M))
print(len(r),'of',len(ids),'builds played; survive:',[i for i in ids if i in r and not r[i]],'; not played:',[i for i in ids if i not in r])
s=re.findall(r'^([^\[\n -].*?):\s+\d+ s \| (.*)$',t,re.M); print(len(s),'starts; wrong:',[(a,b[:230]) for a,b in s if not re.match(r'\d+ orders, \d+ states$',b)])
for l in L:
    if re.search(r'^--- |zz_longmail|^\s+after:|^searched|^over|build failed',l): print(l[:330])
