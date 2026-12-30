# whole.py FILE SEED [LINES]...: orders of an EACH log without pages, heartbeats and connections, up to the first WRONG
import re,sys
t=open(sys.argv[1]).read()
for a,b in (('01a2a80a-e8ad-7241-9081-1218b905fdad','B'),('01a2a80a-e8ad-7241-9081-1218b905bbb0','C'),('01a2a80a-e8ad-7241-9081-1218b905ccc0','D'),('01a2a80a-e8ad-7241-9081-1218b905fe01 process-1','me'),('01a2a80a-e8ad-7241-9081-1218b905fe01 process-0','TWIN'),('01a2a80a-e8ad-7241-9081-1218b905fe01','')): t=t.replace(a,b)
o={}
for m in re.finditer(r'^EACH ([^\n]*)\n(.*?)\nEND$',t,re.M|re.S):
    seed=int(re.search(r'= seed (\d+)',m[2])[1])
    if seed not in o or 'WRONG' not in '\n'.join(o[seed]): o[seed]=m[2].split('\n')
for a in sys.argv[2:]:
    s,_,n=a.partition(':'); s=int(s); n=int(n or 34)
    l=[re.sub(r'^\s+','',x)[:74] for x in o[s] if 'WRONG' in x or not re.search(r'catchup goes|: page$|a heartbeat|= (a push|\d)|connection is gone|a new connection|= the host',x)]
    k=[i for i,x in enumerate(l) if 'WRONG' in x][0]; l=l[:k+1]; print('##',s); print('\n'.join(l[-n:]))
