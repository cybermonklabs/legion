import re,sys
t=open('job7b.log').read().split('\n')[401:1223]
cur=None; out=[]
for l in t:
    m=re.match(r'\s+files_scratch_test.go:(\d+): (\d+) × (.*)',l)
    if m: cur=[int(m[2]),m[1],m[3][:170],[]]; out.append(cur); continue
    m=re.match(r'\s+- (\S.*)$',l)
    if m and cur: cur[3].append(m[1])
for c in out:
    real=[p for p in c[3] if 'testdata' not in p]
    print(c[0],c[1],'real' if real else 'FIXTURE',c[2],'|',(real or c[3])[:2])
