// The fixed-action tests of the rules of root spec version 44: the dispositions and compositions, the handovers and
// claims, the lost sessions, the CI fixes and the production looks. The later tests of version 44 are in
// v44_continuation_test.qnt, a module of its own so that the one `quint test` call of each module fits in a CI leg of
// its own.
module v44_test {
  import plan_form.* from "./plan_form"
  import examples.* from "./examples"
  import v44_input.named from "./v44_cases"
  import plans_sim12 as sim12 from "./plans/sim12"
  import v44_cases(CASE = named("disposition-cancel"), FAULT = "") as cancel from "./v44_cases"
  import v44_cases(CASE = named("disposition-invalid"), FAULT = "") as invalid from "./v44_cases"
  import v44_cases(CASE = named("disposition-check"), FAULT = "") as agreed from "./v44_cases"
  import v44_cases(CASE = named("composition-needs"), FAULT = "") as needs from "./v44_cases"
  import v44_cases(CASE = named("composition-cycle"), FAULT = "") as cycle from "./v44_cases"
  import v44_cases(CASE = named("composition-missing"), FAULT = "") as missing from "./v44_cases"
  import v44_cases(CASE = named("composition-handover"), FAULT = "") as handover from "./v44_cases"
  import v44_cases(CASE = named("composition-subset"), FAULT = "") as subset from "./v44_cases"
  import v44_cases(CASE = named("composition-views"), FAULT = "") as views from "./v44_cases"
  import v44_cases(CASE = named("composition-default-child"), FAULT = "") as boundary from "./v44_cases"
  import v44_cases(CASE = named("composition-readiness"), FAULT = "") as readiness from "./v44_cases"
  import v44_cases(CASE = named("composition-legacy"), FAULT = "") as legacy from "./v44_cases"
  pure val NO_DISPOSITION = named("version-slot").with("proposals",
    [proposal(0, versionSlotAdded), proposal(0, versionSlotBase).with("dispositions", Map())])
  import v44_cases(CASE = NO_DISPOSITION, FAULT = "control-filter-removed") as filtered from "./v44_cases"
  import v44_cases(CASE = NO_DISPOSITION, FAULT = "") as absent from "./v44_cases"
  pure val WRONG_REPOSITORY = named("disposition-cancel").with("proposals",
    [proposal(0, versionSlotAdded), removeWithArchive.with("dispositions",
      Map(2 -> cancelled(Set(21), 2).with("repository", 1)))])
  pure val EMPTY_REASON = named("disposition-cancel").with("proposals",
    [proposal(0, versionSlotAdded), removeWithArchive.with("dispositions",
      Map(2 -> cancelled(Set(21), 2).with("reason", "")))])
  import v44_cases(CASE = WRONG_REPOSITORY, FAULT = "") as wrongRepo from "./v44_cases"
  import v44_cases(CASE = EMPTY_REASON, FAULT = "") as emptyReason from "./v44_cases"
  import v44_cases(CASE = named("disposition-transfer"), FAULT = "") as transfer from "./v44_cases"
  import v44_cases(CASE = named("session-loss"), FAULT = "") as session from "./v44_cases"
  import v44_cases(CASE = named("role-declarations"), FAULT = "") as declarations from "./v44_cases"
  import v44_cases(CASE = named("experiment-owner"), FAULT = "") as ownerOnlyRun from "./v44_cases"
  pure val PRODUCTION = named("session-loss").with("composition", noComposition.with("issues",
    Map(0 -> issueDef(-1, 0).with("production", true))))
  import v44_cases(CASE = PRODUCTION, FAULT = "") as production from "./v44_cases"
  // R30: 8 writes its plan after its handover, at child 1's management fence 1.
  pure val HANDOVER_VERSION = named("composition-handover")
    .with("bounds", noBounds.with("versions", 1))
    .with("proposals", [proposal(8, nested.with("tasks", nested.tasks.setBy(2, t => t.with("needs", Set()))))
      .with("fence", 1)])
  import v44_cases(CASE = HANDOVER_VERSION, FAULT = "") as authority from "./v44_cases"
  import v44_cases(CASE = named("composition-unplanned"), FAULT = "") as unplanned from "./v44_cases"
  import v44_cases(CASE = named("composition-explicit-child"), FAULT = "") as explicitScope from "./v44_cases"
  pure val RETAGGED = named("disposition-check").with("bounds",
    named("disposition-check").bounds.with("cleanups", 1)).with("composition", agreedInputs.with("archives", 2))
    .with("proposals", [lastCancelled.with("dispositions", Map(0 -> cancelled(Set(1, 11), 99)))])
  import v44_cases(CASE = RETAGGED, FAULT = "") as retagged from "./v44_cases"
  import v44_cases(CASE = named("composition-current-owner-pass"), FAULT = "") as ownerPass from "./v44_cases"
  import v44_cases(CASE = named("composition-qualified-attester"), FAULT = "") as qualifiedAttester from "./v44_cases"
  import v44_cases(CASE = named("version-done-attester"), FAULT = "") as doneAttester from "./v44_cases"
  pure val MISSED_HEAD = named("disposition-invalid").with("proposals", [
    proposal(0, versionSlotAdded), removeWithArchive.with("dispositions", Map(2 -> cancelled(Set(21, 31), 2)))])
  import v44_cases(CASE = MISSED_HEAD, FAULT = "") as missedHead from "./v44_cases"

  run cancellationRetainsRemovedWritesTest = cancel::slotWritten.then(cancel::archive(2, true))
    .then(cancel::stop(2)).then(cancel::version)
    .expect(cancel::state.graph.dispositions.get(2) == cancelled(Set(21), 2) and
      cancel::state.writes.get(2) == 1 and cancel::state.head.get(2) == Set(21) and cancel::safe)
    .then(cancel::finishSlotBase)
    .expect(cancel::didCancellation and cancel::state.mainSet == Set() and cancel::noLostWork and cancel::safe)

  action invalidRemovalPreserves = {
    nondet before = Set(invalid::state).oneOf()
    invalid::version.expect(invalid::state.with("versions", before.versions).with("left", before.left)
      .with("notices", before.notices).with("measured", before.measured) == before and
      invalid::state.notices.contains((0, "version-refused")) and invalid::safe)
  }
  run missingArchiveRefusedTest = invalid::slotStopped
    .expect(invalid::versionRefusals.contains("version-disposition"))
    .then(invalidRemovalPreserves)
  run localOnlyArchiveRefusedTest = invalid::slotWritten.then(invalid::archive(2, false)).then(invalid::stop(2))
    .expect(invalid::versionRefusals.contains("version-disposition"))
    .then(invalidRemovalPreserves)
  // A review cleanup after the archive leaves that archive short of the actual unmerged head.
  run staleDispositionHeadRefusedTest = invalid::slotWritten.then(invalid::archive(2, true))
    .then(invalid::report(3, true)).then(invalid::stop(2))
    .expect(invalid::state.head.get(2) == Set(21, 31) and
      invalid::versionRefusals.contains("version-disposition"))
    .then(invalidRemovalPreserves)

  // `a.fail()` checks that the move itself is refused, and it assigns no variable, so no move can follow it in
  // the same run. Each refusal below ends its own run from the same prefix that the accepted path continues.
  action lastCancelledAwaitsCheck = agreed::lastStopped.then(agreed::archive(0, true))
    .then(agreed::version)
    .expect(agreed::state.present == Set() and agreed::state.info.tasks == Set() and
      not(agreed::canClose) and agreed::state.graph.checkPasses == Set() and
      agreed::state.graph.production == Set() and agreed::safe)
  run cancellationRefusesCloseBeforeAgreedCheckTest = lastCancelledAwaitsCheck.then(agreed::close.fail())
  run cancellationWaitsForAgreedCheckTest = lastCancelledAwaitsCheck.then(agreed::check(0, 0)).then(agreed::close)
    .expect(agreed::state.closed.contains(0) and agreed::state.merges.get(0) == 0 and
      agreed::state.graph.productionPasses == Set() and agreed::didCancellation and agreed::safe)

