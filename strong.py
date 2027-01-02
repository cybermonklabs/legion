import subprocess
P='packages/daemon/internal/agentrun/'; M=P+'messages.go'
NEW=['TestACommandWaitsForALostMessageThatIsOnItsWay', 'TestALostMessageGoesOnlyIntoWorkThatAskedTheModel', 'TestALostMessageThatAStopHoldsWaitsForTheEndOfTheNextTurn', 'TestALostMessageThatAStopMeetsOnItsWayWaitsForTheNextPrompt', 'TestALostMessageThatGetsNoAnswerGetsATurnOfItsOwn', 'TestALostMessageThatTheRunningTurnDoesNotTakeGetsATurnOfItsOwn', 'TestAMessageOfACancelledTurnGoesIntoTheNextOneWhileItRuns', 'TestAMessageOfAFailedTurnGoesIntoTheNewTryWhileItRuns', 'TestAMessageOfATurnThatDiedGoesIntoTheOneThatGoesOn', 'TestAMessageOfTwoCancelledTurnsGetsATurnOfItsOwn', 'TestAMessageThatComesBeforeTheProgramBeganTheTurnGoesIntoIt', 'TestAMessageThatDiedTwiceUnderTheReleaseBeforeGetsATurnOfItsOwn', 'TestAMessageThatTheConversationShowsSoonAfterTheRestartGoesInOnce', 'TestAMessageWithWhichTheProgramHangsEachTimeComesToAnEnd', 'TestARepeatGoesIntoTheTurnThatGoesOnWithANewDisk', 'TestARepeatWhileALostMessageIsOnItsWayBringsNoSecondOne', 'TestAStopKeepsALostMessageInTheProgramAsItKeepsANewOne', 'TestAStopOfTheTurnThatTookACancelledMessageDropsIt', 'TestATryThatTheProgramRefusesIsNoDeathOfTheMessage', 'TestFailedTurnsOfItsOwnDoNotRefuseAMessage', 'TestNoLostMessageGoesIntoATurnThatTheLauncherCancels', 'TestNoNewTryGoesInWhenTheTurnTakesNoInputAnyMore', 'TestOfTwoLostMessagesOnlyTheOneThatEndsTheProgramIsRefused', 'TestTheEndOfTheProgramIsNoDeathOfAMessageThatComesDueThen', 'TestTheNextLostMessageGoesInWhenTheConversationShowsTheOneBefore', 'TestTheWorkEndsWithoutAMessageThatMakesEachTurnFail']
def go(name,args,most=60):
    r=subprocess.run(['go','test','./internal/agentrun','-timeout','1200s']+args,cwd='packages/daemon',capture_output=True,text=True)
    out=r.stdout+r.stderr
    print('STRONG',name,'GREEN' if r.returncode==0 else 'RED' if '--- FAIL: Test' in out else 'NO PROOF',flush=True)
    print('\n'.join('   '+l.strip()[:330] for l in out.splitlines() if '--- FAIL' in l or '_test.go:' in l and 'level=' not in l or 'build failed' in l or l.startswith('ok') or 'panic:' in l or '.go:' in l and ': ' in l and 'level=' not in l and r.returncode and '--- FAIL' not in out)[:6000],flush=True)
S=['-count=5','-run','^TestStrongStopKeepsALostMessage$']
go('head',S)
src=open(M).read(); a='going: true, steered: true}\n'; assert src.count(a)==1
open(M,'w').write(src.replace(a,'going: true, steered: true, lost: r.messages[m.ID] != nil}\n'))
try: go('with the mutation',S)
finally: open(M,'w').write(src)
go('the new tests 50 times on the head',['-count=50','-run','^('+'|'.join(NEW)+')$'])
