import re,statistics as st,subprocess
runs={}
for n in ('dh1','dh2','od','dm1','dm2'):
    t=open(n+'.out',errors='replace').read(); d={}
    for m in re.finditer(r'^ *--- (?:PASS|FAIL): (\S+) \(([0-9.]+)s\)',t,re.M): d[m[1]]=float(m[2])
    runs[n]=d
src=subprocess.run(['git','-C','neworders','grep','-nE','^func (Test\\w+|\\w+)\\(','0a726ed4fda0','--','packages/daemon/internal/daemon/*_test.go'],capture_output=True,text=True).stdout
fileof={}
for l in src.splitlines():
    m=re.match(r'[^:]+:([^:]+):\d+:func (Test\w+)\(',l)
    if m: fileof[m[2]]=m[1]
text={}
def body(name):
    f=fileof.get(name)
    if not f: return ''
    if f not in text: text[f]=subprocess.run(['git','-C','neworders','show','0a726ed4fda0:'+f],capture_output=True,text=True).stdout
    m=re.search(r'^func '+name+r'\(.*?^}',text[f],re.M|re.S); return m[0] if m else ''
base={k:(runs['dm1'][k]+runs['dm2'][k])/2 for k in runs['dm1'] if k in runs['dm2']}
leaf=[k for k in base if base[k]>=0.3 and not any(o.startswith(k+'/') for o in base)]
inl=open('od.out',errors='replace').read()
withd={k for k in leaf if re.search(r'DispatchServer|dispatchRig|realDispatch|newTypedPlanRig|newAttestationRig|tasksRig|TypedPlanRig|startDispatch|DISPATCH_BINARY|dispatchtest\.(Start|New)Server',body(k.split('/')[0]))}
for lab,g in (('with a Dispatch server (by name of the rig)',[k for k in leaf if k in withd]),('without',[k for k in leaf if k not in withd])):
    print(f'{lab}: {len(g)} tests')
    for n in ('dh1','dh2','od'):
        r=[runs[n][k]/base[k] for k in g if k in runs[n]]
        if r: print(f'   {n}/main median {st.median(r):.2f}  (from {min(r):.2f} to {max(r):.2f}), sum {sum(runs[n][k] for k in g if k in runs[n])/sum(base[k] for k in g if k in runs[n]):.2f}')
print('dm1/dm2 spread, same commit: median %.2f'%st.median([runs['dm1'][k]/runs['dm2'][k] for k in leaf]))
print('with:',sorted({k.split('/')[0] for k in withd}))
print('without, the longest:',sorted({k.split('/')[0] for k in leaf if k not in withd},key=lambda x:-max(base[k] for k in leaf if k.split('/')[0]==x))[:8])
