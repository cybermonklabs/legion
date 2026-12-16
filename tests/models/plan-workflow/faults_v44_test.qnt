module faults_v44_test {
  import plan_form.* from "./plan_form"
  import examples.* from "./examples"
  import v44_input.named from "./v44_cases"
  pure val STALE_TWICE: Setup = named("stale-twice").with("reduce", false)
  import workflow(PLANS = [], TEXTS = Set("approved"), SETUPS = [STALE_TWICE], DROP = "rerun-failure-goes-on",
    FOCUS = Set(), REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 0, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as rfg from "./workflow"
  import workflow(PLANS = [returnsTogether], TEXTS = Set("approved"), SETUPS = [], DROP = "return-waits-fix",
    FOCUS = Set(), REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as rwf from "./workflow"
  import workflow(PLANS = [earlyPlan], TEXTS = Set("approved"), SETUPS = [], DROP = "refusal-complete",
    FOCUS = Set(), REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 0, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as missingReviewer from "./workflow"
  import v44_cases(CASE = named("evidence-lifecycle"), FAULT = "close-production") as unpassedLook from "./v44_cases"
  import v44_cases(CASE = named("evidence-lifecycle"), FAULT = "production-pending-notice") as pendingNotice from "./v44_cases"
  import v44_cases(CASE = named("defect-returned"), FAULT = "retro-findings-notice") as retroNotice from "./v44_cases"

  pure val noDisposition = named("version-slot").with("proposals",
    [proposal(0, versionSlotAdded), proposal(0, versionSlotBase).with("dispositions", Map())])
  import v44_cases(CASE = noDisposition, FAULT = "disposition-required") as required from "./v44_cases"
  import v44_cases(CASE = named("disposition-cancel"), FAULT = "disposition-retention") as retention from "./v44_cases"
  pure val badTransfer = named("disposition-cancel").with("proposals", [proposal(0, versionSlotAdded),
    proposal(0, versionSlotBase).with("dispositions", Map(2 -> cancelled(Set(21), 2)
      .with("kind", "transfer").with("binding", 999)))])
  import v44_cases(CASE = badTransfer, FAULT = "disposition-transfer") as transfer from "./v44_cases"
  import v44_cases(CASE = named("disposition-check"), FAULT = "cancellation-no-pass") as cancelPass from "./v44_cases"
  import v44_cases(CASE = named("composition-needs").with("composition", compositionInputs.with("archives", 2)),
    FAULT = "retention-immutable") as immutable from "./v44_cases"
  import v44_cases(CASE = named("disposition-check"), FAULT = "close-agreed") as agreed from "./v44_cases"
  import v44_cases(CASE = named("composition-readiness"), FAULT = "close-included") as included from "./v44_cases"
  import v44_cases(CASE = named("composition-cycle"), FAULT = "composition-cycle") as cycle from "./v44_cases"
  import v44_cases(CASE = named("composition-missing"), FAULT = "composition-resolves") as missing from "./v44_cases"
  import v44_cases(CASE = named("composition-needs"), FAULT = "affected-waits") as blanket from "./v44_cases"
  import v44_cases(CASE = named("composition-needs"), FAULT = "repository-subjects") as repositories from "./v44_cases"
  import v44_cases(CASE = named("composition-handover"), FAULT = "handover-ack") as ack from "./v44_cases"
  import v44_cases(CASE = named("composition-handover"), FAULT = "handover-preserves") as restart from "./v44_cases"
  import v44_cases(CASE = named("composition-subset"), FAULT = "claim-source") as source from "./v44_cases"
  import v44_cases(CASE = named("composition-subset"), FAULT = "claim-exclusive") as compete from "./v44_cases"
  import v44_cases(CASE = named("composition-views"), FAULT = "canonical-admission") as duplicate from "./v44_cases"
  import v44_cases(CASE = named("composition-views"), FAULT = "start-reservation") as unreserved from "./v44_cases"
  import v44_cases(CASE = named("composition-handover"), FAULT = "management-fence") as stale from "./v44_cases"
  import v44_cases(CASE = named("composition-default-child"), FAULT = "default-child-boundary") as boundary from "./v44_cases"
  import v44_cases(CASE = named("composition-default-child"), FAULT = "child-file-preserves") as childRestart from "./v44_cases"
  import v44_cases(CASE = named("composition-readiness"), FAULT = "child-work-not-checks") as readiness from "./v44_cases"
  import v44_cases(CASE = named("composition-legacy"), FAULT = "legacy-task-waits") as legacy from "./v44_cases"
  import v44_cases(CASE = named("composition-readiness"), FAULT = "manual-no-pass") as manual from "./v44_cases"

  run dispositionGuardOffRetainedDomainTest = required::slotStopped.then(required::version).then(required::finishSlotBase)
    .expect(required::state.writes.get(2) == 1 and required::state.head.get(2) == Set(21) and not(required::noLostWork))
  run dispositionRetentionFaultTest = retention::slotWritten.then(retention::archive(2, false))
    .then(retention::stop(2)).then(retention::version).then(retention::finishSlotBase).expect(not(retention::noLostWork))
  run invalidTransferFaultTest = transfer::slotStopped.then(transfer::version).then(transfer::finishSlotBase)
    .expect(not(transfer::noLostWork))
  run cancellationAsCheckPassFaultTest = cancelPass::lastStopped.then(cancelPass::archive(0, true))
    .then(cancelPass::version).then(cancelPass::close).expect(not(cancelPass::closeOnlyWhenDone))
  run archivalTagsImmutableFaultTest = immutable::init.then(immutable::start(0)).then(immutable::start(1))
    .then(immutable::group(1, 0, true)).then(immutable::archive(1, true)).then(immutable::start(4))
    .then(immutable::group(4, 4, true)).then(immutable::archive(4, true)).expect(not(immutable::dispositionRetained))
  run agreedCheckCloseFaultTest = agreed::lastStopped.then(agreed::archive(0, true)).then(agreed::version)
    .then(agreed::close).expect(not(agreed::closeOnlyWhenDone))
  run readyChildOnlyCloseFaultTest = included::readyParent.then(included::close).expect(not(included::closeOnlyWhenDone))
  run perIssueOnlyCycleFaultTest = cycle::compositionStarted.then(cycle::version).expect(not(cycle::composedWaits))
  run missingNeedTakenFaultTest = missing::compositionStarted.then(missing::version).expect(not(missing::composedWaits))
  run blanketOpenChildWaitFaultTest = blanket::compositionStarted.expect(not(blanket::composedWaits))
  run crossRepositoryHistoryJoinFaultTest = repositories::init.then(repositories::start(0)).then(repositories::start(4))
    .then(repositories::group(4, 4, true)).then(repositories::group(4, 5, false)).then(repositories::tell(4))
    .then(repositories::finish(4)).then(repositories::start(2)).expect(not(repositories::composedWaits))
  run noAcknowledgementTakeoverFaultTest = ack::takeoverLive.then(ack::takeover(1, 8)).expect(not(ack::handoverAndClaims))
  run takeoverRestartsStepFaultTest = restart::takeoverLive.then(restart::ack(1, 8)).then(restart::takeover(1, 8))
    .expect(not(restart::handoverAndClaims))
  run subsetChangesSourcePlanFaultTest = source::init.then(source::claim(8, Set(0, 1))).expect(not(source::handoverAndClaims))
  run competingClaimTakesLiveUnitFaultTest = compete::init.then(compete::claim(8, Set(0, 1)))
    .then(compete::claim(9, Set(1))).expect(not(compete::handoverAndClaims))
  run duplicateQueuedViewExecutionFaultTest = duplicate::init.then(duplicate::admit(0, 8)).then(duplicate::admit(0, 9))
    .expect(not(duplicate::identity))
  run startWithoutReservationFaultTest = unreserved::init.then(unreserved::start(0)).expect(not(unreserved::identity))
  run staleManagementStartFaultTest = stale::takeoverLive.then(stale::ack(1, 8)).then(stale::takeover(1, 8))
    .then(stale::admit(2, 7)).expect(not(stale::handoverAndClaims))
  run defaultChildBoundaryBypassFaultTest = boundary::defaultWorker.then(boundary::fileChild(1))
    .then(boundary::pass(1, true)).then(boundary::settle(0)).expect(not(boundary::childWaitsAndReadiness))
  run filedChildRestartsWorkerFaultTest = childRestart::defaultWorker.then(childRestart::fileChild(1))
    .expect(not(childRestart::childWaitsAndReadiness))
  run childCheckBlocksWorkFaultTest = readiness::readyWork.expect(not(readiness::childWaitsAndReadiness))
  // Reuse start-needs on a canonical child, not the flat early-plan control: its owner has not reported readiness.
  import v44_cases(CASE = named("composition-readiness"), FAULT = "start-needs") as prematureChild from "./v44_cases"
  run consumerStartsBeforeChildMilestoneFaultTest = prematureChild::init.then(prematureChild::start(0))
    .then(prematureChild::start(2))
    .expect(prematureChild::phaseOf(0) == "run" and prematureChild::phaseOf(1) == "wait" and
      prematureChild::phaseOf(2) == "run" and not(prematureChild::onlyAllowedStarts) and
      not(prematureChild::childWaitsAndReadiness) and not(prematureChild::startOrder))
  run legacyBlanketWaitFaultTest = legacy::init.then(legacy::start(1)).then(legacy::acquire(1)).then(legacy::version)
    .expect(not(legacy::childWaitsAndReadiness))
  run manualCloseCreatesPassFaultTest = manual::readyParent.then(manual::manualClose).expect(not(manual::closeOnlyWhenDone))
  import v44_cases(CASE = named("role-declarations").with("composition",
    declarationInputs.with("roleIds", Map(0 -> 999))), FAULT = "declaration-admission") as declaration from "./v44_cases"
  import v44_cases(CASE = named("session-loss"), FAULT = "lost-session-notice") as lostNotice from "./v44_cases"
  import v44_cases(CASE = named("session-loss"), FAULT = "session-authorship") as lostAuthor from "./v44_cases"
  import v44_cases(CASE = named("session-loss"), FAULT = "cutover-preserves") as cutover from "./v44_cases"
  run undeclaredRoleAdmissionFaultTest = declaration::init.then(declaration::start(0)).expect(not(declaration::onlyAllowedStarts))
  run lostSessionNoticeFaultTest = lostNotice::init.then(lostNotice::start(0)).then(lostNotice::acquire(0))
    .then(lostNotice::loseSession(0)).expect(not(lostNotice::identity))
  run sessionReplacementRewritesAuthorshipFaultTest = lostAuthor::init.then(lostAuthor::start(0))
    .then(lostAuthor::group(0, 0, true)).then(lostAuthor::loseSession(0)).expect(not(lostAuthor::identity))
  run canonicalizationRestartsWorkerFaultTest = cutover::init.then(cutover::start(0)).then(cutover::acquire(0))
    .then(cutover::canonicalize).expect(not(cutover::handoverAndClaims))
  import v44_cases(CASE = named("composition-unplanned"), FAULT = "subworkflow-selected") as unplanned from "./v44_cases"
  import v44_cases(CASE = named("composition-explicit-child"), FAULT = "explicit-child-scope") as explicitScope from "./v44_cases"
  run unplannedChildReportsReadyFaultTest = unplanned::init.then(unplanned::takeover(1, 8))
    .then(unplanned::start(0)).then(unplanned::subReport(0))
    .expect(not(unplanned::childWaitsAndReadiness))
  run explicitPlanGetsDefaultChildWaitFaultTest = explicitScope::defaultWorker.then(explicitScope::fileChild(1))
    .expect(not(explicitScope::childWaitsAndReadiness))
  import v44_cases(CASE = named("composition-current-owner-pass"), FAULT = "owner-ready-at-subject") as ownerPass from "./v44_cases"
  import v44_cases(CASE = named("version-done-attester"), FAULT = "attests-not-done") as doneAttester from "./v44_cases"
  run changedSubjectKeepsOldOwnerPassFaultTest = ownerPass::changedInputOffered.then(ownerPass::takeHead(0))
    .expect(not(ownerPass::childWaitsAndReadiness))
  run doneTargetAttesterVersionFaultTest = doneAttester::mergedIndependent.then(doneAttester::version)
    .expect(not(doneAttester::onlyAllowedStarts))
  import v44_cases(CASE = named("composition-handover-chain"), FAULT = "ack-current") as staleAck from "./v44_cases"
  run earlierHolderAckFaultTest = staleAck::chainHandedOver.then(staleAck::takeoverAt(1, 9, 1, -1))
    .expect(not(staleAck::handoverAndClaims))
  import v44_cases(CASE = named("composition-reparent"), FAULT = "reparent-supported") as reparent from "./v44_cases"
  run unsupportedParentFaultTest = reparent::init.then(reparent::ack(3, 0)).then(reparent::takeoverAt(3, 0, 0, 7))
    .expect(not(reparent::handoverAndClaims))
  import v44_cases(CASE = named("composition-approval"), FAULT = "source-approval") as unapproved from "./v44_cases"
  run pendingApprovalStartFaultTest = unapproved::init.then(unapproved::start(0)).then(unapproved::start(1))
    .expect(not(unapproved::startOrder))
  import v44_cases(CASE = named("composition-approval"), FAULT = "execution-access") as denied from "./v44_cases"
  run deniedActorClaimFaultTest = denied::init.then(denied::start(0)).then(denied::start(2))
    .then(denied::claim(8, Set(3))).expect(not(denied::handoverAndClaims))
  import v44_cases(CASE = named("composition-owner-key"), FAULT = "owner-key-current") as earlierOwner from "./v44_cases"
  run earlierOwnerDoesOwnerKeyedStepFaultTest = earlierOwner::ownerKeyHandedOver.then(earlierOwner::acquire(3))
    .expect(not(earlierOwner::handoverAndClaims))
  import v44_cases(CASE = named("session-resubstitute"), FAULT = "resubstitute-current") as ownReview from "./v44_cases"
  run replacementReviewsOwnWriteFaultTest = ownReview::resubstitutePrefix.then(ownReview::acquire(3))
    .then(ownReview::ci(1)).expect(not(ownReview::completion))
  import v44_cases(CASE = named("composition-hold-cycle"), FAULT = "composition-holds") as holdsUnread from "./v44_cases"
  run cycleThroughLegacyWaitFaultTest = holdsUnread::compositionStarted.then(holdsUnread::version)
    .expect(not(holdsUnread::composedWaits))
  import v44_cases(CASE = named("composition-cycle"), FAULT = "refusal-atomic") as partialRefusal from "./v44_cases"
  run refusedVersionRecordsDispositionsFaultTest = partialRefusal::compositionStarted.then(partialRefusal::version)
    .expect(not(partialRefusal::composedWaits))
  import v44_cases(CASE = named("composition-handover"), FAULT = "refusal-answers") as silent from "./v44_cases"
  run silentRefusalFaultTest = silent::takeoverLive.then(silent::takeover(1, 8)).expect(not(silent::handoverAndClaims))
  import v44_cases(CASE = named("returns-counted"), FAULT = "return-counts") as uncounted from "./v44_cases"
  run uncountedJoinedReturnFaultTest = uncounted::joinedReview.then(uncounted::settle(0))
    .expect(not(uncounted::returnAccounting))
  import v44_cases(CASE = named("returns-counted"), FAULT = "returns-never-stop") as countStops from "./v44_cases"
  run countStopsTaskFaultTest = countStops::joinedReview.then(countStops::settle(0))
    .expect(not(countStops::returnAccounting))
  import v44_cases(CASE = named("ci-two-checks"), FAULT = "fix-delivers") as undelivered from "./v44_cases"
  run failureLeftToNoFixFaultTest = undelivered::twoChecksFailing.expect(not(undelivered::oneFixPerHead))
  import v44_cases(CASE = named("fix-failure"), FAULT = "fix-failure") as failedFixLost from "./v44_cases"
  run failedFixVerdictIgnoredFaultTest = failedFixLost::fixFailed.then(failedFixLost::afterFix(0))
    .expect(not(failedFixLost::returnAccounting))
  import v44_cases(CASE = named("evidence-lifecycle"), FAULT = "check-failure-next") as unqueued from "./v44_cases"
  run failedCheckQueuesNothingFaultTest = unqueued::mergedIndependent.then(unqueued::checkResult(0, 0, "fail"))
    .expect(not(unqueued::verificationLifecycle))
  import v44_cases(CASE = named("evidence-lifecycle"), FAULT = "evidence-invalidates") as stalePass from "./v44_cases"
  run invalidatedPassKeptFaultTest = stalePass::mergedIndependent.then(stalePass::check(0, 0))
    .then(stalePass::checkResult(0, 0, "pending")).expect(not(stalePass::verificationLifecycle))
  import v44_cases(CASE = named("evidence-lifecycle"), FAULT = "production-look") as noLook from "./v44_cases"
  run mergeOpensNoLookFaultTest = noLook::mergedIndependent.expect(not(noLook::verificationLifecycle))
  import v44_cases(CASE = named("evidence-lifecycle"), FAULT = "production-reopen") as endedLook from "./v44_cases"
  run laterCheckLeavesProductionLookEndedFaultTest = endedLook::mergedIndependent
    .then(endedLook::productionResult(0, "none")).then(endedLook::check(0, 0))
    .expect(endedLook::state.graph.productionEnded == Set(0) and endedLook::state.graph.productionPasses == Set() and
      not(endedLook::verificationLifecycle) and endedLook::viol == Set("verificationLifecycle"))
  import v44_cases(CASE = named("evidence-lifecycle"), FAULT = "post-close-notifies") as reopened from "./v44_cases"
  run failureAfterCloseReopensFaultTest = reopened::mergedIndependent.then(reopened::check(0, 0))
    .then(reopened::production(0)).then(reopened::close).then(reopened::checkResult(0, 0, "fail"))
    .expect(not(reopened::verificationLifecycle))
  import v44_cases(CASE = named("evidence-lifecycle"), FAULT = "next-change-work") as noWork from "./v44_cases"
  run nextChangeWithoutWorkFaultTest = noWork::mergedIndependent.then(noWork::checkResult(0, 0, "fail"))
    .then(noWork::endMerger(0)).then(noWork::nextChange).expect(not(noWork::verificationLifecycle))
  import v44_cases(CASE = named("evidence-lifecycle"), FAULT = "next-change-done") as earlyChange from "./v44_cases"
  run nextChangeBeforeMergerEndsFaultTest = earlyChange::mergedIndependent.then(earlyChange::checkResult(0, 0, "fail"))
    .then(earlyChange::nextChange).expect(not(earlyChange::verificationLifecycle))
  import v44_cases(CASE = named("defect-returned"), FAULT = "defect-exclusive") as doubleDefect from "./v44_cases"
  run returnedDefectStillWaitsFaultTest = doubleDefect::mergingWithDefect.then(doubleDefect::refuseMerge(0))
    .expect(not(doubleDefect::verificationLifecycle))
  import v44_cases(CASE = named("session-loss"), FAULT = "retro-agent") as lostRetro from "./v44_cases"
  run retroByLostSessionFaultTest = lostRetro::lostSessionLast.expect(not(lostRetro::oneRetroPerMerge))
  import v44_cases(CASE = named("composition-park"), FAULT = "park-keeps-verification") as parkedChecks from "./v44_cases"
  run parkDropsChildCheckFaultTest = parkedChecks::defaultWorker.then(parkedChecks::fileChild(1))
    .then(parkedChecks::parkChild(1)).expect(not(parkedChecks::verificationLifecycle))
  import v44_cases(CASE = named("composition-invalidate"), FAULT = "invalidation-scoped") as blanketHold from "./v44_cases"
  run invalidationHoldsAllWorkFaultTest = blanketHold::init.then(blanketHold::readyChild(1)).then(blanketHold::start(0))
    .then(blanketHold::start(1)).then(blanketHold::invalidateChild(1)).expect(not(blanketHold::childWaitsAndReadiness))
  import v44_cases(CASE = named("composition-legacy"), FAULT = "legacy-explicit-replace") as legacyDropped from "./v44_cases"
  run unnamedLegacyWaitDroppedFaultTest = legacyDropped::init.then(legacyDropped::start(1)).then(legacyDropped::acquire(1))
    .then(legacyDropped::version).expect(not(legacyDropped::childWaitsAndReadiness))
  import v44_cases(CASE = named("session-zero-review"), FAULT = "resubstitute-disjoint") as colliding from "./v44_cases"
  run stepZeroReplacementCollisionFaultTest = colliding::zeroReviewPrefix.then(colliding::acquire(0))
    .then(colliding::ci(1)).expect(not(colliding::completion))
  import v44_cases(CASE = named("deferred-review"), FAULT = "deferred-review") as deferred from "./v44_cases"
  run deferredReviewRoundLostFaultTest = deferred::deferredReviewPrefix
    .then(deferred::endFix(0, false)).then(deferred::afterFix(0))
    .expect(not(deferred::returnAccounting))
  import v44_cases(CASE = named("legacy-part-replace"), FAULT = "legacy-part-specific") as wholeOnly from "./v44_cases"
  run validPartLegacyReplacementRefusedFaultTest = wholeOnly::compositionStarted.then(wholeOnly::version)
    .expect(not(wholeOnly::childWaitsAndReadiness))
  import v44_cases(CASE = named("issue-continuation"), FAULT = "cause-issue") as rootCause from "./v44_cases"
  run childCauseAssignedToRootFaultTest = rootCause::childMergedWithParentWorker
    .then(rootCause::checkResult(1, 0, "fail")).expect(not(rootCause::verificationLifecycle))
  import v44_cases(CASE = named("issue-continuation"), FAULT = "issue-continuation") as globalGate from "./v44_cases"
  run unrelatedParentBlocksChildChangeFaultTest = globalGate::childMergedWithParentWorker
    .then(globalGate::checkResult(1, 0, "fail")).then(globalGate::endMerger(0))
    .expect(not(globalGate::verificationLifecycle))
  import v44_cases(CASE = named("detached-child"), FAULT = "request-routing") as unrouted from "./v44_cases"
  run departedChildKeepsOldParentFaultTest = unrouted::ordinaryChildClosed.then(unrouted::manualClose)
    .then(unrouted::requestWork(childRequest.with("active", false))).expect(not(unrouted::verificationLifecycle))
  import v44_cases(CASE = named("ordinary-child"), FAULT = "request-classification") as siblingMerge from "./v44_cases"
  run mergedSiblingClassifiesChildFaultTest = siblingMerge::ordinaryChildClosed
    .then(siblingMerge::requestWork(childRequest)).expect(not(siblingMerge::verificationLifecycle))
  import v44_cases(CASE = named("request-empty-selected"), FAULT = "request-obligation") as lostRequest from "./v44_cases"
  run personRequestAutomaticallyClosedFaultTest = lostRequest::init.then(lostRequest::close)
    .then(lostRequest::requestNewWork("person")).then(lostRequest::close).expect(not(lostRequest::closeOnlyWhenDone))
  import v44_cases(CASE = named("request-cancel"), FAULT = "request-requeue") as unrequeued from "./v44_cases"
  run cancelledPersonRequestLostFaultTest = unrequeued::cancelledPersonContinuation.then(unrequeued::endRetro(0, false))
    .expect(unrequeued::onlyPersonalClose and not(unrequeued::completion) and not(unrequeued::verificationLifecycle))
  import v44_cases(CASE = named("ordinary-root"), FAULT = "run-history") as erasedRun from "./v44_cases"
  run ordinaryRunErasesEarlierWriteFaultTest = erasedRun::ordinaryRootClosed.then(erasedRun::requestNewWork("person"))
    .expect(not(erasedRun::noLostWork))
  import v44_cases(CASE = named("detached-child"), FAULT = "issue-close-scope") as rootClosed from "./v44_cases"
  run closedRootFreezesDetachedChildFaultTest = rootClosed::ordinaryChildClosed.then(rootClosed::manualClose)
    .then(rootClosed::requestWork(childRequest.with("active", false))).expect(not(rootClosed::completion))
  // External interruption (c-composition-model's fixtures ten to twelve). With no notice, fixture ten without its
  // owner's version gives back the silent stuck state of the original finding's 16-state run once the resume is spent.
  pure val interruptionOnly = named("composition-interruption").with("bounds", noBounds).with("proposals", [])
  import v44_cases(CASE = interruptionOnly, FAULT = "interruption-notice") as untold from "./v44_cases"
  run interruptionWithoutNoticeFaultTest = untold::parentClosedChildFinished.then(untold::resume(1))
    .expect(untold::state.notices == Set() and untold::state.graph.interruptNotices == Set() and
      untold::interruptions != Set() and not(untold::noSilentStuck))
  import v44_cases(CASE = named("composition-interruption-scope"), FAULT = "interruption-scope") as parentage
    from "./v44_cases"
  run interruptionByParentageFaultTest = parentage::init.then(parentage::start(0)).then(parentage::start(1))
    .then(parentage::group(1, 0, true)).then(parentage::group(1, 1, false)).then(parentage::manualClose)
    .expect(parentage::state.graph.interrupted.exists(x => x.unit == 3) and not(parentage::externalInterruption))
  import v44_cases(CASE = named("composition-interruption"), FAULT = "interruption-stands") as cleared
    from "./v44_cases"
  run interruptionClearedByResumeFaultTest = cleared::parentClosedChildFinished.then(cleared::resume(1))
    .expect(cleared::state.graph.interrupted == Set() and not(cleared::externalInterruption))
  import v44_cases(CASE = named("composition-interruption"), FAULT = "interruption-open") as closedChild
    from "./v44_cases"
  run interruptedChildClosedFaultTest = closedChild::parentClosedChildFinished
    .expect(closedChild::closed(1) and closedChild::state.mainSet == Set() and not(closedChild::noLostWork))
  import v44_cases(CASE = named("composition-labelled-handover"), FAULT = "handover-selection") as rerun
    from "./v44_cases"
  run handoverStartsSecondExecutionFaultTest = rerun::init.then(rerun::start(0)).then(rerun::start(1))
    .then(rerun::group(1, 0, true)).then(rerun::manualClose).then(rerun::handOver(1))
    .expect(rerun::state.graph.runs.get(1) == 1 and not(rerun::handoverAndClaims))

  // Same restored-case inputs as the positive test: one version, one original repair slot, one noticed defect.
  // Removing the fair owner act leaves that input unspent and gives back the restricted diagnostic's deadlock.
  import v44_cases(CASE = named("composition-interruption-defect"), FAULT = "action-owner-defect") as noOwnerRepair
    from "./v44_cases"
  run noticedDefectWithoutOwnerRepairFaultTest = noOwnerRepair::mixedDefectWaiting
    .expect(noOwnerRepair::state.left.versions == 1 and noOwnerRepair::state.present == Set(0, 1, 2, 3, 4, 5, 6) and
      noOwnerRepair::state.mainSet == Set(31, 61) and noOwnerRepair::state.notices.contains((6, "told")) and
      noOwnerRepair::waitingDefects.exists(d => d.id == 0 and d.kind == "role" and d.issue == 3 and d.task == 6) and
      noOwnerRepair::state.graph.interrupted.exists(x => x.unit == 5 and x.issue == 0 and x.merge == 2) and
      noOwnerRepair::versionRefusals == Set() and not(noOwnerRepair::canVersion) and
      not(noOwnerRepair::versionEnabled) and not(noOwnerRepair::canInterruptVersion) and
      noOwnerRepair::noWorkflowProgress and not(noOwnerRepair::completion) and noOwnerRepair::noSilentStuck and
      noOwnerRepair::noLostWork and noOwnerRepair::externalInterruption and noOwnerRepair::viol == Set())

  import v44_cases(CASE = named("composition-interruption-defect-route"), FAULT = "defect-exemption-standing")
    as staleDefectExemption from "./v44_cases"
  // The repaired route leaves only the closed issue's own task 2 interrupted, with no route of its own.
  run repairedRouteKeepsDefectExcludedFaultTest = staleDefectExemption::interruptedRoleDefectBeforeRoute
    .then(staleDefectExemption::version)
    .expect(staleDefectExemption::state.graph.interrupted == Set({ unit: 2, issue: 0, merge: 2 }) and
      staleDefectExemption::waitingDefects.exists(d => d.id == 0 and d.task == 0 and d.runId == 0) and
      staleDefectExemption::defectExcluded(1, 0) and not(staleDefectExemption::externalInterruption) and
      staleDefectExemption::noLostWork and staleDefectExemption::noSilentStuck and
      staleDefectExemption::viol == Set("externalInterruption"))
  import v44_cases(CASE = named("composition-interruption-defect"), FAULT = "defect-exemption-scope")
    as broadDefectExemption from "./v44_cases"
  run otherTaskDefectExcludedFaultTest = broadDefectExemption::mixedDefectWaiting
    .expect(broadDefectExemption::waitingDefects.exists(d => d.id == 0 and d.task == 6 and d.issue == 3) and
      broadDefectExemption::state.graph.interrupted.exists(x => x.unit == 5) and
      not(broadDefectExemption::state.graph.interrupted.exists(x => x.unit == 6)) and
      broadDefectExemption::defectExcluded(3, 0) and not(broadDefectExemption::externalInterruption) and
      broadDefectExemption::noLostWork and broadDefectExemption::noSilentStuck and
      broadDefectExemption::viol == Set("externalInterruption"))

  import v44_cases(CASE = named("composition-interruption-own-defect"), FAULT = "defect-exemption-cached")
    as cachedDefect from "./v44_cases"
  run cachedExemptionClearedByResumeFaultTest = cachedDefect::mixedOwnDefectWaiting.then(cachedDefect::resume(1))
    .expect(cachedDefect::state.graph.interrupted.exists(x => x.unit == 0) and
      cachedDefect::state.graph.runs.get(0) == 0 and cachedDefect::state.graph.runs.get(1) == 0 and
      cachedDefect::waitingDefects.exists(d => d.id == 0 and d.task == 0 and d.runId == 0) and
      not(cachedDefect::defectExcluded(1, 0)) and not(cachedDefect::completion) and
      not(cachedDefect::externalInterruption) and cachedDefect::defectNotice and cachedDefect::noSilentStuck and
      cachedDefect::noLostWork and cachedDefect::viol == Set("externalInterruption"))
  import v44_cases(CASE = named("composition-interruption-defect"), FAULT = "defect-notice")
    as noDefectNotice from "./v44_cases"
  run ownDefectNoticeCannotUseInterruptionNoticeFaultTest = noDefectNotice::mixedOwnDefectWaiting
    .expect(noDefectNotice::state.graph.interruptNotices != Set() and
      not(noDefectNotice::state.notices.contains((0, "told"))) and
      noDefectNotice::state.graph.defectNotices == Set() and
      noDefectNotice::waitingDefects.exists(d => d.id == 0 and d.task == 0 and d.runId == 0) and
      noDefectNotice::defectExcluded(1, 0) and noDefectNotice::completion and noDefectNotice::noSilentStuck and
      not(noDefectNotice::defectNotice) and noDefectNotice::externalInterruption and noDefectNotice::noLostWork and
      noDefectNotice::viol == Set("defectNotice"))
  import v44_cases(CASE = named("composition-interruption-defect"), FAULT = "close-defect-exemption")
    as closeExemption from "./v44_cases"
  run realCloseReceivesCompletionExemptionFaultTest = closeExemption::mixedOwnDefectWaiting
    .then(closeExemption::closeIssue(1))
    .expect(closeExemption::closed(1) and closeExemption::state.graph.closes.get(1) == ["automatic"] and
      closeExemption::waitingDefects.exists(d => d.id == 0 and d.task == 0 and d.runId == 0) and
      closeExemption::state.mainSet == Set(31, 61) and not(closeExemption::closeOnlyWhenDone) and
      closeExemption::defectNotice)

  // The v44 returnAccounting monitor detects the dropped return rule; the other transition properties hold.
  run rerunFailureGoesOnDroppedTest = rfg::initSetup(STALE_TWICE).then(rfg::startTask(0)).then(rfg::acquire(0))
    .then(rfg::reportFailure(0, Set(0), -1)).then(rfg::settle(0)).then(rfg::acquire(1)).then(rfg::pass(1, true))
    .then(rfg::settle(0)).then(rfg::confirm(0, 0)).then(rfg::acquire(0)).then(rfg::reportFailure(0, Set(0), -1))
    .then(rfg::settle(0)).expect(rfg::state.phase.get(0) == rfg::Last and rfg::state.pos.get(0) == 2 and
      rfg::canConfirm(rfg::state, 0, 0) and rfg::state.nfail.get(0) == 2 and rfg::viol == Set("returnAccounting") and
      not(rfg::returnAccounting))

  // The fault clears the waiting fix instead of holding the return. These acts inspect that loss and the existing
  // transition properties; the bounded fault search in the report checks the wider property set separately.
  // The v44 returnAccounting monitor detects the dropped return rule; the other transition properties hold.
  run returnWaitsFixDroppedTest = rwf::initPlan(returnsTogether).then(rwf::startTask(1)).then(rwf::startTask(2))
    .then(rwf::acquire(1)).then(rwf::acquire(4)).then(rwf::pass(1, true)).then(rwf::settle(1)).then(rwf::pass(4, false))
    .then(rwf::settle(2)).then(rwf::acquire(2)).then(rwf::pass(2, false)).then(rwf::settle(1)).then(rwf::acquire(3))
    .then(rwf::pass(3, true)).then(rwf::settle(1)).then(rwf::startTask(0)).then(rwf::acquire(0))
    .then(rwf::ciReport(1, "fail")).then(rwf::startFix(1)).then(rwf::reportFailure(0, Set(1), -1))
    .then(rwf::settle(0)).expect(rwf::state.fix.get(1) == rwf::noFix and rwf::state.pos.get(1) == 2 and
      rwf::state.sst.get(3) == rwf::Ready and rwf::viol == Set("returnAccounting") and not(rwf::returnAccounting))

  run unpassedProductionLookCloseFaultTest = unpassedLook::mergedIndependent.then(unpassedLook::check(0, 0))
    .expect(unpassedLook::state.graph.production == Set(0) and unpassedLook::state.graph.productionPasses == Set())
    .then(unpassedLook::close)
    .expect(unpassedLook::closed(0) and not(unpassedLook::closeOnlyWhenDone) and
      unpassedLook::viol == Set("closeOnlyWhenDone"))

  // The same pending agreed check remains after both ways a look can end without a failed observation.
  run productionPendingNoticeFaultTest = pendingNotice::mergedIndependent.then(pendingNotice::productionResult(0, "none"))
    .expect(pendingNotice::state.graph.productionEnded == Set(0) and
      pendingNotice::state.graph.checks == Set((0, 0)) and pendingNotice::state.graph.checkPasses == Set() and
      not(pendingNotice::state.notices.contains((0, "checks-pending"))) and pendingNotice::safe)
    .then(pendingNotice::mergedIndependent).then(pendingNotice::production(0))
    .expect(pendingNotice::state.graph.productionPasses == Set(0) and
      pendingNotice::state.graph.checks == Set((0, 0)) and pendingNotice::state.graph.checkPasses == Set() and
      not(pendingNotice::state.notices.contains((0, "checks-pending"))) and pendingNotice::safe)

  run retroFindingsNoticeFaultTest = retroNotice::mergedIndependent.then(retroNotice::close)
    .then(retroNotice::endRetro(0, true))
    .expect(retroNotice::closed(0) and not(retroNotice::state.notices.contains((-1, "retro-findings"))) and
      retroNotice::waitingDefects == Set() and retroNotice::state.retroRunning == Set() and retroNotice::safe)

  run missingReviewerRefusalFaultTest = all {
    assert(refusals(earlyPlan, "approved") == Set() and
      not(stepIds(earlyPlan).exists(s => earlyPlan.steps.get(s).role == Review)) and
      missingReviewer::admissionStepRefusals(earlyPlan) == Set("missing-reviewer") and
      not(missingReviewer::accepts(earlyPlan, "approved")) and missingReviewer::setups == Set()),
    missingReviewer::init.fail()
  }

}
