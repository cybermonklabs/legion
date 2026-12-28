#!/usr/bin/env python3
"""mkplan43.py <clone> <base sha> <out.json>: the Job plan for c-order (v43) and c-stream."""
import json, re, subprocess, sys
C, BASE, OUT = sys.argv[1:4]
g = lambda *a: subprocess.run(['git','-C',C,*a], capture_output=True, text=True, check=True).stdout
idx = {}
for l in g('grep','-nE',r'^func Test[A-Za-z0-9_]+\(','HEAD','--','packages/envoy/*_test.go').splitlines():
    _, path, _, body = l.split(':',3); idx.setdefault(re.match(r'func (\w+)',body)[1], []).append(path)
def files(pkg, names):
    out = []
    for f in names:
        out += re.findall(r'^func (Test\w+)\(', g('show', f'HEAD:packages/envoy/{pkg}/{f}'), re.M)
    return [n for n in out if n != 'TestMain']
OX, BUS, CD = 'internal/dispatch/outbox', 'internal/bus', 'cmd/dispatch'
RACE = ['-race','-timeout','900s']; PLAIN = ['-timeout','1200s']
BASE7 = 'TestABackedOffEventHoldsBackOnlyItsDestination TestABatchCutOffInFlightKeepsItsOrder TestABacklogPublishedAcrossANATSOutageKeepsItsOrder TestOneIssuesEventsReachItsSubjectInSeqOrderWhileAnotherIssueCommitsAcrossThem TestAnOutboxThatDiesBetweenAckAndMarkPublishesAgainWithoutDuplicates TestAnOutboxStoppedMidBatchMarksTheAnsweredAndReleasesTheRest TestOnlyOneOutboxPublishesAtATime'.split()
MAXP = 'TestPublishRefusesAnEnvelopeNATSCannotTakeWhole TestTooLargeToPublishRefusesWhatThePublishWouldWithoutSendingIt TestStoredKeepHeadersCountTowardThePhysicalPayloadLimit TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext TestARefusalNatsGoMakesIsTheSameErrTooLargeHeadersIncluded TestAClientThatHasNotConnectedRefusesNoMessageForItsSize TestTheSizeChecksAnswerWhileAReconnectHoldsTheConnectionLock TestTheMaxPayloadCapHoldsWhileAReconnectHoldsTheConnectionLock TestEnvelopePayloadRefusalUsesThePhysicalLimitBeforeCancellation TestAnOversizedStoredPublishIsRefusedWhileTheConnectedFlagLags TestARetainedPublishRefusalNamesItsMessageIDHeader TestAMaxPayloadRefusalDoesNotWaitForAStalledWrite TestPublishNamesAFramePastTheMaxPayloadTooLarge TestACIPublishWhosePayloadIsPastTheMaxPayloadIsRefusedByItsPayloadCheck'.split()
busfiles = [f for f in g('ls-tree','--name-only','HEAD','packages/envoy/internal/bus/').split() if re.search(r'/(window_|reply_|acknowledged_sends|publish_denied_window|publish_too_large)[a-z_]*_test\.go$', f)]
busroots = sorted(set(files(BUS, [f.rsplit('/',1)[1] for f in busfiles]) + MAXP))
stream = files(BUS, ['stream_batched_test.go'])
order = sorted(set(files(OX, ['prior_sends_test.go','lane_window_test.go','lane_batch_state_test.go','stopped_pass_test.go','core_denied_test.go','controller_wake_test.go','lease_test.go','order_test.go','window_test.go']+(['dispatch_form_test.go'] if g('ls-tree','--name-only','HEAD','packages/envoy/internal/dispatch/outbox/dispatch_form_test.go').strip() else [])) + BASE7))
cmd = sorted(set(files(CD, ['outbox_connection_test.go','outbox_connection_live_test.go','outbox_reads_connection_test.go','probes_reply_path_test.go','outbox_machine_id_test.go']) + 'TestShutdownWaitsForTheOutboxToReleaseThePublisherHold TestAnAcknowledgedSendIsObservedInTheSendHistogram TestAProcessStartedWhileNATSIsDownServesAndConnectsLater TestAServerWhoseBusAnswersLateWithoutTheStreamReportsIt TestAProcessReportsASilentNATSCutWithinSeconds TestOnlyTheOutboxsConnectionTakesDispatchsInbox'.split()))
pos = [dict(label='pos-outbox-order', pkg=OX, roots=order, args=RACE), dict(label='pos-bus-window', pkg=BUS, roots=busroots, args=RACE),
  dict(label='pos-bus-stream', pkg=BUS, roots=stream, args=RACE), dict(label='pos-cmd-dispatch', pkg=CD, roots=cmd, args=PLAIN),
  dict(label='pos-natsgrant', pkg='natsgrant', roots='TestNoSessionAnswersForTheStreamOnDispatchsOutboxInbox TestOnlyDispatchsGrantReachesItsOutboxInbox TestDispatchMachineIDIsAnIDWhoseOutboxInboxTheServerNamesAsItIs'.split(), args=RACE),
  dict(label='pos-duty', pkg='internal/dispatch/duty', roots=files('internal/dispatch/duty',[f.rsplit('/',1)[1] for f in g('ls-tree','--name-only','HEAD','packages/envoy/internal/dispatch/duty/').split() if f.endswith('_test.go')]), args=RACE),
  dict(label='pos-containment', pkg='core', sub='infra', roots='TestTheContainmentRenderAnswersDispatchsOutboxOnItsInbox TestNoPushConsumerReachesDispatchsOutboxInbox'.split(), args=PLAIN),
  dict(label='pos-aws', pkg='aws', sub='infra', roots='TestDispatchHoldsBackARefusedReleaseOnlyThroughTheTargetGroup TestDispatchGetsItsMachineIDOnlyWithItsOwnReplyInbox TestDispatchRefusesANameNoMachineIDTakesOnlyWithItsOwnReplyInbox'.split(), args=PLAIN),
  dict(label='pos-gcp', pkg='gcp', sub='infra', roots='TestDispatchGetsItsMachineIDOnlyWithItsOwnReplyInbox TestTheMigrateJobGetsTheMachineIDOnlyWithOwnReplyInbox'.split(), args=PLAIN)]