  // An explicit person's close is a different transition, not evidence and not an automatic close.
  run manualCloseKeepsMissingChecksTest = readiness::readyParent.then(readiness::manualClose)
    .expect(readiness::didManualClose and readiness::state.graph.checkPasses == Set() and
      readiness::closeOnlyWhenDone and readiness::safe)

  run qualifiedAcyclicNeedsTest = needs::compositionStarted
    .expect(needs::canStart(5) and not(needs::canStart(3)) and not(needs::canStart(2)) and needs::safe)
    .then(needs::start(1)).then(needs::group(1, 0, true)).then(needs::group(1, 1, false))
    .then(needs::tell(1)).then(needs::ci(1)).then(needs::last(1)).then(needs::start(3))
    .expect(needs::didQualifiedNeed and needs::state.head.get(3) == Set() and
      needs::state.graph.revisions.get(3) == Set(1) and
      needs::state.graph.origins.get(1) == (1, 10) and needs::state.graph.origins.get(3) == (0, 10) and needs::safe)
    .then(needs::start(4)).then(needs::group(4, 4, true)).then(needs::group(4, 5, false))
    .then(needs::tell(4)).then(needs::finish(4)).then(needs::start(2))
    .expect(needs::state.head.get(2) == Set() and needs::state.graph.revisions.get(2).contains(41) and needs::safe)
    .then(needs::group(2, 2, false)).then(needs::ci(2)).then(needs::last(2))
    .then(needs::subReport(0)).then(needs::finish(0))
    .then(needs::group(3, 3, false)).then(needs::finish(3))
    .then(needs::start(5)).then(needs::group(5, 6, false)).then(needs::finish(5)).then(needs::close)
    .expect(needs::state.mainSet == Set(1, 41) and needs::state.closed.contains(0) and needs::safe)

  run composedCycleRefusedAtomicallyTest = cycle::compositionStarted.then({
    nondet before = Set(cycle::state).oneOf()
    cycle::version.expect(cycle::state.with("versions", before.versions).with("left", before.left)
      .with("notices", before.notices).with("graph", before.graph).with("measured", before.measured) == before and
      cycle::state.graph.acceptedRefs == compositionRefs and cycle::didCompositionRefused and cycle::safe)
  })
  run missingAndInaccessibleNeedsRefusedAtomicallyTest = missing::compositionStarted.then({
    nondet before = Set(missing::state).oneOf()
    missing::version.expect(missing::state.with("versions", before.versions).with("left", before.left)
      .with("notices", before.notices).with("graph", before.graph).with("measured", before.measured) == before and
      missing::state.graph.refusals.exists(r => r.reason == "missing" and r.to == (1, 999)) and
      missing::state.graph.refusals.exists(r => r.reason == "inaccessible" and r.to == (2, 0)) and missing::safe)
  })
  pure val aliasResolutionAndNonExecutableTest = assert(and {
    resolveWork(compositionPlan, compositionInputs, { from: 3, issue: 1, block: 11 }) == Set(1),
    unresolved(compositionPlan, compositionInputs.with("refs", Set({ from: 3, issue: 99, block: 10 })),
      initialTasks(compositionPlan)).map(r => r.reason) == Set("independent-group"),
    unresolved(compositionPlan, compositionInputs.with("elements", Set((1, 10)))
      .with("refs", Set({ from: 3, issue: 1, block: 10 })), initialTasks(compositionPlan))
      .map(r => r.reason) == Set("non-executable"),
    unresolved(compositionPlan, compositionInputs.with("aliases", Map((1, 11) -> (1, 12), (1, 12) -> (1, 11)))
      .with("refs", Set({ from: 3, issue: 1, block: 11 })), initialTasks(compositionPlan))
      .map(r => r.reason) == Set("alias-cycle")
  })

  run acknowledgedHandoverPreservesExecutionTest = handover::takeoverLive.then({
    nondet before = Set(handover::state).oneOf()
    handover::takeover(1, 8).expect(handover::state.with("graph", before.graph).with("measured", before.measured) == before and
      handover::state.graph.manager.get(1) == 7 and
      handover::state.graph.answers.exists(a => a.to == 8 and a.holder == 7 and a.reason == "acknowledgement-required") and
      handover::safe)
  }).then(handover::ack(1, 9)).then({
    nondet before = Set(handover::state).oneOf()
    handover::takeover(1, 9).expect(handover::state.with("graph", before.graph).with("measured", before.measured) == before and
      handover::state.graph.manager.get(1) == 9 and handover::state.graph.fence.get(1) == 1 and
      handover::state.graph.executors == before.graph.executors and handover::didHandover and handover::safe)
  }).then(handover::admit(2, 7))
    .expect(handover::state.graph.answers.exists(a => a.reason == "start-fenced") and handover::safe)

  run originalSubsetAndCompetingClaimTest = subset::init.then(subset::claim(8, Set(0, 1)))
    .then(subset::claim(9, Set(1)))
    .expect(subset::state.graph.executors.get(1) == Set(8) and
      subset::state.graph.answers.exists(a => a.to == 9 and a.holder == 8 and a.reason == "task-held") and subset::safe)
    .then(subset::start(0)).then(subset::group(0, 0, false)).then(subset::finish(0))
    .then(subset::start(1)).then(subset::group(1, 1, false)).then(subset::finish(1))
    .expect(subset::didSubsetClaim and subset::state.present == Set(0, 1, 2) and not(subset::canClose) and subset::safe)

  // R30: each refusal answers the request it consumed. 9's two claims, each of a task that 8 holds, get two answers
  // with the same recipient, holder and reason.
  pure val TWO_HELD_CLAIMS = named("composition-subset").with("composition",
    claimInputs.with("claims", claimInputs.claims.union(Set({ requester: 9, tasks: Set(0, 1) }))))
  import v44_cases(CASE = TWO_HELD_CLAIMS, FAULT = "") as heldClaims from "./v44_cases"
  run twoHeldClaimsEachAnsweredTest = heldClaims::init.then(heldClaims::claim(8, Set(0, 1)))
    .then(heldClaims::claim(9, Set(1))).then(heldClaims::claim(9, Set(0, 1)))
    .expect(heldClaims::state.graph.answers.filter(a => a.to == 9 and a.holder == 8 and a.reason == "task-held")
      .size() == 2 and heldClaims::viol == Set() and heldClaims::handoverAndClaims)

  run queuedParentAndChildViewOneExecutionTest = views::init.then(views::admit(0, 8)).then(views::admit(0, 9))
    .then(views::start(0)).then(views::takeover(1, 8)).then(views::start(1)).then(views::acquire(0))
    .expect(views::state.graph.executors.get(0) == Set(8) and views::didCanonicalAdmission and views::safe)

  action childBoundaryHoldsWorker = boundary::defaultWorker.then(boundary::fileChild(1))
    .expect(boundary::didChildBoundary and boundary::state.writes.get(1) == 0 and boundary::safe)
    .then(boundary::version).then(boundary::start(1)).then(boundary::acquire(5)).then(boundary::pass(1, true))
    .expect(not(boundary::canSettle(0)) and boundary::state.writes.get(1) == 1 and boundary::safe)
  run defaultChildBoundaryRefusesSettleTest = childBoundaryHoldsWorker.then(boundary::settle(0).fail())
  run defaultChildBoundaryAndLaterIndependentTaskTest = childBoundaryHoldsWorker.then(boundary::readyChild(1))
    .then(boundary::settle(0))
    .expect(boundary::state.pos.get(0) == 2 and boundary::safe)

