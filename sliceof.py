# usage: sliceof.py <clone> <rev> <Test...> : the slice of each daemon test at rev, and the first shard label of that slice.
# A run with --test-arg -test.run=^(...)$ on that one label runs the named tests of the slice.
import os,re,subprocess,sys,tempfile,collections
repo,rev,*want=sys.argv[1:]
T=os.environ['TMPDIR']; D='packages/daemon/internal/daemon'; S='bazel/go/internal/testslices'
g=lambda *a: subprocess.run(['git','-C',repo,*a],capture_output=True,check=True).stdout
if subprocess.run(['git','-C',repo,'cat-file','-e',f'{rev}:{S}/main.go'],capture_output=True).returncode: sys.exit('no slices at '+rev+': each test has its own shard, see bin/sametests.sh')
w=tempfile.mkdtemp(dir=T+'/ev',prefix='slices.')
os.makedirs(w+'/tool'); os.makedirs(w+'/src')
for f in ('main.go','slice.go'): open(f'{w}/tool/{f}','wb').write(g('show',f'{rev}:{S}/{f}'))
open(w+'/tool/go.mod','w').write('module testslices\n\ngo 1.24\n')
subprocess.run(['go','build','-o',w+'/testslices','.'],cwd=w+'/tool',check=True,env=dict(os.environ,GOFLAGS='-p=2',GOWORK='off'))
subprocess.run(f'git -C {repo} archive {rev} {D} | tar -x -C {w}/src',shell=True,check=True)
build=g('show',f'{rev}:{D}/BUILD.bazel').decode(); block=build[build.index('go_sliced_test(\n'):]; block=block[:block.index('\n)\n')]
shards=int(re.search(r'shards = (\d+)',block).group(1)); fams=[]
for part in block[block.index('families'):block.index('services')].split('slice_family(')[1:]:
    n=re.search(r'\d+',part).group(0); m=re.search(r'needs = \[(.*?)\]',part,re.S)
    fams.append(n+('='+','.join(re.findall(r'"([^"]+)"',m.group(1))) if m else ''))
count=sum(int(f.split('=')[0]) for f in fams); each=shards//count
srcs=sorted(f'{w}/src/{D}/{f}' for f in os.listdir(f'{w}/src/{D}') if f.endswith('_test.go'))
at={}
for k in range(count):
    os.makedirs(f'{w}/o{k}'); a=['-out',f'{w}/o{k}','-tests',f'{w}/t{k}','-slice',str(k)]
    for f in fams: a+=['-slices',f]
    open(f'{w}/a{k}','w').write('\n'.join(a+srcs)+'\n')
    subprocess.run([w+'/testslices',f'{w}/a{k}'],check=True)
    for t in open(f'{w}/t{k}').read().split(): at[t]=k
print(f'{count} slices, {each} shards each, {len(at)} tests')
by=collections.defaultdict(list)
for t in want: by[at.get(t)].append(t)
for k,ts in sorted(by.items(),key=lambda x:-1 if x[0] is None else x[0]):
    print('IN NO SLICE (build tag?)' if k is None else f'//{D}:daemon_test_shard_{k*each+1}',*ts)
subprocess.run(['rm','-rf',w])
