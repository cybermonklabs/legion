import subprocess,sys,re
D='/legion/scratch/tmp/command.25/'
J=sys.argv[1]; seen={}
def shards(label):
    pkg,name=label[2:].split(':')
    if pkg not in seen:
        p=subprocess.run(['git','-C',D+'repo','show',f'{J}:{pkg+"/" if pkg else ""}BUILD.bazel'],capture_output=True); seen[pkg]=p.stdout.decode()
    m=re.search(r'\n\w+\(\n    name = "'+re.escape(name)+r'",(.*?)\n\)\n',seen[pkg],flags=re.S)
    if not m: return 'no such target'
    s=re.search(r'\n    shards = (\w+)',m.group(1)); return s.group(1) if s else None
for f in sys.argv[2:]:
    for l in open(D+'runs/'+f):
        l=l.strip()
        if l and shards(l): print(f,l,shards(l))