  run childReadinessIsNotVerificationTest = readiness::readyWork.then(readiness::start(2))
    .expect(readiness::didReadyBeforeVerification and readiness::state.graph.checkPasses == Set() and readiness::safe)
  action parentAwaitsChildCheck = readiness::readyParent
    .expect(not(readiness::canClose) and readiness::state.graph.checkPasses == Set() and readiness::safe)
  run childVerificationRefusesCloseTest = parentAwaitsChildCheck.then(readiness::close.fail())
  run childVerificationHoldsCloseTest = parentAwaitsChildCheck.then(readiness::check(1, 0)).then(readiness::close)
    .expect(readiness::state.closed.contains(0) and readiness::safe)

  run legacyWaitKeepsOnlyHeldTaskTest = legacy::init.then(legacy::start(1)).then(legacy::acquire(1))
    .then({
      nondet before = Set(legacy::state).oneOf()
      legacy::version.expect(legacy::state.phase == before.phase and legacy::state.pos == before.pos and
        legacy::state.rep == before.rep and legacy::state.sst == before.sst and legacy::state.head == before.head and
        legacy::state.subst == before.subst and legacy::safe)
    }).then(legacy::start(2))
    .expect(not(legacy::canStart(0)) and legacy::didLegacyScoped and
      legacy::state.graph.holds == Set({ task: 0, child: 1, at: 0 }) and legacy::safe)
    .then(legacy::readyChild(1)).then(legacy::start(0)).expect(legacy::safe)

  // The exact mapping used by facts/initialGraph also covers every inline part of sim_deep's input plans.
  pure val inlinePartCanonicalWorkflowMappingTest = assert(sim12::PLANS.concat([nested, nestedRepair])
    .foldl(true, (ok, p) => ok and taskIds(p).filter(t => p.tasks.get(t).parent != -1).forall(t => {
      val parent = p.tasks.get(t).parent
      val issues = issueDefs(p, noComposition)
      val issue = sourceIssue(p, noComposition, t)
      issues.get(issue).view == parent and issues.get(issue).manager == p.tasks.get(parent).subAgent and
        original(p, noComposition, t) == (childIssue(noComposition, parent), t)
    })))
  run removedAuditFilterControlTest = filtered::slotStopped.then(filtered::version).then(filtered::finishSlotBase)
    .expect(filtered::state.writes.get(2) == 1 and filtered::state.head.get(2) == Set(21) and
      filtered::state.graph.dispositions == Map() and filtered::noLostWork)
  run missingDispositionRefusedTest = absent::slotStopped.then(absent::version)
    .expect(absent::state.present.contains(2) and absent::state.notices.contains((0, "version-refused")) and absent::safe)
  run wrongRepositoryDispositionRefusedTest = wrongRepo::slotWritten.then(wrongRepo::archive(2, true))
    .then(wrongRepo::stop(2)).then(wrongRepo::version)
    .expect(wrongRepo::state.present.contains(2) and wrongRepo::state.notices.contains((0, "version-refused")) and wrongRepo::safe)
  run emptyCancellationReasonRefusedTest = emptyReason::slotWritten.then(emptyReason::archive(2, true))
    .then(emptyReason::stop(2)).then(emptyReason::version)
    .expect(emptyReason::state.present.contains(2) and emptyReason::state.notices.contains((0, "version-refused")) and emptyReason::safe)
  run transferPreservesOriginalExecutionTest = transfer::slotStopped.then(transfer::readyChild(1)).then({
    nondet before = Set(transfer::state).oneOf()
    transfer::version.expect(transfer::state.head == before.head and transfer::state.writes == before.writes and
      transfer::state.sst == before.sst and transfer::state.rep == before.rep and transfer::state.subst == before.subst and
      transfer::state.graph.origins == before.graph.origins and transfer::state.graph.authors == before.graph.authors and
      transfer::state.graph.executors == before.graph.executors and transfer::state.graph.bindings.get(2) == 1 and
      transfer::state.graph.definition.tasks.keys().contains(2) and transfer::state.present.contains(2) and transfer::safe)
  }).then(transfer::restart(2)).then(transfer::start(2)).then(transfer::group(2, 2, true))
    .then(transfer::group(2, 3, false)).then(transfer::tell(2)).then(transfer::finish(2))
    .then(transfer::finishSlotBase).expect(transfer::state.mainSet == Set(21, 22) and transfer::safe)
  run interruptedCompositionActivatesNothingTest = cycle::compositionStarted.then({
    nondet before = Set(cycle::state).oneOf()
    cycle::interruptVersion.expect(cycle::state.with("versions", before.versions).with("left", before.left)
      .with("notices", before.notices).with("measured", before.measured) == before and cycle::safe)
  })
  run currentManagerCanChangeWaitingPartTest = authority::takeoverLive.then(authority::ack(1, 8))
    .then(authority::takeover(1, 8)).then(authority::version)
    .expect(authority::state.info.needs.get(2) == Set() and
      authority::state.graph.definition.tasks.get(0).subAgent == 7 and authority::state.graph.manager.get(1) == 8 and authority::safe)
  run lostSessionPreservesCommitAuthorTest = session::init.then(session::start(0)).then(session::group(0, 0, true))
    .then(session::loseSession(0))
    .expect(session::didSessionReplacement and session::state.graph.authors.get(1) == 1 and
      session::state.subst.get(0) != 1 and session::state.notices.contains((0, "session-lost")) and session::safe)
  run releaseAndCanonicalizationPreserveLiveWorkerTest = session::init.then(session::start(0))
    .then(session::acquire(0)).then({
      nondet before = Set(session::state).oneOf()
      session::canonicalize.expect(session::state.with("graph", before.graph).with("measured", before.measured) == before and
        session::state.graph.definition == before.graph.definition and session::didCanonicalize and session::safe)
    })
  pure val roleAndModelRefusalsTest = assert(and {
    declarations::declarationRefusals(serialClean, declarationInputs) == Set(),
    declarations::declarationRefusals(serialClean, declarationInputs.with("roleIds", Map(0 -> 999))).contains("role"),
    declarations::declarationRefusals(serialClean, declarationInputs.with("models", Set())).contains("model"),
    declarations::declarationRefusals(serialClean, declarationInputs.with("models", Set(0, 1))
      .with("roles", declarationInputs.roles.setBy(11, r => r.with("model", 1)))).contains("agent-model"),
    declarations::declarationRefusals(defaultPlan, noComposition.with("experiment", 1)) == Set(),
    declarations::declarationRefusals(ownerOnly, noComposition.with("experiment", 2)) == Set(),
    declarations::declarationRefusals(compositionPlan,
      compositionInputs.with("aliases", compositionInputs.aliases.put((1, 10), (1, 20)))).contains("canonical-binding")
  })
  run thirdExperimentOwnerOnlyTest = ownerOnlyRun::init.then(ownerOnlyRun::start(0))
    .then(ownerOnlyRun::group(0, 0, true)).then(ownerOnlyRun::finish(0)).then(ownerOnlyRun::close)
    .expect(ownerOnlyRun::didOwnerOnly and ownerOnlyRun::state.passes == Set() and ownerOnlyRun::safe)
  run actualMergeOpensProductionLookTest = production::init.then(production::start(0))
    .then(production::group(0, 0, true)).then(production::group(0, 1, false)).then(production::tell(0))
    .then(production::finish(0))
    .expect(production::state.graph.production == Set(0) and not(production::canClose) and production::safe)
    .then(production::production(0)).then(production::close).expect(production::safe)
  run unclaimedChildIsPlannedBeforeExecutionTest = unplanned::init
    .expect(not(unplanned::state.present.contains(1)) and unplanned::state.graph.unplanned == Set(1) and unplanned::safe)
    .then(unplanned::takeover(1, 8)).then(unplanned::version)
    .expect(unplanned::state.present == Set(0, 1) and unplanned::state.graph.unplanned == Set() and
      unplanned::state.writes.get(0) == 0 and unplanned::safe)
    .then(unplanned::start(0)).then(unplanned::start(1)).then(unplanned::group(1, 0, false))
    .then(unplanned::ci(1)).then(unplanned::last(1))
    .then(unplanned::subReport(0)).then(unplanned::finish(0)).then(unplanned::close).expect(unplanned::safe)
  run explicitOwnerPlanHasNoGuessedChildWaitTest = explicitScope::defaultWorker.then(explicitScope::fileChild(1))
    .then(explicitScope::pass(1, true)).then(explicitScope::settle(0))
    .expect(explicitScope::state.pos.get(0) == 2 and explicitScope::state.graph.ready == Set() and
      explicitScope::state.graph.holds == Set() and explicitScope::safe)
  run laterArchiveKeepsEarlierTagTest = retagged::init.then(retagged::start(0)).then(retagged::group(0, 0, true))
    .then(retagged::archive(0, true)).then(retagged::report(1, true)).then(retagged::archiveAs(0, 99, true))
    .then(retagged::stop(0)).then(retagged::version)
    .expect(retagged::state.graph.archives.contains({ repository: 0, tag: 0, head: Set(1), pushed: true }) and
      retagged::state.graph.archives.contains({ repository: 0, tag: 99, head: Set(1, 11), pushed: true }) and retagged::safe)
    .then(retagged::check(0, 0)).then(retagged::close).expect(retagged::noLostWork and retagged::safe)
  run archiveTagMissesRecordedHeadRefusedTest = missedHead::slotWritten.then(missedHead::archive(2, true))
    .then(missedHead::report(3, true)).then(missedHead::stop(2)).then(missedHead::version)
    .expect(missedHead::state.present.contains(2) and missedHead::state.head.get(2) == Set(21, 31) and
      missedHead::state.notices.contains((0, "version-refused")) and missedHead::safe)
  run joinedSubjectNeedsCurrentOwnerPassTest = ownerPass::changedInputOffered.then(ownerPass::takeHead(0))
    .expect(ownerPass::state.graph.revisions.get(0).contains(42) and ownerPass::safe)
    .then(ownerPass::subReport(0)).expect(ownerPass::safe)
  run qualifiedAttesterAndSourceScopedKeysTest = qualifiedAttester::compositionStarted.then(qualifiedAttester::start(1))
    .then(qualifiedAttester::group(1, 0, true)).then(qualifiedAttester::start(3))
    .then(qualifiedAttester::group(3, 3, false)).then(qualifiedAttester::tell(1))
    .then(qualifiedAttester::ci(1)).then(qualifiedAttester::last(1))
    .expect(qualifiedAttester::state.passes.exists(p => p.step == 3 and p.target == 1 and p.agent == 5) and
      qualifiedAttester::state.graph.authors.get(1) == 1 and qualifiedAttester::safe)
  run newAttesterOfDoneTaskRefusedTest = doneAttester::mergedIndependent.then(doneAttester::version)
    .expect(doneAttester::state.info.tasks == Set(0) and doneAttester::state.notices.contains((0, "version-refused")) and
      doneAttester::safe)
  import v44_cases(CASE = named("composition-composite-subset"), FAULT = "") as compositeClaim from "./v44_cases"
  run originalCompositeSubsetKeepsSourceWorkTest = compositeClaim::init.then(compositeClaim::claim(8, Set(0)))
    .then(compositeClaim::start(0)).then(compositeClaim::start(1)).then(compositeClaim::group(1, 0, true))
    .then(compositeClaim::group(1, 1, false)).then(compositeClaim::tell(1))
    .then(compositeClaim::ci(1)).then(compositeClaim::last(1)).then(compositeClaim::subReport(0))
    .then(compositeClaim::ci(0)).then(compositeClaim::last(0))
    .expect(compositeClaim::didSubsetClaim and compositeClaim::state.present == Set(0, 1, 2) and
      compositeClaim::state.graph.manager.get(1) == 7 and compositeClaim::state.graph.executors.get(0) == Set(8) and
      not(compositeClaim::canClose) and compositeClaim::safe)
  import v44_cases(CASE = named("composition-cancelled-view"), FAULT = "") as cancelledView from "./v44_cases"
  run cancellingChildViewKeepsAgreedVerificationTest = cancelledView::init.then(cancelledView::stop(0))
    .then(cancelledView::version).then(cancelledView::start(2)).then(cancelledView::group(2, 2, false))
    .then(cancelledView::finish(2))
    .expect(cancelledView::state.present == Set(2) and cancelledView::state.graph.checks == Set((1, 0)) and
      cancelledView::state.graph.checkPasses == Set() and not(cancelledView::canClose) and cancelledView::safe)
    .then(cancelledView::check(1, 0)).then(cancelledView::close).expect(cancelledView::safe)

