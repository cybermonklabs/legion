module v44_cases {
  import plan_form.Setup from "./plan_form"
  import plan_form.REDUCE_ALL from "./plan_form"
  import plan_form.requestDef from "./plan_form"
  const CASE: Setup
  const FAULT: str
  import workflow(PLANS = [], TEXTS = Set("approved"), SETUPS = [CASE.with("reduce", false)],
    DROP = FAULT, FOCUS = Set(), REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 0, CI_FAILS = 0,
    CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0, DEFECTS = 0,
    WITNESS_FLAGS = true) as w from "./workflow"

  val state = w::state
  val viol = w::viol
  val identity = w::identity
  val composedWaits = w::composedWaits
  val handoverAndClaims = w::handoverAndClaims
  val childWaitsAndReadiness = w::childWaitsAndReadiness
  val dispositionRetained = w::dispositionRetained
  val noLostWork = w::noLostWork
  val closeOnlyWhenDone = w::closeOnlyWhenDone
  val onlyAllowedStarts = w::onlyAllowedStarts
  val startOrder = w::startOrder
  val oneFixPerHead = w::oneFixPerHead
  val oneRetroPerMerge = w::oneRetroPerMerge
  val completion = w::completion
  val noSilentStuck = w::noSilentStuck
  val returnAccounting = w::returnAccounting
  val verificationLifecycle = w::verificationLifecycle
  val defectNotice = w::defectNotice
  val externalInterruption = w::externalInterruption
  val safe = and {
    w::attestedDone, w::lastStepPass, w::attestedMerge, w::noOwnPass, w::oneStepPerAgent, w::onlyAllowedStarts,
    w::startOrder, w::mergeOrder, w::doneStays, w::noLostWork, w::oneFixPerHead, w::fixAlone,
    w::oneRetroPerMerge, w::closeOnlyWhenDone, w::completion, w::noSilentStuck, w::restartable,
    w::completionOnFixtures, w::onlyAllowedStartsOnFixtures, w::oneRetroPerMergeOnFixtures,
    w::attestedMergeOnFixtures, w::measureDecreases, w::versionEditable, w::versionOwned,
    w::versionReferences, w::identity, w::composedWaits, w::handoverAndClaims,
    w::childWaitsAndReadiness, w::dispositionRetained, w::returnAccounting, w::verificationLifecycle,
    w::externalInterruption, w::defectNotice
  }
  val canClose = w::canClose(w::state, 0)
  def canCloseIssue(i) = w::canClose(w::state, i)
  def closed(i) = w::issueClosed(w::state, i)
  def canStart(t) = w::canStartTask(w::state, t)
  def canSettle(t) = w::canSettle(w::state, t)
  pure def settles(s, t) = w::canSettle(s, t)
  def canStartFix(t) = w::canStartFix(w::state, t)
  val canNextChange = w::canNextChange(w::state, 0)
  val canEndNextChange = w::canEndNextChange(w::state, 0)
  def canContinue(i) = w::canNextChange(w::state, i)
  def canEndMerger(t) = w::canEndMerger(w::state, t)
  pure def readinessStartViolation(before, after, t) =
    w::childBoundaryBroken(before, after, "startTask", w::arg(t))
  def continuation(i, g) = w::nextTask(w::state, i, g)
  def agent(s) = w::agent(w::state, s)
  val commitWidth = w::commitStride(w::state)
  def decodedStep(c) = w::commitStep(w::state, c)
  def runWrites(s) = w::writesInRun(w::state, s)
  val waitingDefects = w::waitingDefects(w::state)
  val onlyPersonalClose = w::enabledWork(w::state).map(m => m._1) == Set("manualClose")
  val noWorkflowProgress = not(w::workEnabled(w::state))
  val canVersion = w::canProposeVersion(w::state)
  val canInterruptVersion = w::canInterruptVersion(w::state)
  val versionEnabled = w::enabledWork(w::state).exists(m => m._1 == "proposeVersion")
  val canVersionWithoutNotices = w::canProposeVersion(w::state.with("notices", Set()))
  val atCompletionEnd = w::closedOrInterrupted(w::state) or w::stoppedAndTold(w::state)
  // Evaluate the unchanged Completion definition on counterfactual defect records without changing runtime state.
  pure def completionAt(snapshot) =
    w::closedOrInterrupted(snapshot) or w::stoppedAndTold(snapshot) or w::workEnabled(snapshot)
  def defectExcluded(i, id) = {
    val refs = w::commissionedRefs(w::state, i)
    val units = w::interruptions(w::state).map(x => x.unit)
    val omitted = refs.keys().filter(t => units.contains(t) and refs.get(t) == w::state.graph.runs.get(t))
    w::waitingDefects(w::state).exists(d => d.id == id and w::completionDefectExempt(w::state, omitted, d))
  }
  // The phase of task t, by name: the phases are constructors of the workflow instance.
  def phaseOf(t) = {
    val p = w::state.phase.get(t)
    if (p == w::Wait) "wait" else if (p == w::Run) "run" else if (p == w::Last) "last"
    else if (p == w::Merging) "merging" else if (p == w::Done) "done" else "stopped"
  }
  val versionRefusals = if (w::state.versions.length() < 2) Set() else w::versionRefusals(w::state)
  val didCancellation = w::didCancellation
  val didQualifiedNeed = w::didQualifiedNeed
  val didCompositionRefused = w::didCompositionRefused
  val didHandover = w::didHandover
  val didSubsetClaim = w::didSubsetClaim
  val didCanonicalAdmission = w::didCanonicalAdmission
  val didChildBoundary = w::didChildBoundary
  val didReadyBeforeVerification = w::didReadyBeforeVerification
  val didLegacyScoped = w::didLegacyScoped
  val didManualClose = w::didManualClose
  val didSessionReplacement = w::didSessionReplacement
  val didCanonicalize = w::didCanonicalize
  val didOwnerOnly = w::didOwnerOnly
  val didJoinedReturn = w::didJoinedReturn
  val didNextChange = w::didNextChange
  val didInterruptionRecovery = w::didInterruptionRecovery
  val didDefectNotice = w::didDefectNotice
  val didOwnDefectRecovery = w::didOwnDefectRecovery
  val interruptions = w::interruptions(w::state)
  pure def declarationRefusals(p, c) = w::declarationRefusals(p, c)
  pure def admits(r) = w::admits(r)
  pure def compositionRefusals(p, c, present, holds) = w::compositionRefusals(p, c, present, "", holds)

  action init = w::initSetup(CASE.with("reduce", false))
  action start(t) = w::startTask(t)
  action acquire(s) = w::acquire(s)
  action pass(s, push) = w::doPass(s, push)
  action settle(t) = w::settle(t)
  action rejoin(t) = w::rejoin(t)
  action confirm(t, g) = w::confirm(t, g)
  action ci(t) = w::doCiReport(t, "pass")
  action last(t) = w::lastDone(t)
  action merge(t) = w::doMerge(t)
  action stop(t) = w::doStop(t)
  action version = w::doProposeVersion
  action interruptVersion = w::interruptVersion
  action restart(t) = w::doRestart(t)
  action archive(t, remote) = w::archive(t, t, remote)
  action archiveAs(t, tag, remote) = w::archive(t, tag, remote)
  action loseSession(s) = w::loseSession(s)
  action canonicalize = w::canonicalize
  action resume(i) = w::resumeAgents(i)
  action handOver(i) = w::handOver(i)
  action tell(t) = w::tellAttested(t)
  action subReport(t) = w::doSubReport(t)
  action close = w::close(0)
  action closeIssue(i) = w::close(i)
  action manualClose = w::manualClose(0)
  action personCloses(i) = w::manualClose(i)
  action check(i, k) = w::checkEvidence(i, k, "pass")
  action checkResult(i, k, res) = w::checkEvidence(i, k, res)
  action production(t) = w::productionEvidence(t, "pass")
  action productionResult(t, res) = w::productionEvidence(t, res)
  action ack(i, by) = w::acknowledge(i, by)
  action takeover(i, by) = takeoverAt(i, by, 0, -1)
  action takeoverAt(i, by, fence, parent) = w::takeover({ issue: i, requester: by, fence: fence, parent: parent })
  action claim(by, ts) = w::claim({ requester: by, tasks: ts })
  action admit(t, by) = w::admit({ task: t, producer: by, fence: 0 })
  action fileChild(i) = w::fileChild(i)
  action readyChild(i) = w::readyChild(i)
  action parkChild(i) = w::parkChild(i)
  action invalidateChild(i) = w::invalidateChild(i)
  action approveSource(i) = w::approveSource(i)
  action command(kind, t, actor, fence) = w::command({ kind: kind, task: t, actor: actor, fence: fence })
  // `fail` is Quint's built-in test operator.
  action failReport(s, targets, ret) = w::doReportFailure(s, targets, ret)
  action failFix(t, push, ret) = w::doFailFix(t, push, ret)
  action ciNotice(t) = w::ciNotice(t)
  action returnByOwner(t) = w::doReturnByOwner(t)
  action refuseMerge(t) = w::doRefuseMerge(t)
  action reportDefect(t) = w::doReportDefect(t)
  action endRetro(t, finding) = w::endRetro(t, finding)
  action endMerger(t) = w::endMerger(t)
  action nextChange = w::nextChange(0)
  action continueIssue(i) = w::nextChange(i)
  action endNextChange = w::endNextChange(0)
  action remind = w::remind
  action requestNewWork(by) = w::requestNewWork(requestDef(by))
  action requestWork(r) = w::requestNewWork(r)
  action report(s, push) = acquire(s).then(pass(s, push))
  action group(t, s, push) = report(s, push).then(settle(t))
  action finish(t) = last(t).then(ci(t)).then(merge(t))

  action slotWritten = init.then(start(0)).then(acquire(0)).then(version)
    .then(start(2)).then(group(2, 2, true))
  action slotStopped = slotWritten.then(stop(2))
  action finishSlotBase = pass(0, false).then(settle(0)).then(finish(0))
    .then(start(1)).then(group(1, 1, false)).then(finish(1)).then(close)
  action lastStopped = init.then(start(0)).then(group(0, 0, true)).then(stop(0))
  action compositionStarted = init.then(start(0))
  action takeoverLive = init.then(start(0)).then(start(1)).then(group(1, 0, true)).then(acquire(1))
  action defaultWorker = init.then(start(0)).then(group(0, 0, false)).then(acquire(1))
  action readyWork = init.then(start(0)).then(start(1)).then(group(1, 0, true))
    .then(group(1, 1, false)).then(tell(1)).then(ci(1)).then(last(1)).then(subReport(0))
  action readyParent = readyWork.then(start(2)).then(ci(0)).then(last(0))
    .then(group(2, 2, false)).then(finish(2))
  action ciResult(t, result) = w::doCiReport(t, result)
  action takeHead(t) = w::doTakeHead(t)
  action startFix(t) = w::startFix(t)
  action runFix(t) = w::runFix(t)
  action endFix(t, push) = w::doEndFix(t, push)
  action afterFix(t) = w::afterFix(t)
  action defaultFixRunning = init.then(start(0)).then(group(0, 0, false)).then(group(0, 1, true))
    .then(ciResult(0, "fail")).then(startFix(0)).then(runFix(0))
  action ownerReadyPrefix = init.then(start(0)).then(start(4)).then(group(4, 4, true))
    .then(group(4, 5, false)).then(tell(4)).then(start(1)).then(group(1, 0, true))
    .then(group(1, 1, false)).then(tell(1)).then(ci(1)).then(last(1))
    .then(start(2)).then(group(2, 2, false)).then(ci(2)).then(last(2)).then(subReport(0))
  action changedInputOffered = ownerReadyPrefix.then(ciResult(4, "fail")).then(startFix(4)).then(runFix(4))
    .then(endFix(4, true)).then(afterFix(4)).then(group(4, 5, false)).then(tell(4))
  action mergedIndependent = init.then(start(0)).then(group(0, 0, true)).then(group(0, 1, false))
    .then(tell(0)).then(finish(0))
  // composition-handover-chain: child 1's manager 7 acknowledges 8 and 9 at fence 0, and 8 takes over.
  action chainHandedOver = init.then(start(0)).then(start(1)).then(ack(1, 8)).then(ack(1, 9)).then(takeover(1, 8))
  // composition-owner-key: part 1 is done and part 2 implemented when 8 takes over child 1.
  action ownerKeyHandedOver = init.then(start(0)).then(start(1)).then(group(1, 0, true)).then(group(1, 1, false))
    .then(ci(1)).then(last(1)).then(start(2)).then(group(2, 2, true)).then(ack(1, 8)).then(takeover(1, 8))
  // session-resubstitute: the lost implementer's fresh session writes task 0, and task 1 is implemented.
  action resubstitutePrefix = init.then(start(0)).then(acquire(0)).then(loseSession(0)).then(acquire(0))
    .then(pass(0, true)).then(settle(0)).then(group(0, 1, false)).then(tell(0)).then(ci(0)).then(last(0))
    .then(start(1)).then(group(1, 2, true))
  // returns-counted (the default steps): the tester and the reviewer both fail task 0.
  action joinedReview = init.then(start(0)).then(group(0, 0, false)).then(group(0, 1, true)).then(acquire(2))
    .then(acquire(3)).then(failReport(2, Set(0), -1)).then(failReport(3, Set(0), -1))
  // ci-two-checks: check 0 fails and its fix waits; then check 100 fails at the same head.
  action twoChecksFailing = init.then(start(0)).then(start(1)).then(group(0, 0, true)).then(ciResult(0, "fail"))
    .then(startFix(0)).then(ciResult(100, "fail"))
  // fix-failure (the default steps): at the last step, CI fails and the fix fails, naming step 0's group.
  action fixFailed = init.then(start(0)).then(group(0, 0, false)).then(group(0, 1, true)).then(acquire(2))
    .then(acquire(3)).then(pass(2, false)).then(pass(3, false)).then(settle(0)).then(group(0, 4, false))
    .then(ciResult(0, "fail")).then(startFix(0)).then(runFix(0)).then(failFix(0, false, 0))
  // defect-returned: task 0's merger starts and a role reports a defect of task 0.
  action mergingWithDefect = init.then(start(0)).then(group(0, 0, true)).then(group(0, 1, false)).then(tell(0))
    .then(ci(0)).then(last(0)).then(reportDefect(0))
  // session-loss: the implementer's session is lost, its fresh session writes, and the merger and retro start.
  action lostSessionLast = init.then(start(0)).then(acquire(0)).then(loseSession(0)).then(acquire(0))
    .then(pass(0, true)).then(settle(0)).then(group(0, 1, false)).then(tell(0)).then(last(0))
  action zeroReviewPrefix = init.then(start(0)).then(acquire(3)).then(loseSession(3)).then(acquire(3))
    .then(pass(3, true)).then(settle(0)).then(group(0, 1, false)).then(tell(0)).then(ci(0)).then(last(0))
    .then(start(1)).then(group(1, 2, true))
  action deferredReviewPrefix = init.then(start(0)).then(group(0, 0, true)).then(start(1))
    .then(acquire(2)).then(acquire(3)).then(ciResult(0, "fail")).then(startFix(0)).then(runFix(0))
    .then(failReport(2, Set(0), -1)).then(failReport(3, Set(0), -1)).then(settle(1))
  action defaultChange(t, s) = start(t).then(group(t, s, false)).then(group(t, s + 1, true))
    .then(acquire(s + 2)).then(acquire(s + 3)).then(pass(s + 2, false)).then(pass(s + 3, false))
    .then(settle(t)).then(tell(t)).then(group(t, s + 4, false)).then(finish(t))
  action childMergedWithParentWorker = init.then(start(0)).then(start(1)).then(group(1, 0, true))
    .then(group(1, 1, false)).then(tell(1)).then(ci(1)).then(last(1)).then(subReport(0)).then(finish(0))
    .then(start(2)).then(acquire(2))
  action cancelledPersonContinuation = mergedIndependent.then(close).then(requestNewWork("person"))
    .then(endMerger(0)).then(nextChange).then(version)
  action ordinaryRootClosed = init.then(start(0)).then(group(0, 0, true)).then(group(0, 1, false))
    .then(tell(0)).then(ci(0)).then(last(0)).then(manualClose)
  action ordinaryChildClosed = init.then(start(0)).then(start(1)).then(group(1, 0, true))
    .then(group(1, 1, false)).then(tell(1)).then(ci(1)).then(last(1))
    .then(start(2)).then(start(3)).then(group(3, 2, false)).then(ci(3)).then(last(3))
    .then(subReport(2)).then(finish(2)).then(closeIssue(2)).then(start(4)).then(acquire(3)).then(personCloses(1))
  action finishOrdinaryChild = start(0).then(start(1)).then(group(1, 0, true)).then(group(1, 1, false))
    .then(tell(1)).then(ci(1)).then(last(1)).then(subReport(0)).then(finish(0)).then(closeIssue(1))
  // The original finding's acts (dispatch://INFRA-6542/comment/bfa5c156-fda7-49dc-9cdb-f0490f342d7d, its 16 states
  // on composition-readiness): the child's agreed check passes, a person closes the parent while the child's tasks
  // run, and the child's tasks then finish, their implementation in no merge. The finding's run took the CI pass of
  // task 1 within its settle (the reduction R1); here it is an act of its own.
  action parentClosedChildFinished = init.then(start(0)).then(start(1)).then(acquire(0)).then(check(1, 0))
    .then(manualClose).then(pass(0, true)).then(settle(1)).then(acquire(1)).then(pass(1, false)).then(tell(1))
    .then(ci(1)).then(settle(1)).then(last(1)).then(subReport(0)).then(ci(0)).then(last(0))
  // The restricted mixed-defect diagnostic's exact prefix, also used with one explicitly supplied owner repair.
  action mixedDefectBeforeReport = init.then(start(0)).then(start(1))
    .then(group(1, 0, true)).then(group(1, 1, false)).then(manualClose)
    .then(tell(1)).then(ci(1)).then(last(1)).then(subReport(0)).then(ci(0)).then(last(0)).then(check(1, 0))
    .then(start(3)).then(start(4)).then(group(4, 3, true)).then(group(4, 4, false)).then(tell(4))
    .then(ci(4)).then(last(4)).then(subReport(3)).then(finish(3)).then(closeIssue(2))
    .then(start(6)).then(group(6, 6, true)).then(group(6, 7, false)).then(tell(6)).then(finish(6))
  action mixedDefectWaiting = mixedDefectBeforeReport.then(reportDefect(6)).then(endRetro(6, false))
  action mixedOwnDefectWaiting = mixedDefectBeforeReport.then(reportDefect(0)).then(endRetro(6, false))
  action interruptedRoleDefectBeforeRoute = parentClosedChildFinished.then(reportDefect(0))
  // Derive the generated continuation and its first step from the state's reserved definitions, not guessed IDs.
  action runDefaultContinuation(i) = {
    val t = w::nextTask(w::state, i, w::state.generation.get(i) - 1)
    val s = w::state.info.stepsOf.get(t).filter(u => w::state.info.posOf.get(u) == 0).getOnlyElement()
    defaultChange(t, s)
  }
}

module v44_input {
  import plan_form.Setup from "./plan_form"
  import examples.FIXTURES from "./examples"
  pure def named(name: str): Setup = FIXTURES.select(r => r.name == name)[0]
}
