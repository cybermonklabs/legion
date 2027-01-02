import re,glob,os,json
names="TestTheFormsQueueTakesTheTextsThatWait TestTheFormsQueueTakesEachTextOfAKindTheSeedDidNotFinish TestTheFormsQueueOwesWhatAWriteOwedInTheGrammarQueues TestTheCopyWaitsForAScopeOwedByTheFunctionsBefore TestTheScopesLeaveTheFormsQueueAfterARollback TestTheRefsFormsTriggersOweWhatAnyBuildWrites TestTheRefsFormsDeleteTriggerOwesEverySourceADeleteTouches TestFreezeWarmWaitsForBlockIndexAndWindowDebt TestALeasedLoopsPassesNeverOverlapAcrossBothProcesses TestOneServersOwnLoopCorrectsStaleWindowCovers TestEachBuildAloneAnswersTheReferencesRoutesAlike TestEachMovedPostIsIndexedOnce TestTheFormsDrainIndexesEachFormOfALink TestTheFormsDrainAndASaveOfOneDocumentBothFinish TestADrainOfACommentWaitsForItsOwnerLock TestADrainOfADirectPostWaitsForItsRow TestARequestsWriteQueuesInTablesClosedToIt TestALinkGoesWithTheBlockThatHeldIt TestTextsThatNameAQuestionWrittenLaterKeepTheirLinksAcrossBuilds TestTextsThatWaitInThePreviousBuildsQueueAreReadAgain TestADecisionBlockThePreviousBuildAddsIsADecisionNode TestTheBlockIndexTriggersOweWhatAnyBuildWrites".split()
pat=re.compile(rb'--- (PASS|FAIL|SKIP): ('+'|'.join(names).encode()+rb') \(([\d.]+)s\)')
got={}; n=0
for p in glob.glob('art/**/test.log',recursive=True):
    n+=1
    for m in pat.finditer(open(p,'rb').read()):
        got.setdefault(m[2].decode(),set()).add((m[1].decode(),m[3].decode(),os.path.dirname(p).split('packages/envoy/')[-1]))
print(n,'logs')
for x in names: print(x,'|',sorted(got.get(x,{('no line','','')})))