  // R30, v-workflow-handover: management of child 1 moved from 7 to 8 at fence 0. Only the current holder's
  // acknowledgement, at the current fence, authorizes the next handover: 7's acknowledgement of 9 at fence 0 does
  // not, also once 7 holds the work again. 7's stop command and plan, written at fence 0, act on nothing after it.
  import v44_cases(CASE = named("composition-handover-chain"), FAULT = "") as chain from "./v44_cases"
  action chainPrefix = chain::chainHandedOver
    .expect(chain::state.graph.manager.get(1) == 8 and chain::state.graph.fence.get(1) == 1 and chain::safe)
  run earlierHolderAckDoesNotAuthorizeTest = chainPrefix.then({
    nondet before = Set(chain::state).oneOf()
    chain::takeoverAt(1, 9, 1, -1).expect(chain::state.with("graph", before.graph).with("measured", before.measured) ==
      before and chain::state.graph.manager.get(1) == 8 and chain::state.graph.answers.exists(a => a.to == 9 and
        a.holder == 8 and a.reason == "acknowledgement-required") and chain::safe)
  })
  run currentHolderAckAuthorizesNextHandoverTest = chainPrefix.then(chain::ack(1, 9)).then(chain::takeoverAt(1, 9, 1, -1))
    .expect(chain::state.graph.manager.get(1) == 9 and chain::state.graph.fence.get(1) == 2 and
      chain::phaseOf(1) == "run" and chain::safe)
  run returningHolderOldAckDoesNotAuthorizeTest = chainPrefix.then(chain::ack(1, 7)).then(chain::takeoverAt(1, 7, 1, -1))
    .expect(chain::state.graph.manager.get(1) == 7 and chain::state.graph.fence.get(1) == 2)
    .then(chain::takeoverAt(1, 9, 2, -1))
    .expect(chain::state.graph.manager.get(1) == 7 and chain::state.graph.answers.exists(a => a.to == 9 and
      a.holder == 7 and a.reason == "acknowledgement-required") and chain::safe)
  run staleCommandAndPlanActOnNothingTest = chainPrefix.then(chain::command("stop", 1, 7, 0))
    .expect(chain::phaseOf(1) == "run" and chain::state.graph.answers.exists(a => a.to == 7 and a.subject == 1 and
      a.holder == 8 and a.reason == "stale-management") and chain::versionRefusals.contains("version-stale") and
      chain::safe)
    .then(chain::version)
    .expect(chain::state.notices.contains((7, "version-refused")) and
      not(chain::state.graph.definition.tasks.get(1).merges) and chain::safe)
  run currentManagerCommandActsTest = chain::init.then(chain::start(0)).then(chain::start(1))
    .then(chain::command("stop", 1, 7, 0))
    .expect(chain::phaseOf(1) == "stopped" and chain::state.notices.contains((1, "stopped")) and chain::safe)

