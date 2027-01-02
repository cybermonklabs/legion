import re,sys
names=sys.argv[2:]
lines=open(sys.argv[1],errors='replace').read().split('\n')
cur=None; out={n:[] for n in names}; ctx=None; keep=False
for l in lines:
    m=re.match(r'=== (?:NAME|RUN|CONT|PAUSE)\s+(\S+)',l)
    if m: ctx=m.group(1); keep=False; continue
    if re.match(r'\s*--- ',l): 
        keep=False; continue
    if re.match(r'    \S+_test\.go:\d+:|    \S+\.go:\d+:',l): keep=True
    elif not l.startswith('        '): keep=False
    if keep and ctx:
        for n in names:
            if ctx==n or ctx.startswith(n+'/'):
                if 'cloned from' in l or 'KEY FILL' in l: keep=False; break
                out[n].append(l[:int(520)])
for n in names:
    print('#####',n); print('\n'.join(out[n][:14]))
