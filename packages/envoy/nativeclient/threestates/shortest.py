# shortest.py LOG WORDS [LINES] [NTH]: the shortest order that stops with a fault containing WORDS, with short names.
import re,sys
t=open(sys.argv[1],errors='replace').read(); n=int(sys.argv[3]) if len(sys.argv)>3 else 40; nth=int(sys.argv[4]) if len(sys.argv)>4 else 0
for a,b in (('01a2a80a-e8ad-7241-9081-1218b905fdad','B'),('01a2a80a-e8ad-7241-9081-1218b905bbb0','C'),('01a2a80a-e8ad-7241-9081-1218b905ccc0','D'),('01a2a80a-e8ad-7241-9081-1218b905fe01 process-1','me'),('01a2a80a-e8ad-7241-9081-1218b905fe01 process-0','TWIN'),('01a2a80a-e8ad-7241-9081-1218b905fe01','me')): t=t.replace(a,b)
all=[m[1].split('\n') for m in re.finditer(r'^EACH [^\n]*\n(.*?)\nEND$',t,re.S|re.M) if (w:=re.search(r'WRONG: ([^\n]*)',m[1])) and sys.argv[2] in w[1]]
all=sorted(all,key=len); print(f'#### {sys.argv[2]}: {len(all)} orders')
if len(all)>nth:
    l=all[nth]; k=next(i for i,x in enumerate(l) if 'WRONG' in x); l=[x for x in l[:k+1] if 'WRONG' in x or not re.search(r': page$|catchup goes|connection is gone|a new connection$|the mail runs|= the host',x)]
    l=[re.sub(r'\s+',' ',x.strip())[:88] for x in l]
    print('\n'.join(l[-n:]))