  // R30: each refusal answers the request it consumed. 9's takeovers at fences 1 and 2 are both stale at fence 0 and
  // get two answers with the same recipient, holder and reason (sim_deep's composition-handover-chain trace).
  run twoStaleTakeoversEachAnsweredTest = chain::init.then(chain::takeoverAt(1, 9, 1, -1))
    .then(chain::takeoverAt(1, 9, 2, -1))
    .expect(chain::state.graph.answers.filter(a => a.to == 9 and a.subject == 1 and a.holder == 7 and
      a.reason == "stale-management").size() == 2 and chain::viol == Set() and chain::handoverAndClaims)

  // R6, R30: the review with the key `owner` first runs after child 1's management moved to 8, so 8 does it, and the
  // binding stays for its later runs.
  import v44_cases(CASE = named("composition-owner-key"), FAULT = "") as ownerKey from "./v44_cases"
  run ownerKeyedStepRunsByCurrentOwnerTest = ownerKey::ownerKeyHandedOver.then(ownerKey::acquire(3))
    .expect(ownerKey::agent(3) == 8 and ownerKey::state.graph.ownerBound == Set(3) and ownerKey::safe)
    .then(ownerKey::pass(3, false)).then(ownerKey::settle(2)).then(ownerKey::ci(2)).then(ownerKey::last(2))
    .then(ownerKey::subReport(0)).then(ownerKey::finish(0)).then(ownerKey::close)
    .expect(ownerKey::state.closed.contains(0) and ownerKey::safe)

  // R6, R24, R26: the fresh session that replaced task 0's lost implementer wrote task 0, and it also holds the review
  // of task 1, whose change holds that commit. That review gets another fresh agent, and the issue closes.
  import v44_cases(CASE = named("session-resubstitute"), FAULT = "") as resub from "./v44_cases"
  run lostSessionReviewGetsIndependentAgentTest = resub::init.then(resub::start(0)).then(resub::acquire(0))
    .then(resub::loseSession(0))
    .expect(resub::agent(0) == resub::agent(3) and resub::agent(0) != 1 and resub::safe)
    .then(resub::acquire(0)).then(resub::pass(0, true)).then(resub::settle(0)).then(resub::group(0, 1, false))
    .then(resub::tell(0)).then(resub::ci(0)).then(resub::last(0)).then(resub::start(1))
    .then(resub::group(1, 2, true)).then(resub::acquire(3))
    .expect(resub::agent(3) != resub::agent(0) and resub::state.graph.authors.get(1) == resub::agent(0) and resub::safe)
    .then(resub::pass(3, false)).then(resub::settle(1)).then(resub::finish(1)).then(resub::close)
    .expect(resub::state.closed.contains(0) and resub::state.mainSet == Set(1, 21) and resub::safe)

  // R14, R29, R31: task 4 waits for child 1's readiness, which waits for part 2, which waits for task 4's merge.
  // Initial registration refuses that cycle, and so does the later version that adds part 2's need, atomically, with
  // the qualified endpoints of both waits.
  import v44_cases(CASE = named("composition-hold-cycle"), FAULT = "") as holdCycle from "./v44_cases"
  pure val holdCycleEnds: Set[Refusal] = Set({ reason: "cycle", from: (1, 20), to: (0, 40) },
    { reason: "cycle", from: (0, 40), to: (1, -1) })
  pure val holdCycleRegistrationRefusedTest = assert(and {
    not(needs::admits(named("composition-needs").with("composition", compositionInputs.with("legacy", holdCycleLegacy)))),
    needs::compositionRefusals(compositionPlan, compositionInputs.with("legacy", holdCycleLegacy),
      initialTasks(compositionPlan), holdCycleLegacy) == holdCycleEnds
  })
  run holdCycleVersionRefusedAtomicallyTest = holdCycle::compositionStarted.then({
    nondet before = Set(holdCycle::state).oneOf()
    holdCycle::version.expect(holdCycle::state.with("versions", before.versions).with("left", before.left)
      .with("notices", before.notices).with("graph", before.graph).with("measured", before.measured) == before and
      holdCycle::state.graph.refusals == holdCycleEnds and holdCycle::state.graph.holds == holdCycleLegacy and
      holdCycle::safe)
  })

  // R7, R25 and the Design: the tester and the reviewer fail task 0 together. The settle at their barrier counts one
  // return and one review round, since the reviewer asks for changes, and at counts of 1 tells the owner and prompts
  // the agents. The counts stop nothing.
  import v44_cases(CASE = named("returns-counted"), FAULT = "") as counted from "./v44_cases"
  run joinedReturnCountsOnceTest = counted::joinedReview.then(counted::settle(0))
    .expect(counted::state.returns.get(0) == 1 and counted::state.rounds.get(0) == 1 and
      counted::state.thresholds == Set((0, "hook", 1), (0, "review-cap", 1)) and counted::didJoinedReturn and
      counted::phaseOf(0) == "run" and counted::state.pos.get(0) == 1 and counted::safe)
    .then(counted::group(0, 1, true)).then(counted::acquire(2)).then(counted::acquire(3)).then(counted::pass(2, false))
    .then(counted::pass(3, false)).then(counted::settle(0)).then(counted::group(0, 4, false)).then(counted::finish(0))
    .then(counted::close)
    .expect(counted::state.closed.contains(0) and counted::state.returns.get(0) == 1 and counted::safe)

  // R7a, v-fix: checks 0 and 100 of task 0 fail at one head. The fix takes check 0, and check 100's failure, which
  // comes while the fix waits, goes to the same fix: one reservation for each check at that head.
  import v44_cases(CASE = named("ci-two-checks"), FAULT = "") as checks from "./v44_cases"
  action twoChecksFailed = checks::twoChecksFailing
    .expect(checks::state.fix.get(0).checks == Set(0, 100) and checks::state.fixedAt == Set(0, 100) and
      checks::state.ci.get(0) == "fail" and checks::state.ci.get(100) == "fail" and checks::safe)
  run twoChecksFixedByOneCommitTest = twoChecksFailed.then(checks::runFix(0)).then(checks::endFix(0, true))
    .then(checks::afterFix(0))
    .expect(checks::state.ci.get(0) == "none" and checks::state.ci.get(100) == "none" and
      checks::state.fixedAt == Set() and checks::state.returns.get(0) == 1 and checks::state.pos.get(0) == 1 and
      checks::safe)
    .then(checks::group(0, 1, false)).then(checks::ciResult(0, "pass")).then(checks::ciResult(100, "pass"))
    .then(checks::last(0)).then(checks::merge(0)).then(checks::group(1, 2, true)).then(checks::group(1, 3, false))
    .then(checks::finish(1)).then(checks::close)
    .expect(checks::state.closed.contains(0) and checks::safe)
  // The fix runs both checks again with no commit. Check 100 fails again at the same head: it has had its fix there,
  // so Legion tells the owner of check 100 alone.
  run noCommitRerunKeepsChecksApartTest = twoChecksFailed.then(checks::runFix(0)).then(checks::endFix(0, false))
    .expect(checks::state.ci.get(0) == "none" and checks::state.ci.get(100) == "none" and
      checks::state.fixedAt == Set(0, 100))
    .then(checks::afterFix(0)).then(checks::ciResult(0, "pass")).then(checks::ciResult(100, "fail"))
    .expect(not(checks::canStartFix(0)) and checks::safe)
    .then(checks::ciNotice(0))
    .expect(checks::state.ci.get(0) == "pass" and checks::state.ci.get(100) == "fail-noticed" and checks::safe)

