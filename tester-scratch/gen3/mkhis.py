"""mkhis.py: the implementer's patches for what the numbered controls do not cover, as parts/his.tsv. Labels h-*; the patch is copied beside mine."""
import os,shutil,re
G=os.path.dirname(os.path.abspath(__file__)); P=G+'/h2/handover/patches/'; S=G+'/src/packages/envoy/'
bu,ob,li,co,du,tn='internal/bus','internal/dispatch/outbox','cmd/listener','internal/dispatch/api/tests/conversations','internal/dispatch/duty','internal/testnats'
W='TestABatchsWaitForItsFirstAnswerEndsWithItsWindow'; O='TestABatchMeetsNoServerBefore214WhenItsConnectionReturns'; L='TestASessionThatLeftStaysNamedAfterATakeOver'
LR='TestAStartWaitsForTheLeaderOfCopiesRaisedSinceAnyOfItsReads'; K1='TestAMessageForARoleTooLongToClaimIsRefusedOnlyWhileNobodyHoldsIt'; K2=['TestARoleTokenNoClaimCanNameIsSkippedWithNothingKept','TestARoleTooLongToClaimIsServedWhileItsClaimStands']
R=['TestAReplyBetweenTwoTriesLeavesOneDeliveryLine','TestDispatchQueuedPublishCutoffRecordsTheReceiptOwedByAReply']
rows=[('main-control-waits-no-bound',bu,[W]),('main-control-waits-no-bound',ob,['TestAnOutboxWhoseBatchGetsNoFirstAnswerGivesThePublisherToTheOther','TestEventsBehindABatchsLostFirstMessageGoAsOneBatchAtTheNextPass']),
('main-control-waits-deadline-read-once',bu,[W]),('main-control-waits-no-wait-for-the-write',bu,['TestStopWaitsForABatchsFirstWrite']),('main-control-waits-no-close-after-the-answer',bu,['TestABatchGivenUpIsClosedOnceItsFirstAnswerComes']),
('main-control-waits-close-not-bound-to-the-stop',bu,['TestABatchsCloseEndsWithItsWindowsStop']),('main-control-old-server-not-refused',bu,[O]),('main-control-old-server-unreadable-taken',bu,[O]),('main-control-old-server-close-not-counted',bu,[O]),
('main-control-old-server-hold-never-ends',bu,[O]),('main-control-copy-id-of-the-topic',bu,['TestAFastBatchStoresEachItemOnItsSubjectUnderItsID']),('main-control-proxy-release-off-the-list-first',tn,['TestAReleaseKeepsTheOrderOfTheSendsBehindIt']),
('stream-review-control-no-own-read',bu,['TestAnUpdateKeepsAllowBatchedSetAfterTheCallersRead']),('stream-control-TestASwitchOfRetentionMadeSinceItsReadIsNotLoggedAsItsOwn',bu,['TestASwitchOfRetentionMadeSinceItsReadIsNotLoggedAsItsOwn']),
('stream-review-control-empty-sent',bu,['TestAnUpdateWhoseOwnReadTheServerRefusesIsNotSent']),('stream-review-control-callers-read',bu,[LR]),('stream-review-control-updates-read',bu,[LR]),('stream-review-control-lower-of-two',bu,[LR]),
('stream-review-control-unnamed-missing',bu,['TestAnOperatorMadeRetentionStepNamesAMissingStreamsMaker']),('reopen-control-TestTheReplyPathStateTable',bu,['TestTheReplyPathStateTable','TestARefusedInboxIsConfirmedOnceTheBrokerGrantsItAtTheNextSignIn']),
('keys-control-TestACreateOverADeletedKeyRefusesWhatItsReadCannotCarry',bu,['TestACreateOverADeletedKeyRefusesWhatItsReadCannotCarry']),('keys-control-TestARoleClaimTakesANameThatEveryReplyPrefixReads',li,['TestARoleClaimTakesANameThatEveryReplyPrefixReads']),
('hold-control-TestAnEndAfterARefusedTokenWriteLeavesItsHoldersLaterTakeAlone',du,['TestAnEndAfterARefusedTokenWriteLeavesItsHoldersLaterTakeAlone']),('hold-control-TestAStoppedPassSettlesEachSendByWhatCameBeforeTheStop',ob,['TestAStoppedPassSettlesEachSendByWhatCameBeforeTheStop']),
(f'late-copies-control-{L}-keeps-nothing',ob,[L]),(f'late-copies-control-{L}-no-serve',ob,[L]),(f'late-copies-control-{L}-no-standby',ob,[L]),
('late-copies-control-TestALateCopyIsNotNamedWhileItsEventIsOpen',ob,['TestALateCopyIsNotNamedWhileItsEventIsOpen']),('late-copies-control-TestALateCopyIsNotNamedWhileItsEventIsOpen-keeps-recorded',ob,['TestALateCopyIsNotNamedWhileItsEventIsOpen']),
('late-copies-control-TestALateCopyIsAddedOnlyWhereItsEventHoldsItInNoForm-refused',ob,['TestALateCopyIsAddedOnlyWhereItsEventHoldsItInNoForm']),
('late-copies-control-TestACopyOfAnEventThatAnEarlierHolderPublishedFirstNamesItsSession',ob,['TestACopyOfAnEventThatAnEarlierHolderPublishedFirstNamesItsSession']),
('keys-review-control-listener-keep',li,[K1]),('keys-review-control-outbox-keep',ob,K2),('keys-review-control-standing-claim',li,[K1]),('keys-review-control-standing-claim',ob,K2),('keys-review-control-role-service',ob,K2),('keys-review-control-expired-copy',ob,K2),
('receipt-control-TestAReplyBetweenTwoTriesLeavesOneDeliveryLine',co,R),('receipt-control-TestDispatchQueuedPublishCutoffRecordsTheReceiptOwedByAReply',co,R),('receipt-control-before-the-first-try',co,R),('receipt-control-late-relay',co,R),('receipt-control-title',co,R),
('receipt-review-control-attempt-lock',co,['TestTwoRelaysOfOneAnsweredDirectMessageLeaveOneDeliveryLine'])]
out={'his1':[],'his2':[]}; seen=set(); bad=[]
for i,(p,pkg,tests) in enumerate(rows):
    seen.add(p); l=f'h{i:02d}-'+re.sub(r'-?control-?','-',p)[:44].strip('-'); shutil.copy(P+p+'.patch',f'{G}/ctl/{l}.patch')
    text=''.join(open(S+pkg+'/'+f).read() for f in os.listdir(S+pkg) if f.endswith('_test.go')); bad+=[(p,pkg,t) for t in tests if not re.search(r'^func '+t+r'\(',text,re.M)]
    out['his1' if pkg in(bu,tn,du) else 'his2'].append('\t'.join([l,'his: '+p,pkg,'^('+'|'.join(tests)+')$','']))
for k,v in out.items(): open(f'{G}/parts/{k}.tsv','w').write('\n'.join(v)+'\n'); print(k,len(v))
print('tests not found',bad); print('patches not used:',[f[:-6] for f in sorted(os.listdir(P)) if f[:-6] not in seen])
