"""ev.py <part log> <text in a path> [names...]: from a --bazel run's stored evidence: each test.xml whose path holds the text, and whether each named case passed in it."""
import hashlib,io,json,re,sys,tarfile,urllib.parse,urllib.request
f,k,*N=sys.argv[1:]; t=open(f,errors='replace').read(); m=re.findall(r'"object":"(gs://[^"]+)","sha256":"([0-9a-f]{64})"',t)[-1]; b,o=m[0][5:].split('/',1)
tok=json.load(urllib.request.urlopen(urllib.request.Request('http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token',headers={'Metadata-Flavor':'Google'}),timeout=20))['access_token']
d=urllib.request.urlopen(urllib.request.Request(f'https://storage.googleapis.com/storage/v1/b/{b}/o/{urllib.parse.quote(o,safe="")}?alt=media',headers={'Authorization':'Bearer '+tok}),timeout=40).read(); assert hashlib.sha256(d).hexdigest()==m[1]
z=tarfile.open(fileobj=io.BytesIO(d)); print(m[0]+', sha256 '+m[1])
for x in z.getnames():
    if k in x and x.endswith('test.log'):
        s=z.extractfile(x).read().decode(errors='replace'); print(x.split('testlogs/')[-1],{n:re.findall(r'--- (PASS|FAIL|SKIP): '+re.escape(n)+r' \(',s) for n in N},'fails',len(re.findall(r'--- FAIL',s)),'passes',len(re.findall(r'^--- PASS',s,re.M)))