  // R7, R7a: check 0 fails and Legion tells the owner; check 100 then fails and is not told yet. The owner returns
  // task 0 for the told failure. Check 100 still fails, so the task still has a failure to act on, and the return
  // lowers the measure all the same (`measureDecreases`).
  run ownerReturnBesideUntoldFailureTest = checks::init.then(checks::start(0)).then(checks::start(1))
    .then(checks::ciResult(0, "fail")).then(checks::ciNotice(0)).then(checks::ciResult(100, "fail"))
    .expect(checks::state.ci.get(0) == "fail-noticed" and checks::state.ci.get(100) == "fail" and checks::safe)
    .then(checks::returnByOwner(0))
    .expect(checks::state.ci.get(0) == "fail-returned" and checks::state.ci.get(100) == "fail" and
      checks::state.repairing.contains(0) and checks::state.returns.get(0) == 1 and checks::safe)

  // R7, R7a, v-fix: the fix at task 0's last step fails and names step 0's group. The task returns there, one counted
  // return, runs again and closes.
  import v44_cases(CASE = named("fix-failure"), FAULT = "") as fixFail from "./v44_cases"
  run failedFixReturnsToNamedStepTest = fixFail::fixFailed.then(fixFail::afterFix(0))
    .expect(fixFail::phaseOf(0) == "run" and fixFail::state.pos.get(0) == 0 and fixFail::state.returns.get(0) == 1 and
      not(fixFail::state.fix.get(0).failed) and fixFail::safe)
    .then(fixFail::group(0, 0, false)).then(fixFail::group(0, 1, true)).then(fixFail::acquire(2))
    .then(fixFail::acquire(3)).then(fixFail::pass(2, false)).then(fixFail::pass(3, false)).then(fixFail::settle(0))
    .then(fixFail::group(0, 4, false)).then(fixFail::finish(0)).then(fixFail::close)
    .expect(fixFail::state.closed.contains(0) and fixFail::safe)

  // R7, R7a: the fix fails and names no step, so no earlier step can take the work and the task stops with its owner
  // told, with or without new commits and whichever of the fix and the group ends first. Drained: CI fails at head 11,
  // the tester passes at 11, the fix fails after pushing 12 while the reviewer has not reported, and the reviewer then
  // passes at 11 (README.md, "Drained fix-failure Completion finding").
  action fixFailedDrained(push) = fixFail::init.then(fixFail::start(0)).then(fixFail::group(0, 0, false))
    .then(fixFail::group(0, 1, true)).then(fixFail::ciResult(0, "fail")).then(fixFail::startFix(0))
    .then(fixFail::runFix(0)).then(fixFail::report(2, false)).then(fixFail::failFix(0, push, -1))
    .then(fixFail::afterFix(0)).then(fixFail::report(3, false))
  val fixFailStopped = fixFail::phaseOf(0) == "stopped" and fixFail::state.notices.contains((0, "no-return")) and
    fixFail::state.pos.get(0) == 2 and fixFail::state.returns.get(0) == 0 and fixFail::safe
  run failedPushedFixDrainedStopsTest = fixFailedDrained(true).then(fixFail::ciResult(0, "pass"))
    .expect(fixFail::state.fix.get(0).st == "drain" and fixFail::canSettle(0) and fixFail::safe)
    .then(fixFail::settle(0)).expect(fixFailStopped)
  run failedPushedFixAfterGroupStopsTest = fixFail::init.then(fixFail::start(0)).then(fixFail::group(0, 0, false))
    .then(fixFail::group(0, 1, true)).then(fixFail::ciResult(0, "fail")).then(fixFail::startFix(0))
    .then(fixFail::runFix(0)).then(fixFail::report(2, false)).then(fixFail::report(3, false))
    .then(fixFail::failFix(0, true, -1)).then(fixFail::afterFix(0)).expect(fixFailStopped)
  run failedFixNoCommitDrainedStopsTest = fixFailedDrained(false).then(fixFail::settle(0)).expect(fixFailStopped)
  // R25, default-common-head: only a drained fix whose settle returns or stops the task skips the common head. This
  // checks the guard on a constructed state, not a reached one: the replay's last state with its drained fix made one
  // with no commit, no failure, no held step and no report taken, whose settle would go on to the next group, so the
  // reviewer's report at 11 against the task's head 11 and 12 holds it.
  run drainedFixGoingOnNeedsCommonHeadTest = fixFailedDrained(true).then(fixFail::ciResult(0, "pass")).expect({
    val s = fixFail::state
    val goingOn = s.fix.get(0).with("pushed", false).with("failed", false)
    s.fix.get(0).gotRep == false and s.fix.get(0).held < 0 and fixFail::settles(s, 0) and
      not(fixFail::settles(s.with("fix", s.fix.set(0, goingOn)), 0))
  })

  // Task 1's tester attests task 0, so a barrier other than task 0's own can return it; the attesters may each push
  // one cleanup commit.
  pure val DRAIN_RETURNS = named("fix-failure").with("bounds",
    named("fix-failure").bounds.with("cleanups", 1)).with("plan",
    defaultPlan.with("tasks", defaultPlan.tasks.put(1,
      td(Set()).with("attests", Set(0)).with("hasAttests", true)))
      .with("steps", defaultPlan.steps.put(5, sd(1, 0, Tester, 5))))
  import v44_cases(CASE = DRAIN_RETURNS, FAULT = "") as drain from "./v44_cases"

  // R7a: a fix that passed drains only where a report of its group failed (`afterFixOutcome`), and that failed report
  // exempts the drain's settle from the common head by itself (`acceptableSettlement`). So each settle below, of a
  // drained fix that pushed, took a report or holds a step, takes the first way: the task returns to the earliest step
  // that the reports and the fix name, and the steps after it run again at the task's head.
  run pushedFixWithLateFailureDrainsTest = drain::defaultFixRunning.then(drain::acquire(2))
    .then(drain::endFix(0, true)).then(drain::failReport(2, Set(0), -1)).then(drain::afterFix(0))
    .then(drain::report(3, false))
    .expect(drain::state.fix.get(0).st == "drain" and drain::state.fix.get(0).pushed and
      not(drain::state.fix.get(0).gotRep) and drain::state.fix.get(0).held == -1 and
      not(drain::state.fix.get(0).failed) and not(drain::state.rep.get(2).ok) and
      drain::state.rep.get(3).rd == Set(11) and drain::state.head.get(0) == Set(11, 12) and
      drain::canSettle(0) and drain::safe)
    .then(drain::settle(0))
    .expect(drain::state.pos.get(0) == 1 and drain::state.returns.get(0) == 1 and
      drain::state.base.get(0) == Set(11, 12) and drain::state.fix.get(0).st == "none" and drain::safe)
    .then(drain::group(0, 1, true)).then(drain::report(2, false)).then(drain::report(3, false))
    .then(drain::settle(0))
    .expect(drain::state.pos.get(0) == 3 and drain::state.rep.get(2).rd == Set(11, 12, 13) and
      drain::state.rep.get(3).rd == Set(11, 12, 13) and drain::safe)

