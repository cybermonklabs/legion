"""partaplan.py <full head of part A> <full main it stands on>: the bus, hold and grant cases with the eight bus faults (plan-main.json) and the import rule with the 2.10.29 listener case (labelsall.sh), at jobs/<8 digits>, uploaded. The faults come from 84a360d5, so each file they replace must be the same there."""
import hashlib,json,os,subprocess,sys,tarfile,urllib.parse,urllib.request
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); A,M=sys.argv[1:]; S=A[:8]; J=f'{W}/jobs/{S}'; C=W+'/trial'; os.makedirs(J,exist_ok=True); g=lambda *a:subprocess.run(['git','-C',C,*a],capture_output=True,text=True)
T=g('rev-parse',A+'^{tree}').stdout.strip(); P=W+'/jobs/84a360d5'; L=lambda n:json.load(open(f'{P}/plan-{n}.json'))['positive']
pos=L('bus')+[x for x in L('outbox') if x['label']=='pos-duty']+[x for x in L('new') if x['label'] in('edited-bus','edited-natsgrant')]
cs=[c for c in json.load(open(W+'/plan45-84a360d5.json'))['controls'] if c['label'] in('c15','c19','x11','x13','x15','s1','s2','s3')]; assert len(cs)==8
for c in cs:
    for f in json.load(open(f"{W}/mut-84a360d5/{c['mutant']}/files.json"))['files']: assert g('diff','--quiet','84a360d5',A,'--','packages/envoy/'+f).returncode==0,(c['label'],f)
for x in pos:
    names=set(l.split('func ')[1].split('(')[0] for l in g('grep','-hE','^func Test',A,'--',f"packages/envoy/{x['pkg']}").stdout.splitlines()); miss=[t for t in x['roots'] if t not in names]; assert not miss,(x['label'],miss)
json.dump(dict(head=A,tree=T,positive=pos,controls=cs),open(J+'/plan-main.json','w'),indent=1)
with tarfile.open(J+'/mut45.tar.gz','w:gz') as t:
    for k in sorted({c['mutant'] for c in cs}): t.add(f'{W}/mut-84a360d5/{k}',arcname=k)
s=open(W+'/jobs/c75a7308/labelsall.sh').read(); l='run_label outbox-natslive-head 0 //packages/envoy/internal/dispatch/outbox:outbox_natslive_test\n'; assert s.count(l)==1; open(J+'/labelsall.sh','w').write(s.replace(l,'')); open(J+'/order45.py','w').write(open(P+'/order45.py').read()); open(J+'/ids','w').write(f'{A} {T} {M} {M}\n')
q=lambda u,d=None,h={}:json.load(urllib.request.urlopen(urllib.request.Request(u,data=d,headers=h),timeout=40))
tok=q('http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token',h={'Metadata-Flavor':'Google'})['access_token']
for x in('plan-main.json','mut45.tar.gz','labelsall.sh','order45.py'):
    d=open(f'{J}/{x}','rb').read(); n=f'infra/INFRA-9586/tester-{S}/{x}'
    z=q('https://storage.googleapis.com/upload/storage/v1/b/theorem-build-io/o?uploadType=media&name='+urllib.parse.quote('in/'+n,safe=''),d,{'Authorization':'Bearer '+tok}); open(f'{J}/{x}.ref','w').write(f"{n}#{z['generation']}@{hashlib.sha256(d).hexdigest()}\n")
print('STAGED',S,[(x['label'],len(x['roots'])) for x in pos],[c['label'] for c in cs])
