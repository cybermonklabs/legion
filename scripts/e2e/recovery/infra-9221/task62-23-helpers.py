authcases=['TestTheControllersExplicitRetryClearsRunnerExitForFailedAndQueuedClaims','TestAutomaticAndOperatorRetriesDoNotClearRunnerExit']
fcases=['TestInterruptedAnswerCannotFollowAChangedRole','TestAStartDuringTheAnswerForwardsTheQuestionAndPostsNothing','TestAForwardIsHeldUntilTheRoleIsHeldAndReturnsWhenTheClaimStops','TestTwoForwardedQuestionsThatDifferOnlyInWhatTheyAskHaveDifferentDigests','TestAForwardedQuestionNamesEachCallsTool']
rcases=['TestAnEarlierAbandonmentSurvivesTwoReplacements','TestAnAcceptedWakeIsNotRelayedAfterRestart','TestOneControllerNoticePerUnresolvedRunnerExit']
def extends17(what,h,extra):
 s=script17(what,h);before=re.search(r'for check in (.*?); do',s)[1].split();after=list(dict.fromkeys(before+extra));return bounded(sub(sub(s,'|'.join(before),'|'.join(after)),' '.join(before),' '.join(after)))
def five(m):
 return {'upgrade':legacyScript(m),'answers':extends17('v69answers17',m,fcases),'pause':extends17('v69pause17',m,rcases+authcases).replace(' ./internal/daemon ./internal/config ',' ./internal/daemon ./internal/config ./internal/api '),'listener':script17('listener17bounded',m),'registered':script17('v69registered17',m)}
def reconstruct(n):
 b=readr(f'task62-main-{n}.patch');d=readr(f'task62-17-to-{n}.patch');m=readr(f'task62-main-{n}.sha256');f={k[66:]:k[:64] for k in m.splitlines()};chunksN={x.split()[0][2:]:x for x in b.split('diff --git ')[1:]};deltaN={x.split()[0][2:]:x for x in d.split('diff --git ')[1:]};assert set(chunksN)==set(f)
 mismatch=[]
 for k in f:
  before=previous(k)
  if digest(before)!=f[k]:mismatch.append(k)
  assert digest(applysrc(before,deltaN.get(k,'')))==f[k],k
  assert digest(applysrc(base(k),chunksN[k]))==f[k],k
 assert sorted(mismatch)==sorted(deltaN) and len(mismatch)>0
 print('negative prior manifest mismatch',len(mismatch),'positive matched reconstructions',len(f))
 assert not any(x.startswith('+') and (x.rstrip()!=x or x.startswith(('+<<<<<<<','+=======','+>>>>>>>'))) for x in d.splitlines())
 return mismatch
