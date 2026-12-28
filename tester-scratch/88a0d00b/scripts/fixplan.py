"""fixplan.py <full repaired head> <unrepaired head>: the end-to-end stop cases on Dispatch's own wiring and the planted faults of the repair, as plan-fix.json, and mutfix.tar.gz with j01, at jobs/<8 digits>."""
import json,os,re,subprocess,sys,tarfile
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); C=W+'/trial'; H,U=sys.argv[1:]; S=H[:8]; J=f'{W}/jobs/{S}'; D=f'{W}/mutfix-{S}'; os.makedirs(J,exist_ok=True)
subprocess.run(['rm','-rf',D]); g=lambda r,f:subprocess.run(['git','-C',C,'show',f'{r}:packages/envoy/{f}'],capture_output=True,text=True,check=True).stdout
def one(s,a,b): assert s.count(a)==1,(s.count(a),a[:90]); return s.replace(a,b)
def put(name,files):
    for f,s in files.items(): p=f'{D}/{name}/{f}'; os.makedirs(os.path.dirname(p),exist_ok=True); open(p,'w').write(s)
    json.dump({'files':list(files)},open(f'{D}/{name}/files.json','w'))
RO,SA,SP,LT='internal/dispatch/outbox/role.go','internal/dispatch/outbox/send_answer.go','internal/dispatch/outbox/stop_pass.go','cmd/dispatch/outbox_connection_live_test.go'
# the end-to-end case, appended to the rig's own file, with the first process's stop reachable
lt=one(g(H,LT),"	startup.startOutbox(startup.openOutboxPools())\n	t.Cleanup(func() {\n		cancel()\n","	startup.startOutbox(startup.openOutboxPools())\n	zzStops.Store(startup, cancel)\n	t.Cleanup(func() {\n		cancel()\n")
lt+='''
var zzStops sync.Map

func TestZZAStopDuringAKeepsHandoverKeepsTheOrderAtTheHolder(t *testing.T) {
	t.Parallel()
	for _, cut := range []struct {
		name, machine string
		hold          func(t *testing.T, pair *outboxReadsPair) *testnats.Withheld
	}{
		{"at the lane's read", "outbox-stop-read", func(t *testing.T, pair *outboxReadsPair) *testnats.Withheld {
			return pair.withholdRead(t, bus.KeptRoleSubject(readsRole))
		}},
		{"at the forward", "outbox-stop-forward", func(t *testing.T, pair *outboxReadsPair) *testnats.Withheld {
			held := pair.outbox.Withhold(contracts.LegacyAgentSubject(readsHolder), "")
			t.Cleanup(held.Drop)
			return held
		}},
	} {
		t.Run(cut.name, func(t *testing.T) {
			t.Parallel()
			pair := startOutboxReadsPair(t, cut.machine)
			kept, keep := pair.claimUnderAHeldKeep(t)
			held := cut.hold(t, pair)
			keep.Release()
			testwait.Receive(t, "the handover held "+cut.name, held.Held())
			next := pair.write(t, "next")
			stop, _ := zzStops.Load(pair.first)
			stop.(context.CancelFunc)()
			testwait.Receive(t, "the first process's outbox stopped", pair.first.outboxStopped)
			awaitPublishing(t, "the second process taking the publisher hold", pair.second)
			pair.awaitPublished(t, kept, next)
			pair.requireHolderSent(t, "after the stop", kept, next)
			held.Release()
			last := pair.write(t, "last")
			pair.awaitPublished(t, last)
			pair.requireHolderSent(t, "after the stopped handover's own message was let through", kept, next, last)
			requireStoredOnceInOrder(t, pair.server.AdminURL, "T-1", []model.Event{kept, next, last})
		})
	}
}
'''
if '\n\t"sync"\n' not in lt: lt=one(lt,'\n\t"testing"\n','\n\t"sync"\n\t"testing"\n')
ro,sa,sp=g(H,RO),g(H,SA),g(H,SP)
# no repair: a cut handover answers nil again
unrep=one(ro,'''	if ended := ctx.Err(); ended != nil {
		return fmt.Errorf(cut, role, item.EventID, ended, err)
	}
''','')
unrep=one(unrep,'''	err := handOverKeptCopy(ctx, deps, sender, role, item, keptAt, handed)
	if err == nil {
''','''	err := handOverKeptCopy(ctx, deps, sender, role, item, keptAt, handed)
	if err == nil || lostToContextEnd(ctx, err) {
''')
put('z0',{LT:lt}); put('z1',{LT:lt,RO:unrep})
put('k1',{RO:unrep})
# the first form of the repair: the stop gives a keep back, the source still answers nil
stop=one(sp,'				send.answer = failedAnswer(<-send.answer)\n','				answer := <-send.answer\n				if send.dest.forward != nil && send.dest.forward.keptFor != "" {\n					answer = bus.ErrWindowStopped\n				}\n				send.answer = failedAnswer(answer)\n')
put('k2',{RO:unrep,SP:stop})
# the end is looked at before the probe and not after it
early=one(ro,'''	if ended := ctx.Err(); ended != nil {
		return fmt.Errorf(cut, role, item.EventID, ended, err)
	}
''','')
i=early.index('	const cut = '); k=early.index('	if ctx.Err() == nil {\n',i)
early=early[:k]+'''	if ended := ctx.Err(); ended != nil {
		return fmt.Errorf(cut, role, item.EventID, ended, err)
	}
'''+early[k:]
put('k3',{RO:early})
put('k4',{RO:one(ro,'range []error{bus.ErrWindowDeadline, bus.ErrReplyPathShut}','range []error{}')})
f='cmd/dispatch/startup_outbox.go'; s=g(H,f); a='deps.Publisher, deps.KeptLanes, deps.LaneWindow = replyPath, replyPath, startup.outboxLaneWindow'
put('j01',{f:one(s,a,a.replace('replyPath, replyPath,','replyPath, startup.natsClient,'))})
T='TestAStoppedPassSettlesEachSendByWhatCameBeforeTheStop'; Z='TestZZAStopDuringAKeepsHandoverKeepsTheOrderAtTheHolder'; ob='internal/dispatch/outbox'
tree=subprocess.run(['git','-C',C,'rev-parse',H+'^{tree}'],capture_output=True,text=True,check=True).stdout.strip()
plan=dict(head=H,tree=tree,positive=[dict(label='z0',pkg='cmd/dispatch',roots=[Z],args=['-race','-count=5','-timeout','600s'],laid='z0')],
 controls=[dict(label='z1',mutant='z1',pkg='cmd/dispatch',roots=[Z],args=['-timeout','300s'])]+[dict(label=k,mutant=k,pkg=ob,roots=[T],args=['-timeout','300s']) for k in('k1','k2','k3','k4')]+[dict(label='j01',mutant='j01',pkg='cmd/dispatch',roots=['TestAKeptCopyReachesItsHolderInOrderWhileDispatchsSharedConnectionIsCut'],args=['-timeout','300s'])])
json.dump(plan,open(J+'/plan-fix.json','w'),indent=1)
with tarfile.open(J+'/mutfix.tar.gz','w:gz') as t:
    for n in sorted(os.listdir(D)): t.add(f'{D}/{n}',arcname=n)
print('faults',sorted(os.listdir(D)))
