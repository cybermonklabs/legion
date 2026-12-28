"""inputs.py <clean checkout of the head> <clone> <base> <main>: for each group of the checks, the files main changed that its test binary is built from."""
import json,os,re,subprocess,sys
C,G,B,M=sys.argv[1:]; C=os.path.realpath(C)
ch=subprocess.run(['git','-C',G,'diff','--name-only',B,M],capture_output=True,text=True,check=True).stdout.split('\n')
env=dict(os.environ,GOWORK='off'); env.pop('GOFLAGS',None)
P={'outbox':('packages/envoy','natslive','./internal/dispatch/outbox'),'bus':('packages/envoy','natslive','./internal/bus'),'cmd-dispatch':('packages/envoy','multiprocess','./cmd/dispatch'),'cmd-listener':('packages/envoy','natslive','./cmd/listener'),'natsgrant':('packages/envoy','natslive','./natsgrant'),'duty':('packages/envoy','natslive','./internal/dispatch/duty'),'textcheck':('packages/envoy','','./internal/textcheck'),
'infra-core':('packages/envoy/infra','','./core'),'infra-aws':('packages/envoy/infra','','./aws'),'infra-gcp':('packages/envoy/infra','','./gcp')}
for n,(d,t,p) in P.items():
    r=subprocess.run(['go','list','-deps','-test','-tags',t,'-f','{{if not .Standard}}{{.Dir}}|{{.ForTest}}{{end}}',p],cwd=f'{C}/{d}',env=env,capture_output=True,text=True)
    if r.returncode: print(n,'ERR',r.stderr[:300]); continue
    D={l.split('|')[0][len(C)+1:] for l in r.stdout.split('\n') if l.startswith(C+'/')}
    own=os.path.normpath(f'{d}/{p}')
    hit=[]
    for f in ch:
        if not f: continue
        x=os.path.dirname(f)
        if x==own and not f.endswith('.md'): hit.append(f); continue
        if f.endswith('_test.go') or f.endswith(('.md','.bazel','.txt','.tsv')): continue
        while x and x not in D: x=os.path.dirname(x)
        if x and '/testdata/' not in f: hit.append(f)
    print(f'== {n}: {len(D)} packages, {len(hit)} changed inputs'); [print('  ',h) for h in hit]