  // Task 1's tester reads another base, so its barrier returns task 0 alone, to the implementer that the running fix
  // holds, and the fix takes the report.
  run reportTakingFixWithLateFailureDrainsTest = drain::defaultFixRunning.then(drain::start(1))
    .then(drain::acquire(5)).then(drain::failReport(5, Set(0), -1)).then(drain::settle(1))
    .expect(drain::state.fix.get(0).gotRep and drain::state.returns.get(0) == 0 and drain::safe)
    .then(drain::acquire(2)).then(drain::endFix(0, false)).then(drain::failReport(2, Set(0), -1))
    .then(drain::afterFix(0)).then(drain::report(3, true))
    .expect(drain::state.fix.get(0).st == "drain" and drain::state.fix.get(0).gotRep and
      not(drain::state.fix.get(0).pushed) and drain::state.fix.get(0).held == -1 and
      not(drain::state.fix.get(0).failed) and not(drain::state.rep.get(2).ok) and
      drain::state.rep.get(2).rd == Set(11) and drain::state.head.get(0) == Set(11, 31) and
      drain::canSettle(0) and drain::safe)
    .then(drain::settle(0))
    .expect(drain::state.pos.get(0) == 1 and drain::state.returns.get(0) == 1 and
      drain::state.base.get(0) == Set(11, 31) and drain::state.fix.get(0).st == "none" and drain::safe)
    .then(drain::group(0, 1, true)).then(drain::report(2, false)).then(drain::report(3, false))
    .then(drain::settle(0))
    .expect(drain::state.pos.get(0) == 3 and drain::state.rep.get(2).rd == Set(11, 12, 31) and
      drain::state.rep.get(3).rd == Set(11, 12, 31) and drain::safe)

  // Task 1's return comes after the fix ended, so the ended fix holds the step instead of taking the report.
  run heldStepFixWithLateFailureDrainsTest = drain::defaultFixRunning.then(drain::start(1))
    .then(drain::acquire(2)).then(drain::failReport(2, Set(0), -1)).then(drain::endFix(0, false))
    .then(drain::acquire(5)).then(drain::failReport(5, Set(0), -1)).then(drain::settle(1))
    .expect(drain::state.fix.get(0).held == 1 and drain::state.returns.get(0) == 0 and drain::safe)
    .then(drain::afterFix(0)).then(drain::report(3, true))
    .expect(drain::state.fix.get(0).st == "drain" and drain::state.fix.get(0).held == 1 and
      not(drain::state.fix.get(0).pushed) and not(drain::state.fix.get(0).gotRep) and
      not(drain::state.fix.get(0).failed) and not(drain::state.rep.get(2).ok) and
      drain::state.rep.get(2).rd == Set(11) and drain::state.head.get(0) == Set(11, 31) and
      drain::canSettle(0) and drain::safe)
    .then(drain::settle(0))
    .expect(drain::state.pos.get(0) == 1 and drain::state.returns.get(0) == 1 and
      drain::state.base.get(0) == Set(11, 31) and drain::state.fix.get(0).st == "none" and drain::safe)
    .then(drain::group(0, 1, true)).then(drain::report(2, false)).then(drain::report(3, false))
    .then(drain::settle(0))
    .expect(drain::state.pos.get(0) == 3 and drain::state.rep.get(2).rd == Set(11, 12, 31) and
      drain::state.rep.get(3).rd == Set(11, 12, 31) and drain::safe)

  // R7, R7a: the fix fails with no commit and names no step, and the reviewer's cleanup moves the head past the
  // tester's pass. Only the failed fix exempts this drain's settle from the common head, and the settle stops the task
  // with its owner told.
  run failedFixAloneExemptsStaleDrainTest = drain::defaultFixRunning.then(drain::report(2, false))
    .then(drain::failFix(0, false, -1)).then(drain::afterFix(0)).then(drain::report(3, true))
    .expect(drain::state.fix.get(0).st == "drain" and drain::state.fix.get(0).failed and
      not(drain::state.fix.get(0).pushed) and not(drain::state.fix.get(0).gotRep) and
      drain::state.fix.get(0).held == -1 and drain::state.probe.get(0) == Set() and
      drain::state.rep.get(2).ok and drain::state.rep.get(3).ok and
      drain::state.rep.get(2).rd == Set(11) and drain::state.head.get(0) == Set(11, 31) and
      drain::canSettle(0) and drain::safe)
    .then(drain::settle(0))
    .expect(drain::phaseOf(0) == "stopped" and drain::state.notices.contains((0, "no-return")) and
      drain::state.returns.get(0) == 0 and drain::state.fix.get(0).st == "none" and drain::safe)

  // R13, R22, R23 and the Design: after task 0 merged, the agreed check fails and the production look ends with no
  // observation. Legion tells the owner at once and again at its periodic turn. Once the merger ended, the next change
  // runs the owner's task 1 through the ordinary scheduler, with no return of task 0, and the issue closes when the
  // checks pass.
  import v44_cases(CASE = named("evidence-lifecycle"), FAULT = "") as evidence from "./v44_cases"
  run failedCheckAfterMergeRunsNextChangeTest = evidence::mergedIndependent
    .expect(evidence::state.graph.production == Set(0) and not(evidence::canClose) and evidence::safe)
    .then(evidence::checkResult(0, 0, "fail"))
    .expect(evidence::waitingDefects.exists(d => d.kind == "check" and d.check == (0, 0)) and
      evidence::state.notices.contains((0, "check-failed")) and evidence::safe)
    .then(evidence::productionResult(0, "none"))
    .expect(evidence::state.notices.contains((0, "checks-pending")) and not(evidence::canClose) and evidence::safe)
    .then(evidence::remind)
    .expect(evidence::state.notices.contains((0, "reminder")) and not(evidence::canNextChange) and evidence::safe)
    .then(evidence::endMerger(0)).then(evidence::nextChange)
    .expect(evidence::state.present == Set(0, 1) and evidence::state.generation.get(0) == 1 and evidence::didNextChange and
      evidence::state.thresholds.contains((0, "next-change", 1)) and evidence::phaseOf(0) == "done" and
      evidence::state.merges.get(0) == 1 and evidence::waitingDefects == Set() and evidence::safe)
    .then(evidence::start(1)).then(evidence::group(1, 2, true)).then(evidence::group(1, 3, false))
    .then(evidence::tell(1)).then(evidence::finish(1))
    .expect(evidence::state.graph.production == Set(0, 1) and not(evidence::canClose) and evidence::safe)
    .then(evidence::check(0, 0)).then(evidence::production(0)).then(evidence::production(1)).then(evidence::close)
    .expect(evidence::state.closed.contains(0) and evidence::state.mainSet == Set(1, 21) and evidence::state.merges.get(0) == 1 and
      evidence::safe)
  run nextChangeEndsWhenItsCauseIsGoneTest = evidence::mergedIndependent.then(evidence::checkResult(0, 0, "fail"))
    .then(evidence::endMerger(0)).then(evidence::nextChange).then(evidence::check(0, 0))
    .expect(evidence::canEndNextChange and evidence::safe)
    .then(evidence::endNextChange)
    .expect(evidence::state.present == Set(0) and evidence::state.defects.forall(d => d.state == "gone") and
      evidence::state.notices.contains((0, "next-change-ended")) and evidence::safe)
    .then(evidence::production(0)).then(evidence::close)
    .expect(evidence::state.closed.contains(0) and evidence::state.mainSet == Set(1) and evidence::safe)
  run invalidatedPassHoldsCloseTest = evidence::mergedIndependent.then(evidence::check(0, 0))
    .then(evidence::production(0)).then(evidence::checkResult(0, 0, "pending"))
    .expect(evidence::state.graph.checkPasses == Set() and not(evidence::canClose) and
      evidence::waitingDefects == Set() and evidence::safe)
    .then(evidence::check(0, 0)).then(evidence::close).expect(evidence::state.closed.contains(0) and evidence::safe)
  run failedProductionLookStartsNextChangeTest = evidence::mergedIndependent.then(evidence::check(0, 0))
    .then(evidence::productionResult(0, "fail"))
    .expect(evidence::waitingDefects.exists(d => d.kind == "production" and d.task == 0) and
      evidence::state.notices.contains((0, "production-failed")) and not(evidence::canClose) and evidence::safe)
  run failedResultAfterCloseTellsControllerTest = evidence::mergedIndependent.then(evidence::check(0, 0))
    .then(evidence::production(0)).then(evidence::close).then(evidence::checkResult(0, 0, "fail"))
    .expect(evidence::state.closed.contains(0) and evidence::state.notices.contains((-1, "failed-after-close")) and
      evidence::waitingDefects == Set() and evidence::safe)

