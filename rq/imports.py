import re,sys
tok=re.compile(r'`[^`]*`|"(?:\\.|[^"\\\n])*"|\'(?:\\.|[^\'\\])+\'|//[^\n]*|/\*.*?\*/',re.S)
for f in sys.argv[1:]:
    s=open(f).read(); m=re.search(r'^import \((.*?)^\)',s,re.S|re.M)
    if not m: continue
    code=tok.sub(' ""',s[m.end():]); have=set()
    for line in m.group(1).splitlines():
        q=re.match(r'\s*(\S+ )?"([^"]+)"',line)
        if not q: continue
        n=(q.group(1) or '').strip() or q.group(2).split('/')[-1]
        if re.match(r'v\d+$',n): n=q.group(2).split('/')[-2]
        have.add(n)
        if n not in '_.' and not re.search(r'\b'+re.escape(n)+r'\.',code): print(f,'UNUSED',q.group(2))
    for n in 'sync fmt time slices errors strings context testwait testcleanup refs store pgx duty'.split():
        if n not in have and re.search(r'(?<![\w.)\]])'+n+r'\.[A-Z]\w*',code) and not re.search(r'\b'+n+r'\s*(:=|,|[*\w\[\]]+[,)])',code): print(f,'MISSING?',n)
