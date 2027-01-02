# deps.py <commit>: for each Go package of packages/envoy that the change touches, names an import of this module with no dependency in BUILD.bazel.
import re,subprocess,sys,os
B='/legion/scratch/tmp/bc/'; W=os.environ['LEGION_WORKSPACE']; c=sys.argv[1]
def git(*a): return subprocess.run(['git','-C',W,*a],capture_output=True,text=True,check=True).stdout
dirs=sorted({os.path.dirname(l.strip()) for l in open(B+'myfiles35') if l.strip().endswith('.go')})
bad=0
for d in dirs:
    names=[n for n in git('ls-tree','--name-only',c,d+'/').split() if n.endswith('.go')]
    if d+'/BUILD.bazel' not in git('ls-tree','--name-only',c,d+'/').split(): continue
    build=git('show',f'{c}:{d}/BUILD.bazel')
    mine=[l.strip() for l in open(B+'myfiles35') if os.path.dirname(l.strip())==d and l.strip().endswith('.go') and l.strip() in names]
    for f in mine:
        src=git('show',f'{c}:{f}')
        head=src.split('\n)\n',1)[0]
        for p in re.findall(r'"github\.com/sjawhar/envoy/([^"]+)"',head):
            if f'"//packages/envoy/{p}"' not in build and f'"//packages/envoy/{p}:' not in build and 'packages/envoy/'+p!=d: print('MISSING',f,p); bad=1
        if f'"{os.path.basename(f)}"' not in build: print('NOT LISTED',f); bad=1
print('checked',len(dirs),'packages, faults' if bad else 'packages, no fault')
