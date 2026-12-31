"""mkctl.py: writes one patch per fault of Verification v73 against the head in src, in ctl/, and plan.tsv: label, number, package, tests, race."""
import os,re,subprocess,sys,shutil
G=os.path.dirname(os.path.abspath(__file__)); S=G+'/src'; C=G+'/ctl'; P='packages/envoy/'
Q='/legion/scratch/tmp/infra9586-tester-next-XAoNBp/final/bc29142b/control-prep/0868b997'
B=P+'internal/bus/'; O=P+'internal/dispatch/outbox/'
def git(*a,**k): return subprocess.run(['git','-C',S,*a],capture_output=True,text=True,**k)
BASE=git('status','--porcelain','--',P+'internal/bus',P+'internal/dispatch/outbox',P+'internal/dispatch/duty',P+'cmd/dispatch').stdout
if BASE: git('checkout','-q','HEAD','--',P+'internal/bus',P+'internal/dispatch/outbox',P+'internal/dispatch/duty',P+'cmd/dispatch')
keep={f:open(C+'/'+f).read() for f in ('row-close.patch','row-close-fault.patch') if os.path.exists(C+'/'+f)}
shutil.rmtree(C,ignore_errors=True); os.makedirs(C); [open(C+'/'+f,'w').write(t) for f,t in keep.items()]; plan=[]; bad=[]
def edit(rows):
    for f,old,new in rows:
        s=open(S+'/'+f).read(); n=s.count(old)
        if n!=1: raise SystemExit(f'{f}: {n} places for {old[:90]!r}')
        open(S+'/'+f,'w').write(s.replace(old,new))
def ctl(label,number,pkg,tests,rows=None,old=None,race=''):
    files=sorted({f for f,_,_ in rows or []})
    if old:
        files=sorted(set(re.findall(r'^\+\+\+ b/(\S+)',open(Q+'/'+old).read(),re.M)))
        r=git('apply',Q+'/'+old)
        if r.returncode: bad.append((label,'does not apply',r.stderr[:200])); return
    try:
        if rows: edit(rows)
        d=git('diff','--',*files).stdout; assert d,label
        open(f'{C}/{label}.patch','w').write(d)
    except SystemExit as e: bad.append((label,str(e))); return
    finally: git('checkout','-q','HEAD','--',*files)
    where=S+'/'+P+pkg
    text=''.join(open(where+'/'+f).read() for f in os.listdir(where) if f.endswith('_test.go'))
    for t in tests:
        if not re.search(r'^func '+t+r'\(',text,re.M): bad.append((label,pkg,t))
    plan.append('\t'.join([label,number,pkg,'^('+'|'.join(tests)+')$',race]))