  // A look that ended with no observation needs a later actual check result, not a second look verdict.
  run endedProductionLookRefusesPassWithoutLaterResultTest = evidence::mergedIndependent
    .then(evidence::productionResult(0, "none")).then(evidence::production(0).fail())
  run endedProductionLookRefusesFailWithoutLaterResultTest = evidence::mergedIndependent
    .then(evidence::productionResult(0, "none")).then(evidence::productionResult(0, "fail").fail())
  run endedProductionLookRefusesSecondNoneTest = evidence::mergedIndependent
    .then(evidence::productionResult(0, "none")).then(evidence::productionResult(0, "none").fail())
  run laterCheckResultReopensProductionLookTest = evidence::mergedIndependent
    .then(evidence::productionResult(0, "none"))
    .expect(evidence::state.graph.productionEnded == Set(0) and evidence::safe)
    .then(evidence::check(0, 0))
    .expect(evidence::state.graph.productionEnded == Set() and evidence::state.graph.production == Set(0) and
      evidence::state.merges.get(1) == 0 and evidence::state.graph.productionPasses == Set() and
      evidence::state.graph.observationsLeft == 1 and not(evidence::canClose) and evidence::safe)
    .then(evidence::production(0)).then(evidence::close)
    .expect(evidence::state.closed.contains(0) and evidence::state.mainSet == Set(1) and evidence::safe)
  // Both no-observation results spend the existing budget. The last credit must still permit the already-passed
  // check's later pass, even at observationsLeft == 0. Reopening alone never passes production.
  run repeatedPassReopensAfterLastObservationTest = evidence::mergedIndependent.then(evidence::check(0, 0))
    .then(evidence::productionResult(0, "none")).then(evidence::check(0, 0))
    .expect(evidence::state.graph.productionEnded == Set() and evidence::state.graph.observationsLeft == 1 and
      evidence::state.graph.productionPasses == Set() and not(evidence::canClose) and evidence::safe)
    .then(evidence::productionResult(0, "none"))
    .expect(evidence::state.graph.productionEnded == Set(0) and evidence::state.graph.observationsLeft == 0 and
      evidence::state.graph.checkPasses == Set((0, 0)) and evidence::safe)
    .then(evidence::check(0, 0))
    .expect(evidence::state.graph.productionEnded == Set() and evidence::state.graph.observationsLeft == 0 and
      evidence::state.graph.productionPasses == Set() and not(evidence::canClose) and evidence::safe)
    .then(evidence::production(0)).then(evidence::close).expect(evidence::state.closed.contains(0) and evidence::safe)
  run repeatedPassWithoutEndedLookRefusedTest = evidence::mergedIndependent.then(evidence::check(0, 0))
    .then(evidence::productionResult(0, "none")).then(evidence::check(0, 0)).then(evidence::check(0, 0).fail())
  run failedCheckResultReopensProductionLookTest = evidence::mergedIndependent
    .then(evidence::productionResult(0, "none")).then(evidence::checkResult(0, 0, "fail"))
    .expect(evidence::state.graph.productionEnded == Set() and evidence::state.graph.productionPasses == Set() and
      evidence::state.graph.observationsLeft == 0 and
      evidence::waitingDefects.exists(d => d.kind == "check" and d.check == (0, 0)) and evidence::safe)
    .then(evidence::production(0)).then(evidence::check(0, 0)).then(evidence::close)
    .expect(evidence::state.closed.contains(0) and evidence::safe)
  run repeatedFailedCheckReopensEndedLookTest = evidence::mergedIndependent.then(evidence::checkResult(0, 0, "fail"))
    .then(evidence::productionResult(0, "none")).then(evidence::checkResult(0, 0, "fail"))
    .expect(evidence::state.graph.productionEnded == Set() and evidence::state.graph.productionPasses == Set() and
      evidence::state.graph.observationsLeft == 0 and evidence::waitingDefects.size() == 1 and evidence::safe)
    .then(evidence::production(0)).then(evidence::check(0, 0)).then(evidence::close)
    .expect(evidence::state.closed.contains(0) and evidence::safe)
  run pendingEvidenceDoesNotReopenProductionLookTest = evidence::mergedIndependent.then(evidence::check(0, 0))
    .then(evidence::productionResult(0, "none")).then(evidence::checkResult(0, 0, "pending"))
    .expect(evidence::state.graph.productionEnded == Set(0) and evidence::state.graph.checkPasses == Set() and
      evidence::state.graph.productionPasses == Set() and evidence::state.graph.observationsLeft == 0 and evidence::safe)
    .then(evidence::check(0, 0)).then(evidence::production(0)).then(evidence::close)
    .expect(evidence::state.closed.contains(0) and evidence::safe)
  run checkBeforeMergeCreatesNoProductionLookTest = evidence::init.then(evidence::check(0, 0))
    .expect(evidence::state.graph.production == Set() and evidence::state.graph.productionEnded == Set() and
      evidence::state.graph.productionPasses == Set() and evidence::safe)
  run unmergedSubjectGetsNoReopenedLookTest = evidence::mergedIndependent.then(evidence::productionResult(0, "none"))
    .then(evidence::check(0, 0)).then(evidence::production(1).fail())
  pure val UNRELATED_EVIDENCE = named("evidence-lifecycle").with("composition",
    evidenceInputs.with("issues", evidenceInputs.issues.put(1, issueDef(-1, 0).with("checks", Set(0)))))
  import v44_cases(CASE = UNRELATED_EVIDENCE, FAULT = "") as unrelatedEvidence from "./v44_cases"
  run unrelatedCheckCannotReopenProductionLookTest = unrelatedEvidence::mergedIndependent
    .then(unrelatedEvidence::productionResult(0, "none"))
    .expect(unrelatedEvidence::state.graph.checks.contains((1, 0)) and
      unrelatedEvidence::state.graph.productionEnded == Set(0) and unrelatedEvidence::safe)
    .then(unrelatedEvidence::check(1, 0))
    .expect(unrelatedEvidence::state.graph.checkPasses == Set((1, 0)) and
      unrelatedEvidence::state.graph.productionEnded == Set(0) and unrelatedEvidence::state.graph.production == Set(0) and
      unrelatedEvidence::state.graph.productionPasses == Set() and
      unrelatedEvidence::state.graph.observationsLeft == 1 and unrelatedEvidence::safe)
    .then(unrelatedEvidence::production(0).fail())
  run closedProductionLookRefusesSecondVerdictTest = evidence::mergedIndependent.then(evidence::check(0, 0))
    .then(evidence::production(0)).then(evidence::close).then(evidence::productionResult(0, "fail").fail())
  // A failed look still clears its next-change cause when it passes again, before the next task starts.
  run recoveredProductionLookEndsNextChangeTest = evidence::mergedIndependent.then(evidence::check(0, 0))
    .then(evidence::productionResult(0, "fail")).then(evidence::endMerger(0)).then(evidence::nextChange)
    .then(evidence::production(0))
    .expect(evidence::canEndNextChange and evidence::state.graph.productionFails == Set() and evidence::safe)
    .then(evidence::endNextChange).then(evidence::close)
    .expect(evidence::state.closed.contains(0) and evidence::state.present == Set(0) and evidence::state.merges.get(1) == 0 and
      evidence::state.defects.forall(d => d.state == "gone") and evidence::safe)
}
