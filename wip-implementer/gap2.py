import re,json,collections,glob
s=open('rt-reach5.log',errors='replace').read().replace('\x16','')
R={m[1]:(m[2],m[3]) for m in re.finditer(r'^REACHED (//\S+) (\S+) (\S+)',s,re.M)}
ran=json.load(open('ranlabels.json')); ci=json.load(open('reached.json'))
on=set()
for f in glob.glob('miss.*.txt'): on|=set(open(f).read().split())
man={l for l,(z,t) in R.items() if 'manual' in t.split(',')}
suites={l for l in R if any(k.startswith(l+'_shard_') for k in R)}
miss={l:v for l,v in R.items() if l not in ran and l not in ci and l not in on and l not in man and l not in suites}
print(len(R),'reached,',len(man),'manual,',len(miss),'neither run nor running')
for size in ('small','larger'):
    g=collections.Counter()
    for l,(z,t) in miss.items():
        if (z=='small')==(size=='small'): g[l.split(':')[0]]+=1
    print('==',size,sum(g.values())); print('\n'.join(f'{n:4} {p}' for p,n in g.most_common(45)))
json.dump(miss,open('missing2.json','w'))
