"""fill2fd6.py: puts the results known so far into the 2fd67368 records, from scratch each time; prints what is still open."""
import glob,json,os,re,subprocess
exec(open('mk2fd6.py').read().split("import glob")[0])
V={}
try: V=json.load(open('vals2fd6.json'))
except FileNotFoundError: pass
for f in sorted(glob.glob('*-2fd6.txt')):
    s=rd(f)
    for k,v in V.items(): s=s.replace(f'@{k}@',v)
    wr(f,s); print(f,len(s),sorted(set(re.findall(r'@[A-Z0-9]+@',s))))