ob,bu,cd='internal/dispatch/outbox','internal/bus','cmd/dispatch'
gate='	if !takesFastBatch(version) {\n		return versionRead, ErrServerTakesNoBatch\n	}\n'
nogate=[(B+'window_batch.go',gate,'	_, _ = version, versionRead\n')]
softlost=[(O+'lane_window_fixture_test.go','		t.Fatalf("the 5th event has %+v, want it backed off once its send was lost", row)','		t.Errorf("the 5th event has %+v, want it backed off once its send was lost", row)')]
give='		give(w.publishBatch(batchCtx, messages, answers))\n'
plain='''
func (w *window) zzPlainRun(items []BatchItem) BatchOutcome {
	out := BatchOutcome{Sent: len(items)}
	answers := make([]<-chan error, len(items))
	for i, item := range items {
		answers[i] = w.PublishStoredAsync(item.Subject, item.Item, item.MsgID)
	}
	var first error
	for i, answer := range answers {
		if err := <-answer; err != nil && first == nil {
			first = err
		} else if first == nil {
			out.Stored = i + 1
		}
	}
	if first != nil {
		out.Err = &BatchStopError{Cause: first}
	}
	return out
}

func takesFastBatch(version string) bool {'''
def plainrun(when): return [(B+'window_batch.go',give,'		if '+when+' {\n			give(w.zzPlainRun(items))\n			return\n		}\n'+give),(B+'window_batch.go','\nfunc takesFastBatch(version string) bool {',plain)]
strs=[(B+'window_batch.go','	"fmt"\n\n	"github.com/nats-io/nats.go"\n','	"fmt"\n	"strings"\n\n	"github.com/nats-io/nats.go"\n')]
able='	return s.dest.forward == nil && s.dest.intent == nil && s.dest.postIntentComment == "" &&\n		(s.after == nil || s.after.passed()) && !s.event.mayBeSent\n'
def batchable(new): return [(O+'lane_batch.go',able,new)]
item='		items[i] = storedCopy(send.dest.subject, routedEnvelope(send))\n'
fwd=item+'		if send.dest.forward != nil {\n			items[i] = storedCopy(contracts.LegacyAgentSubject(send.dest.forward.holder), routedEnvelope(send))\n		}\n'
imp=[(O+'lane_batch.go','	"github.com/sjawhar/envoy/internal/bus"\n','	"github.com/sjawhar/envoy/internal/bus"\n	"github.com/sjawhar/envoy/internal/contracts"\n')]
W='TestALaneWindowKeepsItsOrderThroughAFailedSend'; R='TestAStoppedLaneRunReplaysItsSuffixBeforeTheNextRunBatches'
ctl('c01','1',ob,[R,W],plainrun('len(messages) > 0'))
ctl('c02','2',ob,[R],[(B+'batch_send.go','		jetstreamext.WithFastPublisherErrorHandler(func(err error) {','		jetstreamext.WithFastPublisherContinueOnGap(true),\n		jetstreamext.WithFastPublisherErrorHandler(func(err error) {')])
ctl('c03','3',ob,[R],old='batch/patches/c03.patch')
ctl('c04','4',ob,[W],[(B+'window_batch.go','			return refuseItem(err)\n		}\n		messages[i] = msg\n','			return refuseItem(err)\n		}\n		msg.Header.Del(nats.MsgIdHdr)\n		messages[i] = msg\n')])
ctl('c05','5',ob,[W],[(O+'lane_batch.go','		deps.replaceRefused(run[i], err)\n		items[i] = storedCopy(run[i].dest.subject, routedEnvelope(run[i]))\n		standIns = append(standIns, i)\n','		items[i].Item.Payload = "mutant-empty-place"\n'),
  (B+'batch_send.go','		b.outcome.Sent++\n		var err error\n','		if strings.Contains(string(msg.Data), "mutant-empty-place") {\n			msg.Subject = "mutant.empty.place"\n		}\n		b.outcome.Sent++\n		var err error\n'),(B+'batch_send.go','	"fmt"\n	"sync"\n','	"fmt"\n	"strings"\n	"sync"\n')])
ctl('c06','6',ob,['TestALaneSendsOneAtATimeWhileTheStreamRefusesBatchesAndBatchesOnceItTakesThem'],old='lanes-2/patches/c06.patch')
ctl('c07','7',ob,[W],[(O+'batch.go','issueRun(ctx, deps, sender, c, window); issued','issueRun(ctx, deps, sender, c, window, chains); issued'),
  (O+'lane_batch.go','c *chain, window int) (bool, <-chan bus.BatchOutcome) {','c *chain, window int, chains []*chain) (bool, <-chan bus.BatchOutcome) {'),
  (O+'lane_batch.go','	items := make([]bus.BatchItem, len(run))\n','	for _, other := range chains {\n		if other != c && other.owner == c.owner && other.next < len(other.sends) && other.sends[other.next].dest.forward != nil && !other.sends[other.next].batched {\n			run = append(run[:len(run):len(run)], other.sends[other.next])\n			break\n		}\n	}\n	items := make([]bus.BatchItem, len(run))\n'),(O+'lane_batch.go',item,fwd)]+imp)
