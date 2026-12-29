"""m3.py cstream|cimport: the two records at #15475's M4 58112fc8. c-stream: the ten names from part g1 and the two on 2.10.29 from part l1, both at M1 7ad9d627, two merges of main before it. c-import: the rule from part a1 at M4 itself."""
import hashlib,io,json,re,subprocess,sys,tarfile,urllib.parse,urllib.request
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); K=sys.argv[1]; H='58112fc880d3b92e0a547b4c040da0331a9e4b4f'; N='129c3d980c54b2758fb143ded4104f25698f4fc0'; P='7ad9d627620d104fe33b18e49a57b57569d634e7'; S=H[:8]; R=W+'/rec/'
g=lambda *a:subprocess.run(['git','-C',W+'/trial',*a],capture_output=True,text=True,check=True).stdout.strip(); T=g('rev-parse',H+'^{tree}')[:8]; M=g('rev-parse',H+'^2'); assert g('rev-parse',H+'^1')==N and g('rev-parse',N+'^1')==P
bus=['packages/envoy/internal/bus','packages/envoy/natsgrant','packages/envoy/internal/orbitimports','packages/envoy/go.mod']; assert g('diff','--name-only',P,H,'--',*bus)=='','the bus differs'; assert set(g('diff','--name-only',P,H,'--','packages/envoy/internal/testnats','packages/envoy/cmd/listener').split())=={'packages/envoy/internal/testnats/cmd/natsd/main.go','packages/envoy/cmd/listener/edge_dispatch_payload_test.go','packages/envoy/cmd/listener/private_frames_test.go'}
tok=json.load(urllib.request.urlopen(urllib.request.Request('http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token',headers={'Metadata-Flavor':'Google'}),timeout=20))['access_token']
def part(h,p):
    t=open(f'{W}/lane/{h[:8]}/logs/{p}.log',errors='replace').read(); rid=set(re.findall(r'\d{8}T\d{6}Z-[0-9a-f]{12}-[0-9a-f]{4}',t+open(f'{W}/lane/{h[:8]}/logs/{p}.launch').read())); assert len(rid)==1,rid; o=f'out/legion/{rid.pop()}/artifacts.tar.gz'
    d=urllib.request.urlopen(urllib.request.Request(f'https://storage.googleapis.com/storage/v1/b/theorem-build-io/o/{urllib.parse.quote(o,safe="")}?alt=media',headers={'Authorization':'Bearer '+tok}),timeout=50).read(); z=tarfile.open(fileobj=io.BytesIO(d))
    st={x:{c['case']:c['status'] for c in map(json.loads,filter(None,z.extractfile(x).read().decode().split('\n'))) if 'case' in c} for x in z.getnames() if x.endswith('/go-cases.jsonl')}; return st,f'gs://theorem-build-io/{o}, sha256 {hashlib.sha256(d).hexdigest()}'
def need(st,names,k):
    bad=[(n,[st[x].get(n) for x in st if n in st[x]]) for n in names if [st[x][n] for x in st if k in x and n in st[x]]!=['pass']]; print('BAD',bad); assert not bad
