# each.py FILE [KIND [LINES]]: the ends of all orders of a kind, one after the other; without KIND a count with the seeds
import re,sys
t=open(sys.argv[1]).read()
for a,b in (('01a2a80a-e8ad-7241-9081-1218b905fdad','B'),('01a2a80a-e8ad-7241-9081-1218b905bbb0','C'),('01a2a80a-e8ad-7241-9081-1218b905ccc0','D'),('01a2a80a-e8ad-7241-9081-1218b905fe01','me')): t=t.replace(a,b)
f={}
for m in re.finditer(r'^EACH ([^\n]*)\n(.*?)\nEND$',t,re.M|re.S):
    s=re.search(r'= seed (\d+)',m[2]); f.setdefault(m[1],[]).append((int(s[1]) if s else 0,m[2].split('\n')))
for k,v in f.items():
    v.sort(key=lambda x:len(x[1]))
    if len(sys.argv)<3: print(len(v),k,[s for s,_ in v])
    elif sys.argv[2] in k:
        for s,l in v: print('##',s); print('\n'.join(x.rstrip()[:88] for x in l[-int(sys.argv[3] if len(sys.argv)>3 else 16):]))
