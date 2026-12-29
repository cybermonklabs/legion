"""remut.py <full head> <out dir>: every planted fault (mut-all, made on 5678348a) merged three-way onto a head's files; writes the mutants and plan-ctl.json with their cases. Names each that conflicts, changes nothing, or is no Go."""
import json,os,re,shutil,subprocess,sys,tarfile,io
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); H,OUT=sys.argv[1:3]; C=W+'/trial'; B='5678348a5594c3b27c68196e1fad98afa444402e'; J=W+'/jobs/5678348a'
def tree(r,ds):
    z=subprocess.run(['git','-C',C,'archive',r,*ds],capture_output=True,check=True).stdout
    with tarfile.open(fileobj=io.BytesIO(z)) as t: return {m.name[len('packages/envoy/'):]:t.extractfile(m).read().decode(errors='replace') for m in t.getmembers() if m.isfile() and m.name.endswith('.go')}
D=['packages/envoy/'+d for d in('internal/dispatch/outbox','internal/bus','cmd/dispatch','natsgrant','internal/dispatch/duty','internal/testnats','internal/roles')]; b,h=tree(B,D),tree(H,D)
ctl={c['label']:c for c in json.load(open(W+'/plan45-5678348a.json'))['controls']}
for f in('faults','fix','waiting'): 
    for c in json.load(open(f'{J}/plan-{f}.json'))['controls']: ctl[c['label']]=c
shutil.rmtree(OUT,ignore_errors=True); os.makedirs(OUT); rep={'ok':[],'by hand':[],'nothing':[],'new file only':[]}
def write(p,s): os.makedirs(os.path.dirname(p),exist_ok=True); open(p,'w').write(s)
for k,c in sorted(ctl.items()):
    m=c['mutant']; fs=json.load(open(f'{W}/mut-all/{m}/files.json'))['files']; st='nothing'; note=''
    for f in fs:
        mu=open(f'{W}/mut-all/{m}/{f}').read()
        if f not in b or f not in h: note+=f' {f}: not in '+('base' if f not in b else 'head'); write(f'{OUT}/{m}/{f}',mu); st='by hand' if f in b else st; continue
        d=f'{OUT}/.t'; os.makedirs(d,exist_ok=True); [open(f'{d}/{n}','w').write(s) for n,s in(('h',h[f]),('b',b[f]),('m',mu))]
        r=subprocess.run(['git','merge-file','-p','-q',f'{d}/h',f'{d}/b',f'{d}/m'],capture_output=True,text=True); s=r.stdout
        if r.returncode: st='by hand'; note+=f' {f}: {r.returncode} conflicts'
        elif s!=h[f] and st!='by hand': st='ok'
        write(f'{OUT}/{m}/{f}',s)
        if not r.returncode and subprocess.run(['gofmt','-l',f'{OUT}/{m}/{f}'],capture_output=True,text=True).stderr: st='by hand'; note+=' no Go'
    json.dump({'files':fs},open(f'{OUT}/{m}/files.json','w')); rep[st].append(k+(note and ' ('+note.strip()+')'))
shutil.rmtree(f'{OUT}/.t',ignore_errors=True); names={re.search(r'func (Test\w+)',l)[1] for f,s in h.items() if f.endswith('_test.go') for l in s.split('\n') if l.startswith('func Test')}
miss={k:[t for t in c['roots'] if t not in names] for k,c in ctl.items()}; miss={k:v for k,v in miss.items() if v}; json.dump(list(ctl.values()),open(OUT+'/plan-ctl.json','w'),indent=1)
print('faults',len(ctl),{k:(len(v),v if k!='ok' else '') for k,v in rep.items()}); print('cases that the head has not',miss)
