"""mkrelease.py: writes the overlays st3 to st5 at clone2's head: st3 stalls the sender 30 ms before message 18, st4 adds 60 ms between the end of a hold and the return of its messages, st5 is that alone."""
import json,os
n=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); C=n+'/clone2/packages/envoy/'
wb='internal/bus/window_batch.go'; px='internal/testnats/proxy.go'; W=open(C+wb).read(); P=open(C+px).read()
a='\tfor i, msg := range messages {\n\t'; r='func (w *Withheld) Release() {\n\tw.proxy.stopWithholding(w)\n'
assert W.count(a)==1 and P.count(r)==1
late=W.replace(a,a+'\tif i == 17 {\n\t\t\ttime.Sleep(30 * time.Millisecond)\n\t\t}\n\t'); gap=P.replace(r,r+'\ttime.Sleep(60 * time.Millisecond)\n')
for name,fs in {'st3':{wb:late},'st4':{wb:late,px:gap},'st5':{px:gap}}.items():
    rep={}
    for f,t in fs.items():
        p=f'{n}/mut-stall/{name}/{f}'; os.makedirs(os.path.dirname(p),exist_ok=True); open(p,'w').write(t); rep[C+f]=p
    json.dump({'Replace':rep},open(f'{n}/mut-stall/{name}.json','w'))
