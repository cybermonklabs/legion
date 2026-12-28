"""wakeplan.py <full head>: the two halves of the wake repair of outbox/lease.go taken out, one at a time, as plan-wake.json and mutwake.tar.gz at jobs/<8 digits>. w1: the watcher signals before it takes the next channel (504525e2's and main's order). w2: the first channel is taken in the watcher's goroutine, not before the publisher's first turn."""
import json,os,subprocess,sys,tarfile
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); H=sys.argv[1]; S=H[:8]; J=f'{W}/jobs/{S}'; C=W+'/trial'; D=f'{W}/mutwake-{S}'
f='internal/dispatch/outbox/lease.go'; g=lambda *a:subprocess.run(['git','-C',C,*a],capture_output=True,text=True,check=True).stdout; s=g('show',f'{H}:packages/envoy/{f}')
def one(s,a,b): assert s.count(a)==1,(s.count(a),a); return s.replace(a,b)
F={'w1':one(s,'			changed = o.deps.Publisher.ConnectionChanged()\n			o.signal()\n','			o.signal()\n			changed = o.deps.Publisher.ConnectionChanged()\n'),
   'w2':one(s,'		changed := o.deps.Publisher.ConnectionChanged()\n		wg.Go(func() { o.wakeOnConnectionChange(ctx, changed) })\n','		wg.Go(func() { o.wakeOnConnectionChange(ctx, o.deps.Publisher.ConnectionChanged()) })\n')}
for n,t in F.items(): os.makedirs(f'{D}/{n}/'+os.path.dirname(f),exist_ok=True); open(f'{D}/{n}/{f}','w').write(t); json.dump({'files':[f]},open(f'{D}/{n}/files.json','w'))
roots=sorted({t for p in('outbox','main') for x in json.load(open(f'{J}/plan-{p}.json'))['positive'] if x['pkg']=='internal/dispatch/outbox' and x['label'] in('pos-outbox-order','base-outbox') for t in x['roots']})
new='TestAConnectionChangeWhileTheWatcherTakesItsNextChannelWakesTheHolder'
print('new test among the roots:',new in roots,len(roots))
json.dump(dict(head=H,tree=g('rev-parse',H+'^{tree}').strip(),positive=[dict(label='wake10',pkg='internal/dispatch/outbox',roots=[new],args=['-timeout','300s','-count=10','-race'])],controls=[dict(label='w1',mutant='w1',pkg='internal/dispatch/outbox',roots=[new],args=['-timeout','120s']),dict(label='w2',mutant='w2',pkg='internal/dispatch/outbox',roots=sorted(set(roots)|{new}),args=['-timeout','900s'])]),open(J+'/plan-wake.json','w'),indent=1)
with tarfile.open(J+'/mutwake.tar.gz','w:gz') as t:
    for n in F: t.add(f'{D}/{n}',arcname=n)