LANE, STOP = 'TestALaneWindowKeepsItsOrderThroughAFailedSend', 'TestAStoppedLaneRunReplaysItsSuffixBeforeTheNextRunBatches'
REF = ['TestTheOutboxSendsNothingWhileItsInboxIsRefused','TestAStartingDispatchWhoseInboxIsRefusedNeverAnswersReady']
S = ['-timeout','300s']; cases = {
 'c01': (OX,[STOP,LANE]), 'c02': (OX,[STOP]), 'c03': (OX,[STOP]), 'c04': (OX,[LANE]), 'c05': (OX,[LANE]),
 'c06': (OX,['TestALaneSendsOneAtATimeWhileTheStreamRefusesBatchesAndBatchesOnceItTakesThem']), 'c07': (OX,[LANE]),
 'c08': (OX,['TestAnOldServerGetsNoFastBatch']), 'c09': (OX,['TestAnOldServerGetsNoFastBatch','TestAnOldServerWhoseStreamReportsNoAllowBatchedGetsNoFastBatch']),
 'c10': (CD,['TestASessionsForgedCommitAnswerCountsNoOutboxEventPublished']), 'c11': (CD,REF+['TestTheProbesFollowTheReplyPathUntilItsFirstConfirmation']),
 'c12': (CD,['TestALostOutboxConnectionLeavesDispatchReady']), 'c13': (CD,['TestADispatchStartedWhileNATSIsDownServesAndItsOutboxSendsOnceConfirmed']),
 'c14': (CD,['TestAGrantWithdrawnMidScanStopsTheScanUntilTheReplyPathConnectsAgain']), 'c15': (BUS,['TestTheReplyPathStateTable']),
 'c16': (CD,['TestALostOutboxConnectionLeavesDispatchReady']), 'c17': (OX,['TestASinglePublishTimingOutAfterTheStopIsReleasedNotBackedOff']),
 'c18': (CD,['TestAGrantWithdrawnMidScanStopsTheScanUntilTheReplyPathConnectsAgain']), 'c19': (BUS,['TestARefusalQueuedBeforeAReconnectCountsInItsOwnLife']),
 'c20': (OX,['TestEveryEventCommittedBeforeATakeGoesAlone','TestEachTakeByOneProcessSendsAloneWhatAnotherSentBefore']), 'c20b': (OX,['TestEachTakeByOneProcessSendsAloneWhatAnotherSentBefore']),
 'c21': (OX,['TestATakeThatWaitedCountsWhatItsHolderSentMeanwhile']), 'c22': (OX,['TestAnEventWhoseRecordFailedGoesAloneAtTheNextScan']),
 'c23': (OX,['TestAnEventWhoseSinglePublishWentUnansweredGoesAlone']), 'c24': (OX,['TestAPausedHolderReadsNothingOnceItsHoldIsAnothers']),
 'c25': (OX,['TestABatchAnsweredAfterATakeOverMarksNothing']), 'c26': (OX,['TestATakeThatCannotReadThePriorSendsSendsNothing']),
 'c28': (OX,['TestABatchRecordedAfterItsProcessTookTheHoldAgainMarksNothing','TestAnEarlierTakeThatLandsLateEndsTheTurn']),
 'c29': (CD,['TestTheOutboxKeepsItsOrderAcrossProcessesWithAndWithoutAMachineID','TestADispatchWithoutAMachineIDServesUnderAGrantWithoutItsInbox']),
 'x05': (OX,['TestEventsHeldBehindAFailedSendGoAsOneBatchAtTheNextPass','TestEventsBehindABatchsLostFirstMessageGoAsOneBatchAtTheNextPass']), 'x09': (OX,[LANE]), 'x06': (OX,['TestAReadThatOutlastsTheHoldsOldExpiryStillReadsTheLane']),
 'x07': (CD,['TestTheOutboxKeepsItsOrderAcrossProcessesWithAndWithoutAMachineID']), 'x08': (CD,['TestTheOutboxKeepsItsOrderAcrossProcessesWithAndWithoutAMachineID']),
 'x11': (BUS,['TestAFastBatchWhoseCloseIsRefusedOnItsLiveConnectionLeavesNoSubscription']), 'x12': (OX,['TestAStandbyWhoseConnectionIsConfirmedAsItReadsItTakesTheHold']),
 'x13': (BUS,['TestALostFastBatchIsEndedWithNoWriteOnItsSubject','TestAFastBatchCutAgainBeforeItsCloseLeavesNoSubscription']),
 'c30': (CD,['TestAGrantWithdrawnFromARunningDispatchStopsItsOutboxAlone','TestTheProbesFollowTheReplyPathUntilItsFirstConfirmation']), 'c31': (CD,['TestTheOutboxSendsNothingWhileItsInboxIsRefused','TestTheProbesFollowTheReplyPathUntilItsFirstConfirmation']),
 'x14': (CD,['TestAGrantWithdrawnFromARunningDispatchStopsItsOutboxAlone']), 'x15': (BUS,['TestTheReplyPathStateTable']),
 'x10': (OX,['TestASendToASessionWaitsForTheAnswerToAnEarlierTopicSendOfItsBatch']),
 'x01': (OX,['TestAnEventWhoseSinglePublishWentUnansweredGoesAlone']), 'x02': (OX,['TestABatchAnsweredAfterATakeOverMarksNothing','TestABatchRecordedAfterItsProcessTookTheHoldAgainMarksNothing']),
 'x03': (OX,['TestAnEarlierTakeThatLandsLateEndsTheTurn','TestAPausedHolderReadsNothingOnceItsHoldIsAnothers']), 'x04': (OX,['TestEventsHeldBehindAFailedSendGoAsOneBatchAtTheNextPass']),
 'w1': (OX,['TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond']),
 's1': (BUS,['TestAnUpdateOfTheStreamKeepsAllowBatched','TestTheKeeperKeepsAllowBatched','TestTheSwitchOfRetentionKeepsAllowBatched','TestAStreamOfTheGenerationBeforeKeepsAllowBatched']), 's2': (BUS,['TestTheListenerSetsNoAllowBatchedOfItsOwn']), 's3': (BUS,['TestAServerVersionBelow214LeavesTheStreamAsTheListenerFindsIt'])}
