import subprocess,re,sys
G=sys.argv[1]; E='6b1d9fbd1a7f'; P='packages/envoy/internal/dispatch/pmdoc'
def g(*a): return subprocess.run(['git','-C',G,*a],capture_output=True,text=True).stdout
rows=[l.rstrip('\n').split('\t') for l in open('decl.tsv')]; rows=[r for r in rows if len(r)==5 and r[0]=='doctree']
types={r[2] for r in rows if r[3]=='type'}; meth={r[2].split('.')[1] for r in rows if '.' in r[2] and r[2].split('.')[1][0].islower()}
fields={}
for f in {r[1] for r in rows}:
    s=g('show',E+':'+P+'/'+f)
    for m in re.finditer(r'(?ms)^type (\w+) struct \{\n(.*?)^\}',s):
        if m[1] in types:
            for x in re.findall(r'(?m)^\t([a-z]\w*(?:, \w+)*) +\S',m[2]):
                for n in x.split(', '): fields.setdefault(n,set()).add(m[1])
print(len(types),'moved types;',len(meth),'private methods;',len(fields),'private fields')
for b in ('places','loaded','kept'):
    h='refs/scratch/i8402/'+b; mb=g('merge-base','9b6f76bb77602bce38248f11bc26920040fd308b',h).strip(); cur=''
    print('==',b)
    for l in g('diff','-U0',mb,h,'--',P+'/*.go').split('\n'):
        if l.startswith('+++'): cur=l.split('/')[-1]; continue
        if not l.startswith('+'): continue
        m=re.match(r'\+func \(\w* ?\*?(\w+)',l)
        if m and m[1] in types: print('  METHOD',cur,l[1:140])
        for n in re.findall(r'\.([a-z]\w*)\b',re.sub('//.*','',l)):
            if n in meth or n in fields: print('  member',n,'of',sorted(fields.get(n,[]))[:3] or 'method',cur,l[1:].strip()[:110])
