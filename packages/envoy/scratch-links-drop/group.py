import re,sys,collections
log,left,pk,only=sys.argv[1],sys.argv[2],sys.argv[3],sys.argv[4:] 
T={l.split()[3]:l.split()[2] for l in open(left) if l.split()[0]=='LEFT' and l.split()[1]==pk}
first={};cur=None
for l in open(log,errors='replace'):
    l=l.replace('\x16','')
    m=re.match(r'^\s*(?:=== (?:NAME|CONT|RUN)|--- FAIL:)\s+(Test\w+)',l)
    if m: cur=m.group(1); continue
    if re.match(r'^\s*(?:=== |--- )',l): cur=None; continue
    if cur in T and re.search(r'ERROR: |SQLSTATE|, want|want |: no rows',l) and re.search(r'_test\.go:\d+|storetest|\.go:\d+:',l) and cur not in first:
        first[cur]=l.strip()
g=collections.defaultdict(list)
for t,f in T.items():
    e=first.get(t,'?')
    k=re.search(r'(relation "?\S+ [^(]*|ERROR: [^(]*|the [a-z ]*(?:table|link)[^:]*)',e)
    g[(k.group(0)[:110] if k else re.sub(r'\d+','N',e)[:150])].append(f[:-8]+':'+t)
for k,v in sorted(g.items(),key=lambda x:-len(x[1])): print(len(v),k,'|',' '.join(v)[:330])
