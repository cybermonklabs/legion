import re
B='/legion/scratch/tmp/bc/'
runs={}
for l in open(B+'jobs/full24.log',errors='replace'):
    m=re.match(r'LOCK HOLD 5b run (\d), the pass of 1,900 paragraphs that replace 1,900 paragraphs full of links, in batches of 2000, (\d+): ([0-9.]+)(ms|s), its last statement "(.{0,40})',l)
    if m: runs.setdefault(m[1],[]).append((float(m[3])/(1000 if m[4]=='ms' else 1),int(m[2]),m[5]))
for r,h in runs.items():
    print(r,len(h),'longest',sorted(h,reverse=True)[:4],'last',h[-3:])
