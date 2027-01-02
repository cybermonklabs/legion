import os,re,sys,collections
M=sys.argv[1]+'/packages/envoy/internal/dispatch/store/migrations/'
part={}
for k,v in {'22458':'20270102030620 20270102030621 20270102030622 20270102030623 20270102030624 20270102030625 20270102030626 20270102030627 20270102043000 20270102050000','20257':'20270101063132 20270101063133','21551':'20270101181959 20270101182001 20270102031000','20221':'20270101142001 20270101142003 20270101142004 20270101142006','21499':'20270101045900 20270101050001 20270101050002 20270101050003 20270101050004 20270101050005 20270101050006 20270101050007 20270101050008 20270101050009'}.items():
    for x in v.split(): part[x]=k
ups=sorted(f for f in os.listdir(M) if f.endswith('.up.sql')); late=[f for f in ups if f>'20261231211518_baseline']
mk=collections.defaultdict(list); tr=collections.defaultdict(list); al=collections.defaultdict(list)
for f in late:
    s=re.sub(r'--[^\n]*','',open(M+f,errors='replace').read())
    for m in re.finditer(r'(?is)create\s+(?:or\s+replace\s+)?function\s+(?:"?public"?\.)?"?([a-z_0-9]+)',s): mk[m[1].lower()].append(f)
    for m in re.finditer(r'(?is)(?:create\s+(?:or\s+replace\s+)?(?:constraint\s+)?|drop\s+)trigger\s+(?:if\s+exists\s+)?"?([a-z_0-9]+)"?.*?\bon\s+(?:public\.)?"?([a-z_0-9]+)',s): tr[m[1].lower()+' on '+m[2]].append(f)
    for m in re.finditer(r'(?is)alter\s+(?:table|function)\s+(?:only\s+)?(?:if\s+exists\s+)?(?:"?public"?\.)?"?([a-z_0-9]+)',s): al[m[1].lower()].append(f)
name=lambda f:f[:14]+'(#'+part[f[:14]]+')' if f[:14] in part else f[:14]
for t,d in (('function',mk),('trigger',tr),('altered',al)):
    for n,fs in sorted(d.items()):
        fs=sorted(set(fs)); ps={part.get(f[:14],'group/main') for f in fs}
        if len(ps)>1 and ps!={'group/main'}: print(t,n,[name(f) for f in fs])
print('late',len(late),'migrations; functions written by our parts:',{p:sorted({n for n,fs in mk.items() for f in fs if part.get(f[:14])==p}) for p in set(part.values())})