ctl('c08','8',ob,['TestAnOldServerGetsNoFastBatch'],nogate+softlost)
ctl('c09','9',ob,['TestAnOldServerGetsNoFastBatch','TestAnOldServerWhoseStreamReportsNoAllowBatchedGetsNoFastBatch'],nogate+softlost+[(B+'window_batch.go','	return w.batchGateRead, w.batchGateErr\n','	_ = w.batchGateErr\n	return w.batchGateRead, nil\n')])
ctl('c10','10',cd,['TestASessionsForgedCommitAnswerCountsNoOutboxEventPublished'],old='command-4/patches/c10.patch')
PR=['TestTheOutboxSendsNothingWhileItsInboxIsRefused','TestTheProbesFollowTheReplyPathUntilItsFirstConfirmation']
ctl('c11','11',cd,PR[:1]+['TestAStartingDispatchWhoseInboxIsRefusedNeverAnswersReady']+PR[1:],old='command-1/patches/c11.patch')
ctl('c12','12',cd,['TestALostOutboxConnectionLeavesDispatchReady'],old='command-1/patches/c12.patch')
ctl('c13','13',cd,['TestADispatchStartedWhileNATSIsDownServesAndItsOutboxSendsOnceConfirmed'],old='command-1/patches/c13.patch')
GW='TestAGrantWithdrawnMidScanStopsTheScanUntilTheReplyPathConnectsAgain'
ctl('c14','14',cd,[GW],[(B+'async.go','	return &window{client: c, deadline: deadline, fence: fence,','	if fence != nil {\n		open := fence()\n		fence = func() bool { return open }\n	}\n	return &window{client: c, deadline: deadline, fence: fence,')])
ctl('c15','15',bu,['TestTheReplyPathStateTable'],[(B+'reply_path.go','	return r.up && ev.held && ev.life == r.life && ev.seq >= r.barrier\n','	return r.up && ev.held\n'),(B+'reply_path.go','		case r.state == ReplyRefused:\n			r.reconnectDue = true\n		default:\n','		default:\n')])
ctl('c16','16',cd,['TestALostOutboxConnectionLeavesDispatchReady'],old='command-2/patches/c16.patch')
ctl('c17','17',ob,['TestASinglePublishTimingOutAfterTheStopIsReleasedNotBackedOff'],old='lanes-3/patches/c17.patch')
ctl('c18','18',cd,[GW],old='command-2/patches/c18.patch')
ctl('c19','19',bu,['TestARefusalQueuedBeforeAReconnectCountsInItsOwnLife'],[(B+'reply_path.go','	ev := replyEvent{kind: refusalCalled, conn: nc, life: rp.rec.life, subject: subject, reason: reason}\n','	if rp.rec.pin != nil && !lifeCurrent(rp.rec.pin.Life()) {\n		rp.rec.zzLate = reason\n		rp.mu.Unlock()\n		return\n	}\n	ev := replyEvent{kind: refusalCalled, conn: nc, life: rp.rec.life, subject: subject, reason: reason}\n'),(B+'reply_path.go','	refusedTicks int\n}\n','	refusedTicks int\n	zzLate       string\n}\n'),(B+'reply_path.go','	r.barrier = r.seq\n	return r\n}\n\nfunc (r replyRecord) ended()','	r.barrier = r.seq\n	if r.zzLate != "" {\n		r = r.refused(r.zzLate)\n		r.zzLate = ""\n	}\n	return r\n}\n\nfunc (r replyRecord) ended()')])
ctl('c20','20',ob,['TestEveryEventCommittedBeforeATakeGoesAlone','TestEachTakeByOneProcessSendsAloneWhatAnotherSentBefore'],old='lease/patches/c20.patch')
ctl('c20b','20',ob,['TestEachTakeByOneProcessSendsAloneWhatAnotherSentBefore'],old='lease/patches/c20b.patch')
ctl('c21','21',ob,['TestATakeThatWaitedCountsWhatItsHolderSentMeanwhile'],old='lease/patches/c21.patch')
ctl('c22','22',ob,['TestAnEventWhoseRecordFailedGoesAloneAtTheNextScan'],[(O+'lease.go','	deps.take = hold.TakeID()\n','	deps.take = hold.TakeID()\n	deps.prior.startTurn(deps.prior.through)\n')])
ctl('c23','23',ob,['TestAnEventWhoseSinglePublishWentUnansweredGoesAlone'],old='lanes-2/patches/c23.patch')
ctl('c24','24',ob,['TestAPausedHolderReadsNothingOnceItsHoldIsAnothers'],old='held-read/patches/c24.patch')
ctl('c25','25',ob,['TestABatchAnsweredAfterATakeOverMarksNothing'],old='record/patches/c25.patch')
ctl('c26','26',ob,['TestATakeThatCannotReadThePriorSendsSendsNothing'],[(O+'prior_sends.go','		return priorSendsUnread\n','		return ""\n'),(O+'prior_sends_hooks_test.go','	retryAt := fake.Now().Add(holdRetry)\n	fake.AwaitArmedAt(t, "the wait before the next take", retryAt)\n	waitFor(t, "the turn\'s hold released", func() bool {\n','	retryAt := fake.Now().Add(holdRetry)\n	scene.waitForMarks(t, written)\n	waitFor(t, "the turn\'s hold released", func() bool {\n		if len(written) > 0 {\n			return true\n		}\n')])
ctl('c28','28',ob,['TestABatchRecordedAfterItsProcessTookTheHoldAgainMarksNothing','TestAnEarlierTakeThatLandsLateEndsTheTurn'],old='held-read/patches/c28.patch')
ctl('c29','29',cd,['TestTheOutboxKeepsItsOrderAcrossProcessesWithAndWithoutAMachineID','TestADispatchWithoutAMachineIDServesUnderAGrantWithoutItsInbox'],[(P+'cmd/dispatch/startup_message_bus.go','	return bus.SharedInbox(), 1\n','	return bus.SharedInbox(), laneWindow\n'),(P+'cmd/dispatch/outbox_machine_id_test.go','			if shared {\n				requireNoBatchUnderASharedInbox(t, path)\n','			if false && shared {\n				requireNoBatchUnderASharedInbox(t, path)\n'),(B+'reply_path.go','	w.sharedInbox = strings.HasPrefix(rp.inbox, nats.InboxPrefix)\n','	w.sharedInbox = false\n')])
ctl('c30','30',cd,['TestAGrantWithdrawnFromARunningDispatchStopsItsOutboxAlone']+PR[1:],old='command-3/patches/c30.patch')
ctl('c31','31',cd,PR,old='command-3/patches/c31.patch')
ctl('f32','32',ob,['TestALanesCopiesStayBehindATopicPublishThatWasLost','TestALaneRunEndsBeforeASendThatGoesAlone','TestARunOfWakesHoldsOnlyThoseWhoseTopicSendsAreIn'],batchable(able.replace('(s.after == nil || s.after.passed()) && ','')))
ctl('f33','33',ob,['TestACopyWhoseAnswerWasLostGoesAgainAlone'],old='lanes-1/patches/f33.patch')
ctl('f34w','34',ob,['TestAStoppedRunOfCopiesReplaysItsRestInOrder'],plainrun('strings.HasSuffix(items[0].Subject, ".workflow.task.dependency_changed")')+strs)
ctl('f34c','34',ob,['TestAStoppedRunOfCopiesReplaysItsRestInOrder'],plainrun('strings.HasPrefix(items[0].Subject, "notifications.agent.") || strings.HasPrefix(items[0].Subject, "notifications.dispatch.agent.")')+strs)
ctl('f35','35',ob,['TestASendToAnyDestinationCountsItsEventAsSent','TestAnEventWhoseWakeAloneWentGoesAloneAtTheNextPass'],old='lanes-1/patches/f35.patch')
SR='TestASessionsRunHoldsNoForwardAndNoCopyAMentionDecides'
ctl('f36f','36',ob,[SR],batchable(able.replace('s.dest.forward == nil && ',''))+[(O+'lane_batch.go',item,fwd)]+imp)
ctl('f36m','36',ob,[SR],batchable(able.replace(' && s.dest.postIntentComment == ""','')))
ctl('f36u','36',ob,['TestALaneRunEndsBeforeASendThatGoesAlone'],batchable('	return (s.after == nil || s.after.passed()) && !s.event.mayBeSent\n'))
ctl('f37','37',ob,['TestACopyWhoseAnswerWasLostGoesAgainAlone'],[(B+'window_batch.go','			return refuseItem(err)\n		}\n		messages[i] = msg\n','			return refuseItem(err)\n		}\n		own := item.Item\n		own.Topic = item.Subject\n		msg.Header.Set(nats.MsgIdHdr, StoredMsgID(own))\n		messages[i] = msg\n')])
TR=['TestACommitOfManyEventsTakesAFewRoundTrips','TestACommitOfManyEventsThatEachWakeAParentTakesAFewRoundTrips','TestACommitOfManyEventsThatEachCopyASessionTakesAFewRoundTrips']
ctl('b-window-1','c-burst 1',ob,TR,[(O+'lane_batch.go','	run := laneRun(c, window)\n','	run := laneRun(c, min(window, 1))\n')])
ctl('b-topics-alone','c-burst 2',ob,TR[1:],batchable(able.rstrip('\n')+' &&\n		plainSendKind(s.dest.subject) == sendOwnerTopic\n'))
ctl('b-old-form','c-burst 3',ob,TR[2:],batchable(able.rstrip('\n')+' &&\n		subjectnames.OldForm(s.dest.subject) == s.dest.subject\n')+[(O+'lane_batch.go','	"github.com/sjawhar/envoy/internal/bus"\n','	"github.com/sjawhar/envoy/internal/bus"\n	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"\n')])
ctl('b-orbit-limit','c-burst 4',bu,['TestAFastBatchBesideAnotherOpenOneDoesNotStall'],[(B+'batch_send.go',', MaxOutstandingAcks: uint16(len(b.messages))}','}')])
ctl('s1','c-stream 1',bu,['TestAnUpdateOfTheStreamKeepsAllowBatched','TestTheKeeperKeepsAllowBatched','TestTheSwitchOfRetentionKeepsAllowBatched','TestAStreamOfTheGenerationBeforeKeepsAllowBatched'],[(B+'stream.go','	keeps := name == Stream\n','	keeps := name == Stream && false\n')])
ctl('s2','c-stream 2',bu,['TestTheListenerSetsNoAllowBatchedOfItsOwn'],old='bus-live/patches/s2.patch')
ctl('s3','c-stream 3',bu,['TestAnUpdateKeepsAllowBatchedSetAfterTheCallersRead'],[(B+'reconnecting.go','	return namedRead(j, opts, func(opts ...nats.JSOpt) (*nats.StreamInfo, error) {\n		return j.JetStreamContext.StreamInfo(stream, opts...)\n	})\n}\n','	info, err := namedRead(j, opts, func(opts ...nats.JSOpt) (*nats.StreamInfo, error) {\n		return j.JetStreamContext.StreamInfo(stream, opts...)\n	})\n	if err == nil && stream == Stream {\n		if served, readErr := readStreamServed(context.Background(), j.conn, stream); readErr == nil {\n			zzFirstRead.LoadOrStore(j.conn, served.settings)\n		}\n	}\n	return info, err\n}\n\nvar zzFirstRead sync.Map\n'),(B+'reconnecting.go','	return namedCall(j, ctx, func() (servedStream, error) { return readStreamServed(ctx, j.conn, stream) })\n}\n','	served, err := namedCall(j, ctx, func() (servedStream, error) { return readStreamServed(ctx, j.conn, stream) })\n	if first, ok := zzFirstRead.Load(j.conn); ok && err == nil {\n		served.settings = first.(servedSettings)\n	}\n	return served, err\n}\n'),(B+'reconnecting.go','	"slices"\n	"sync/atomic"\n','	"slices"\n	"sync"\n	"sync/atomic"\n')])
ctl('s4','c-stream 4',bu,['TestAServerVersionBelow214LeavesTheStreamAsTheListenerFindsIt'],old='bus-live/patches/s3.patch')
ctl('x-close-hold','reviewer: closeBatch holds nothing',bu,['TestABatchMeetsNoServerBefore214WhenItsConnectionReturns'],[(B+'batch_send.go','	defer w.keepOldServersOut()()\n	if followedLife(w.conn) != life {\n','	if followedLife(w.conn) != life {\n')])
ctl('x-publish-hold','publishBatch holds nothing',bu,['TestABatchMeetsNoServerBefore214WhenItsConnectionReturns'],[(B+'batch_send.go','	defer w.keepOldServersOut()()\n	if followedLife(w.conn) != b.life {\n','	if followedLife(w.conn) != b.life {\n')])
open(G+'/plan.tsv','w').write('\n'.join(plan)+'\n')
print(len(plan),'patches'); [print('BAD',b) for b in bad]
