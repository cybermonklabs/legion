import subprocess,re,sys
D='/legion/scratch/tmp/command.25/'; J=sys.argv[1]
have=set()
for f in sys.argv[2:]:
    have|={l.strip() for l in open(D+'runs/'+f) if l.strip()}
for pkg in sorted({l[2:].split(':')[0] for l in have if l[2:].split(':')[0]}):
    s=subprocess.run(['git','-C',D+'repo','show',f'{J}:{pkg}/BUILD.bazel'],capture_output=True).stdout.decode()
    for kind,name,body in re.findall(r'\n(\w*test\w*)\(\n    name = "([^"]+)",(.*?)\n\)',s,flags=re.S):
        lab=f'//{pkg}:{name}'; sh=re.search(r'\n    shards = (\d+)',body)
        want=[lab]+[f'{lab}_shard_{i}' for i in range(2,int(sh.group(1))+1)] if sh else [lab]
        miss=[w for w in want if w not in have]
        if miss: print(kind,lab,f'{len(miss)} of {len(want)} missing', 'manual' if '"manual"' in body else '')
