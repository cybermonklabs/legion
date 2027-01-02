import subprocess,re,json,concurrent.futures as f
ansi=re.compile(r'\x1b\[[0-9;]*[A-Za-z]')
def gh(*a): return subprocess.run(['legion','gh','api','--allow-escape-sequences',*a],capture_output=True).stdout.decode('utf8','replace')
rows=[]
for p in (1,2,3):
    for st in ('failure','success'):
        t=gh(f'repos/cybermonklabs/legion/actions/workflows/472768370/runs?per_page=60&page={p}&status={st}','--jq','.workflow_runs[]|[.id,.conclusion,.head_branch,.head_sha[0:10],.created_at]|@tsv')
        rows+=[l.split('\t') for l in t.split('\n') if l]
seen=set(l.split()[0] for l in open('fl/scan.out') if l[:1].isdigit() and len(l)>40)
def one(r):
    js=[x.split('\t') for x in gh(f'repos/cybermonklabs/legion/actions/runs/{r[0]}/jobs?per_page=100','--jq','.jobs[]|select(.conclusion=="failure" or .conclusion=="success")|[.id,.name]|@tsv').split('\n') if x]
    out=[]
    for j in js:
        t=ansi.sub('',gh(f'repos/cybermonklabs/legion/actions/jobs/{j[0]}/logs'))
        m=re.search(r'e2e_full_shard_2072\s+(.*)',t)
        if m or 'resting reach' in t: out.append((j[0],m and m.group(1)[:40],bool(re.search(r'✘.*resting reach',t))))
    return r,out
with f.ThreadPoolExecutor(6) as ex:
    for r,o in ex.map(one,rows):
        if o: print(*r,o,flush=True)
print(len(rows),'runs')