bodies = lambda ref, name: {p: (re.search(r'^func '+name+r'\(.*?^\}', subprocess.run(['git','-C',C,'show',f'{ref}:{p}'],capture_output=True,text=True).stdout, re.S|re.M) or [''])[0] for p in idx.get(name,[])}
bad = []
for p in pos:
    for n in p['roots']:
        want = 'packages/envoy/'+(p.get('sub','')+'/' if p.get('sub') else '')+p['pkg']+'/'
        if not any(x.rsplit('/',1)[0]+'/' == want for x in idx.get(n,[])): bad.append((p['label'],n))
ctl = [dict(label=m, mutant=m, pkg=k, roots=r, args=S) for m,(k,r) in cases.items()]
for c in ctl:
    for n in c['roots']:
        if not any(x.startswith('packages/envoy/'+c['pkg']+'/') for x in idx.get(n,[])): bad.append((c['label'],n))
json.dump(dict(head=g('rev-parse','HEAD').strip(), tree=g('rev-parse','HEAD^{tree}').strip(), positive=pos, controls=ctl), open(OUT,'w'), indent=1)
for p in pos: print(p['label'], len(p['roots']))
print('controls', len(ctl), 'v45 numbers covered', sorted({int(re.match(r'c(\d+)',m)[1]) for m in cases if m[0]=='c'}|{27})==list(range(1,32)))
print('NOT FOUND', bad)
for n in BASE7+['TestShutdownWaitsForTheOutboxToReleaseThePublisherHold']+MAXP:
    a,b = bodies(BASE,n), bodies('HEAD',n); print(('same   ' if a==b else 'CHANGED'), n)
