"""newtests.py <head> <main before> <main side with the other pull request> <out plan>: the tests of bus and cmd/listener that the other pull request adds or edits, as positive rows by build tag."""
import collections,io,json,os,re,subprocess,sys,tarfile
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); H,A,B,OUT=sys.argv[1:]; C=W+'/trial'
g=lambda *a:subprocess.run(['git','-C',C,*a],capture_output=True,text=True,check=True).stdout
def bodies(r,p):
    z=subprocess.run(['git','-C',C,'archive',r,f'packages/envoy/{p}'],capture_output=True,check=True).stdout; o={}
    with tarfile.open(fileobj=io.BytesIO(z)) as a:
        for m in a.getmembers():
            if m.isfile() and m.name.endswith('_test.go') and os.path.dirname(m.name)==f'packages/envoy/{p}':
                s=a.extractfile(m).read().decode(errors='replace'); tag=re.search(r'^//go:build (.*)$',s,re.M)
                for f in re.finditer(r'^func (Test\w+)\(t \*testing\.T\) \{\n.*?^\}',s,re.M|re.S): o[f[1]]=(f[0],tag[1] if tag else '',os.path.basename(m.name))
    return o
rows=[]
for p in ('internal/bus','cmd/listener'):
    a,b,h=bodies(A,p),bodies(B,p),bodies(H,p); by=collections.defaultdict(list)
    for t,v in b.items():
        if t not in a or a[t][0]!=v[0]: assert t in h,t; by[h[t][1]].append(t)
    gone=[t for t in a if t not in b]; print(p,{k or 'untagged':len(v) for k,v in by.items()},'gone',gone,'| not in the head',[t for t in b if t not in h])
    for k,v in by.items():
        args=['-race']+(['-tags',k] if k else [])+['-timeout','900s']; rows.append(dict(label='new-'+p.split('/')[-1]+('-'+k if k else ''),pkg=p,roots=sorted(v),args=args)); print('  ',k,v)
json.dump(dict(head=H,tree=g('rev-parse',H+'^{tree}').strip(),positive=rows,controls=[]),open(OUT,'w'),indent=1)
