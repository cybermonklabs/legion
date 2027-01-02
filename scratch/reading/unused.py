import re,glob,collections,sys
src={f:open(f).read() for f in glob.glob(sys.argv[1]+'/*.go')}
words=collections.Counter(); prod=collections.Counter()
for f,t in src.items():
    c=collections.Counter(re.findall(r'\b[A-Za-z_]\w*\b',t)); words+=c
    if not f.endswith('_test.go'): prod+=c
for f,t in src.items():
    if f.endswith('_test.go'): continue
    for m in re.finditer(r'^func (?:\([^)]*\) )?([a-z]\w*)\(|^\t?(?:const|var|type) ([a-z]\w*)\b',t,re.M):
        n=m[1] or m[2]
        if prod[n]<2: print(f.split('/')[-1],n,'tests use it' if words[n]>1 else 'NO USE')
