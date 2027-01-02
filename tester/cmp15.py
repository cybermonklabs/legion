import re,sys
def rd(p):
    t=re.sub(r'\x1b\[[0-9;]*m','',open(p,errors='replace').read()).replace('\r','')
    out={}
    for b in re.split(r'(?m)^(?=## )',t)[1:]:
        h=b.split('\n',1)[0]; n=h[3:].split(' |')[0]
        if n.startswith('head'): n='head'
        elif n.startswith('cases'): continue
        sel=re.findall(r'ci selects \d+ targets; (.*)',b)
        fails=sorted(set(re.sub(r'\s*[\[(][\d.]+ ?m?s[\])]','',x).strip()[:170] for x in re.findall(r'(?m)^.*(?:--- FAIL: \S+|\(fail\).*)$',b)))
        lim=len(re.findall(r'TIMEOUT|DEADLINE_END|timed out',b))
        words=sorted(set(x.strip()[:190] for x in re.findall(r'(?m)^.*(?:same job|same thing|has no line|is a new command|does not say which|no command|has no end|gives no reason|replaces|stands for|not say).*$',b)))
        out[n]=(h.split('|')[-1].strip() if '|' in h else h[-7:],sel,fails,lim,words)
    return out
a,b=rd(sys.argv[1]),rd(sys.argv[2])
print(len(a),len(b),'only old',set(a)-set(b),'only new',set(b)-set(a))
for k in b:
    same=a.get(k) and a[k][0]==b[k][0] and a[k][1]==b[k][1] and a[k][2]==b[k][2]
    print(f'{k}: {b[k][0]} {b[k][1]} limits {b[k][3]} | as before: {bool(same)}')
    if not same and k in a: print('   before',a[k][:4])
    for f in b[k][2][:4]: print('     ',f)
    for w in b[k][4][:2]: print('       >',w)