rd=lambda n:open(f'{R}{n}-63f960f3.txt').read().rstrip('\n'); gen=lambda r:re.search(r'streamConfigGeneration = (\d+)',g('show',r+':packages/envoy/internal/bus/stream.go'))[1]; assert (gen(H),gen(M))==('10','9')
head=f"For the head {H} of cybermonklabs/legion#15475 (tree {T}), against Verification v52 and spec v39, 2026-12-29. It is 129c3d98 merged with main {M[:8]}, with one block of packages/envoy/scripts/lib/callout-stack.sh joined by hand. 129c3d98 is 7ad9d627 merged with main {g('rev-parse',N+'^2')[:8]}, with one import line that main's own API test message_queue_publish_test.go lacked. 7ad9d627 is fc300791 merged with main {g('rev-parse',P+'^2')[:8]}, with one import block of internal/dispatch/outbox/publisher_test.go joined by hand.\n\n"
q='In the record there, quoted in full, "this head" is 63f960f3 and main is 08401619:\n\n'; o={}
if K=='cstream':
    roots=sorted(json.load(open(W+'/jobs/63f960f3/plan-rest.json'))['positive'][0]['roots']); two=['TestOwningStreamHandlesTheLegacyConsumerCap','TestTheListenerServesTheStreamOnA210ServerAsAtTheBase']; assert len(roots)==10
    b,ub=part(P,'l1'); need(b,two,'/legacycap/')
    X=W+'/arch/58112fc8/rest'; rows={r['label']:r for r in json.load(open(X+'/order-proof/summary.json'))}; p=rows['pos-bus-stream']; assert sorted(p['passed'])==roots and p['ok'] and not(p['failed'] or p['skipped'] or p['race']); want={'s1':4,'s2':1,'s3':1}
    fl={k:sorted(x for x in rows[k]['failed'] if '/' not in x) for k in want}; ln={k:' / '.join(sorted({re.sub(r'^\S+: ','',x) for x in rows[k]['lines']})) for k in want}; assert all(rows[k]['ok'] and rows[k]['rc']==1 and len(fl[k])==n and not rows[k]['build_failed'] for k,n in want.items()),fl; print('BAD []',fl)
    ur=open(X+'/url').read().split(); ur=f'{ur[0]}, sha256 {ur[1]}'; old=rd('cstream-nc'); k3=old[old.index(' On nats-server 2.10.29, through'):old.index('\ngs://')]
    o={'cstream-obs':head+f"""AT THIS HEAD: go test -race by name in internal/bus, on a real nats-server 2.15.4 (10): {', '.join(roots)}. 10 of 10 passed, none skipped, no data race. {ur}.
Generations: this head's streamConfigGeneration is {gen(H)}; main's is {gen(M)} at {M[:8]}.

RUN AT 7ad9d627, two merges of main before this head, by bazel test --config=ci, uncached: internal/bus/legacycap on the pinned nats-server 2.10.29 (2), each name read as passed in the test's result file: {', '.join(two)}. {ub}. Since then no file of internal/bus differs.

CARRIED FROM 63f960f3 (result 987895c0): the drive of real listeners, whose rollback was to main's build at 08401619. No function of internal/bus/stream.go differs since; reconnecting.go, stream_batched.go and keeper.go are the same. What main changed in the bus since is how a stored publish and a role request report a refusal (nats.go, denials.go, dispatch_requests.go), the log lines of refused calls to the presence bucket (connect.go, bucket_grant.go), and a private topic prefix; in the listener, what a role's new holder is handed when it takes a claim over (role_handover.go, role_takeover.go, api.go) and broker settings, neither of which the drive uses; in dev-stack.sh, a WebSocket port for a stack with callout, which the drive's has not. Independent readers (CarryFf0f, CarryM1) read these merges against the drive. """+q+rd('cstream-obs')+'\n','cstream-nc':f"""AT THIS HEAD, three controls, the tester's own edits as Go overlays, each failing as the check says. {ur}.
1. The writer updates the stream through nats.go's legacy StreamConfig: {', '.join(fl['s1'])} fail: {ln['s1']}
2. The writer sets allow_batched itself: {fl['s2'][0]} fails: {ln['s2']}
3. The listener fails its start where the server knows no fast batch. In process: {fl['s3'][0]} fails: {ln['s3']}

CARRIED FROM 63f960f3 (result 987895c0), since the function that the control edits and the test are the same: the third on nats-server 2.10.29.{k3}
gs://theorem-build-io/out/legion/20261228T233824Z-63f960f30c2d-dbf8/artifacts.tar.gz, sha256 38a1a78cc61e76d5073397139ffc5f08c092ddcf85b94e6a88a649859351796a.
"""}
else:
    a,ua=part(H,'a1'); need(a,['TestOnlyTheBusImportsOrbit'],'/orbitimports/')
    o={'cimport-obs':head+f"AT THIS HEAD: bazel test --config=ci of //packages/envoy/internal/orbitimports:orbitimports_test in a full checkout, unedited: PASSED (TestOnlyTheBusImportsOrbit, uncached).\n{ua}.\n",'cimport-nc':"CARRIED FROM 63f960f3 (result 9d36aa6e): the rule's file is the same at this head, and each control plants a file of its own. "+q+rd('cimport-nc')+'\n'}
for k,v in o.items(): open(f'{R}{k}-{S}.txt','w').write(v); print(k,len(v))
