"""pack.py <rev> <out.json>: the Go tests and test helpers of packages/envoy at rev that ask an old address, as {path: text}."""
import subprocess,sys,json,time,re
Q='qf.git'; rev,out=sys.argv[1:3]; t=time.time()
ls=subprocess.run(['git','-C',Q,'ls-tree','-r',rev,'packages/envoy/internal','packages/envoy/cmd','packages/envoy/dispatchops','packages/envoy/loadtest'],capture_output=True,check=True,text=True).stdout
want=[(l.split()[2],l.split('\t')[1]) for l in ls.splitlines() if l.endswith('_test.go') or '/api/apitest/' in l and l.endswith('.go')]
old=re.compile(rb'/api/v1/(?:search|events/log|issues/|artifacts/)|SearchRequest\(|displaymodel\.SearchResponse\b|json:"results')
r=subprocess.run(['git','-C',Q,'cat-file','--batch'],input='\n'.join(s for s,_ in want).encode(),capture_output=True,check=True).stdout
i=0; d={}
for s,p in want:
    j=r.index(b'\n',i); n=int(r[i:j].split()[-1]); b=r[j+1:j+1+n]; i=j+1+n+1
    if old.search(b) or p.endswith('/apitest/server.go'): d[p]=b.decode('utf8','replace')
json.dump(d,open(out,'w')); print(len(d),sum(map(len,d.values()))//1000000,'MB',round(time.time()-t),'s')
