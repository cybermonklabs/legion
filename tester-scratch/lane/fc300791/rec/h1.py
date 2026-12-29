"""h1.py cstream|cimport: the two records at #15475's fc300791: c-stream from part 01 at ff0fdc2e, the commit before it; c-import from part x1 at the head itself."""
import hashlib,io,json,re,subprocess,sys,tarfile,urllib.parse,urllib.request
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); K=sys.argv[1]; H='fc3007911054f47bb18753459b431dfc7f200f1a'; S=H[:8]; P='ff0fdc2e46e5d4c10307a40cce188f44c673608d'; A='63f960f30c2d97644f3bb0f4365c168d19ac8104'; R=W+'/rec/'; part,D=('01',W+'/lane/'+P[:8]) if K=='cstream' else ('x1',W+'/lane/'+S)
g=lambda *a:subprocess.run(['git','-C',W+'/trial',*a],capture_output=True,text=True,check=True).stdout.strip(); T=g('rev-parse',H+'^{tree}')[:8]; M=g('rev-parse',P+'^2'); assert g('rev-parse',H+'^')==P and g('diff','--name-only',P,H)=='packages/envoy/internal/dispatch/outbox/send_time_test.go'
t=open(f'{D}/logs/{part}.log',errors='replace').read(); rid=set(re.findall(r'\d{8}T\d{6}Z-[0-9a-f]{12}-[0-9a-f]{4}',t+open(f'{D}/logs/{part}.launch').read())); assert len(rid)==1,rid; rid=rid.pop(); m=[f'gs://theorem-build-io/out/legion/{rid}/artifacts.tar.gz','']; f=re.findall(r'"object":"gs://[^"]+","sha256":"([0-9a-f]{64})"',t); assert 'LEGION_REMOTE_TEST_EXIT=0' in t
tok=json.load(urllib.request.urlopen(urllib.request.Request('http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token',headers={'Metadata-Flavor':'Google'}),timeout=20))['access_token']; b,o=m[0][5:].split('/',1)
d=urllib.request.urlopen(urllib.request.Request(f'https://storage.googleapis.com/storage/v1/b/{b}/o/{urllib.parse.quote(o,safe="")}?alt=media',headers={'Authorization':'Bearer '+tok}),timeout=50).read(); m[1]=hashlib.sha256(d).hexdigest(); assert not f or f[-1]==m[1]
z=tarfile.open(fileobj=io.BytesIO(d)); logs={x:z.extractfile(x).read().decode(errors='replace') for x in z.getnames() if x.endswith('/go-cases.jsonl')}; st={x:{c['case']:c['status'] for c in map(json.loads,filter(None,v.split('\n'))) if 'case' in c} for x,v in logs.items()}
roots=sorted(json.load(open(W+'/jobs/63f960f3/plan-rest.json'))['positive'][0]['roots']); two=['TestOwningStreamHandlesTheLegacyConsumerCap','TestTheListenerServesTheStreamOnA210ServerAsAtTheBase']; assert len(roots)==10; where={}; bad=[]
for n,k in ([(n,'/internal/bus/') for n in roots]+[(n,'/legacycap/') for n in two] if K=='cstream' else [('TestOnlyTheBusImportsOrbit','/orbitimports/')]):
    p=[x for x in st if k in x and st[x].get(n)=='pass']; f=[x for x in st if st[x].get(n,'pass')!='pass']
    if len(p)!=1 or f: bad.append((n,p,f))
    else: where[n]=re.search(r'packages/envoy/(.*)/test\.outputs',p[0])[1]
gen=lambda r:re.search(r'streamConfigGeneration = (\d+)',g('show',r+':packages/envoy/internal/bus/stream.go'))[1]
if (gen(H),gen(M))!=('10','9'): bad.append('generation')
print('BAD',bad); assert not bad; U=f'{m[0]}, sha256 {m[1]}'; rd=lambda n:open(f'{R}{n}-63f960f3.txt').read().rstrip('\n')
head=f"For the head {H} of cybermonklabs/legion#15475 (tree {T}), against Verification v52 and spec v39, 2026-12-29. It is ff0fdc2e with two lines added in one test file, internal/dispatch/outbox/send_time_test.go. ff0fdc2e is c7016f11 merged with main {M[:8]}, with two test files of internal/bus joined by hand (connected_flag_test.go and connected_flag_hooks_test.go).\n\n"
q='In the record there, quoted in full, "this head" is 63f960f3 and main is 08401619:\n\n'
o={'cstream-obs':head+f"""RUN AT ff0fdc2e, the commit before this head, by bazel test --config=ci, uncached, each name read as passed in its own test's result file (go-cases.jsonl). {U}. Carried here: no package of internal/bus reads or imports the one file that differs, a test file of the outbox.
- internal/bus, on a real nats-server (10): {', '.join(roots)}
- internal/bus/legacycap, on the pinned nats-server 2.10.29 (2): {', '.join(two)}
Generations: this head's streamConfigGeneration is {gen(H)}; main's is {gen(M)} at {M[:8]}.

CARRIED FROM 63f960f3 (result 987895c0): the same ten with -race, the three planted faults, and the drive of real listeners. No function of internal/bus/stream.go differs since, compared one by one; reconnecting.go, stream_batched.go, keeper.go and the cases' own files are the same. main brings a private topic prefix, quieter log lines for refused calls to the presence bucket (connect.go, bucket_grant.go), and changes of the listener's role takeover and broker settings that the drive does not use. An independent reader (CarryFf0f) read that part of the merge against each row. """+q+rd('cstream-obs')+'\n',
'cstream-nc':"CARRIED FROM 63f960f3 (result 987895c0): the functions that these controls edit and the cases that must fail are the same at this head. "+q+rd('cstream-nc')+'\n',
'cimport-obs':head+f"AT THIS HEAD: bazel test --config=ci of //packages/envoy/internal/orbitimports:orbitimports_test in a full checkout, unedited: PASSED (TestOnlyTheBusImportsOrbit, uncached).\n{U}.\n",
'cimport-nc':"CARRIED FROM 63f960f3 (result 9d36aa6e): the rule's file is the same at this head, and each control plants a file of its own. "+q+rd('cimport-nc')+'\n'}
for k,v in o.items():
  if k.startswith(K):
    open(f'{R}{k}-{S}.txt','w').write(v); print(k,len(v))
