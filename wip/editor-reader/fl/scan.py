import subprocess,re,sys,concurrent.futures as f
rows=[l.rstrip('\n').split('\t') for l in open('fl/runs.tsv')][:36]
ansi=re.compile(r'\x1b\[[0-9;]*[A-Za-z]')
def gh(*a): return subprocess.run(['legion','gh','api','--allow-escape-sequences',*a],capture_output=True).stdout.decode('utf8','replace')
def one(r):
    js=gh(f'repos/cybermonklabs/legion/actions/runs/{r[0]}/jobs?per_page=100','--jq','.jobs[]|select(.conclusion=="failure")|[.id,.name]|@tsv').split('\n')
    j=next((x.split('\t') for x in js if x and 'aggregate' not in x),None)
    if not j: return r,None,'no failed job'
    t=ansi.sub('',gh(f'repos/cybermonklabs/legion/actions/jobs/{j[0]}/logs'))
    fails=sorted(set(re.findall(r'(//[\w/.-]+:[\w.-]+)\s+(?:FAILED|TIMEOUT) in',t)))
    hit=bool(re.search(r"✘.*resting reach",t))
    return r,j,(len(t),hit,fails)
with f.ThreadPoolExecutor(4) as ex:
    for r,j,o in ex.map(one,rows):
        print(r[0],r[2],r[3],r[4][11:16],j and j[0],o,flush=True)
