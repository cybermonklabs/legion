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

  // R22: a person's request for new work on the closed, merged issue starts one next change of that issue, not a new
  // run of the whole tree.
  import v44_cases(CASE = named("new-work-request"), FAULT = "") as request from "./v44_cases"
  run newWorkRequestRunsOneNextChangeTest = request::mergedIndependent
    .expect(request::state.graph.personMayClose.get(0) == 0 and request::safe).then(request::close)
    .then(request::requestNewWork("person"))
    .expect(not(request::state.closed.contains(0)) and request::waitingDefects.exists(d => d.kind == "request" and
      d.by == "person") and request::state.graph.personMayClose.get(0) == 1 and
      request::state.notices.contains((0, "new-work")) and request::safe)
    .then(request::endMerger(0)).then(request::nextChange)
    .expect(request::state.present == Set(0, 1) and request::phaseOf(0) == "done" and request::safe)
    .then(request::start(1)).then(request::group(1, 2, true)).then(request::group(1, 3, false))
    .then(request::tell(1)).then(request::finish(1)).then(request::close)
    .expect(request::state.closed.contains(0) and request::state.merges.get(0) == 1 and request::state.merges.get(1) == 1 and
      request::state.graph.personMayClose.get(0) == 0 and request::safe)

  // R13, R23 and the Design: the merger returns task 0 with the role's waiting defect, which the rework takes, so no
  // next change takes it too; the retro starts once. A retro finding is a defect of the open issue, and after the
  // close it goes to the controller.
  import v44_cases(CASE = named("defect-returned"), FAULT = "") as defect from "./v44_cases"
  run mergerReturnCarriesDefectTest = defect::mergingWithDefect
    .expect(defect::waitingDefects.size() == 1 and not(defect::canClose) and defect::safe)
    .then(defect::refuseMerge(0))
    .expect(defect::state.defects.exists(d => d.state == "returned" and d.at == 0) and defect::waitingDefects == Set() and
      defect::phaseOf(0) == "run" and defect::state.pos.get(0) == 0 and defect::state.returns.get(0) == 1 and
      defect::safe)
    .then(defect::group(0, 0, true)).then(defect::group(0, 1, false)).then(defect::tell(0)).then(defect::finish(0))
    .then(defect::close)
    .expect(defect::state.closed.contains(0) and defect::state.retros.get(0) == 1 and defect::state.generation.get(0) == 0 and defect::safe)
  run retroFindingOfOpenIssueStartsNextChangeTest = defect::mergedIndependent.then(defect::endRetro(0, true))
    .expect(defect::waitingDefects.exists(d => d.kind == "role" and d.task == 0) and not(defect::canClose) and
      defect::state.retroRunning == Set() and defect::safe)
    .then(defect::endMerger(0)).then(defect::nextChange)
    .expect(defect::state.present == Set(0, 1) and defect::phaseOf(0) == "done" and defect::safe)
  run retroFindingsAfterCloseTellControllerTest = defect::mergedIndependent.then(defect::close)
    .then(defect::endRetro(0, true))
    .expect(defect::state.closed.contains(0) and defect::state.notices.contains((-1, "retro-findings")) and
      defect::waitingDefects == Set() and defect::state.retroRunning == Set() and defect::safe)

  // R13 and the Design: the retro is the last implementer's, in its actual current session: the fresh one that
  // replaced the lost session. It runs beside the merge, which does not wait for it.
  run retroByLastImplementersCurrentAgentTest = session::lostSessionLast
    .expect(session::state.retroAgent.get(0) == session::agent(0) and session::agent(0) != 1 and
      session::state.retroRunning == Set(0) and session::phaseOf(0) == "merging" and session::safe)
    .then(session::ci(0)).then(session::merge(0))
    .expect(session::phaseOf(0) == "done" and session::state.retroRunning == Set(0) and session::safe)
    .then(session::endRetro(0, false)).then(session::close)
    .expect(session::state.closed.contains(0) and session::safe)

  // R30, v-partial-work-claim: neither the parent's start nor a subset claim stands in for child 1's pending source
  // approval, or for actor 8's missing execution access to child 2's work.
  import v44_cases(CASE = named("composition-approval"), FAULT = "") as approval from "./v44_cases"
  run pendingApprovalAndDeniedAccessHoldTest = approval::init.then(approval::start(0)).then(approval::start(2))
    .expect(not(approval::canStart(1)) and approval::canStart(3) and approval::safe)
    .then(approval::claim(8, Set(3)))
    .expect(approval::state.graph.executors.get(3) == Set() and approval::state.graph.answers.exists(a => a.to == 8 and
      a.reason == "access-denied") and approval::safe)
    .then(approval::approveSource(1)).then(approval::start(1)).then(approval::start(3))
    .expect(approval::state.graph.executors.get(3) == Set(7) and approval::safe)
    .then(approval::report(0, false)).then(approval::settle(1)).then(approval::ci(1)).then(approval::last(1))
    .then(approval::subReport(0)).then(approval::finish(0)).then(approval::report(1, false))
    .then(approval::settle(3)).then(approval::ci(3)).then(approval::last(3)).then(approval::subReport(2))
    .then(approval::finish(2)).then(approval::close)
    .expect(approval::state.closed.contains(0) and approval::safe)

  // R29, R30: the owner takes over workflow 2 and includes it, with its original work kept. Moving 2 under issue 4,
  // which 2 contains, and under a parent that the composition does not hold are refused with holder and reason.
  import v44_cases(CASE = named("composition-reparent"), FAULT = "") as reparent from "./v44_cases"
  run supportedReparentIncludesWorkflowTest = reparent::init.then(reparent::start(0)).then(reparent::ack(2, 0))
    .then(reparent::takeoverAt(2, 0, 0, 0))
    .expect(reparent::state.graph.manager.get(2) == 0 and reparent::state.graph.containment.get(2) == 0 and
      reparent::state.graph.holds == Set({ task: 0, child: 2, at: 1 }) and reparent::safe)
    .then(reparent::ack(2, 0)).then({
      nondet before = Set(reparent::state).oneOf()
      reparent::takeoverAt(2, 0, 1, 4).expect(reparent::state.with("graph", before.graph)
        .with("measured", before.measured) == before and reparent::state.graph.containment.get(2) == 0 and
        reparent::state.graph.answers.exists(a => a.to == 0 and a.subject == 2 and a.reason == "containment-cycle") and
        reparent::safe)
    })
  run unsupportedParentRefusedTest = reparent::init.then(reparent::ack(3, 0)).then({
    nondet before = Set(reparent::state).oneOf()
    reparent::takeoverAt(3, 0, 0, 7).expect(reparent::state.with("graph", before.graph)
      .with("measured", before.measured) == before and reparent::state.graph.containment.get(3) == -1 and
      reparent::state.graph.manager.get(3) == 9 and reparent::state.graph.answers.exists(a => a.to == 0 and
        a.subject == 3 and a.holder == 9 and a.reason == "parent-unsupported") and reparent::safe)
  })

  // Design: a parked child releases its hold on the default task, not its agreed check, which still holds the close.
  import v44_cases(CASE = named("composition-park"), FAULT = "") as park from "./v44_cases"
  run parkedChildReleasesHoldKeepsCheckTest = park::defaultWorker.then(park::fileChild(1))
    .expect(park::state.graph.holds == Set({ task: 0, child: 1, at: 2 }) and park::safe)
    .then(park::parkChild(1))
    .expect(park::state.graph.holds == Set() and park::state.graph.checks.contains((1, 0)) and park::safe)
    .then(park::pass(1, true)).then(park::settle(0)).then(park::acquire(2)).then(park::acquire(3))
    .then(park::pass(2, false)).then(park::pass(3, false)).then(park::settle(0)).then(park::group(0, 4, false))
    .then(park::finish(0))
    .expect(not(park::canClose) and park::safe)
    .then(park::check(1, 0)).then(park::close).expect(park::state.closed.contains(0) and park::safe)

  // Design: child 1's readiness is invalidated. Task 0, which waits for it, waits again; task 1 goes on.
  import v44_cases(CASE = named("composition-invalidate"), FAULT = "") as invalidate from "./v44_cases"
  run invalidatedChildHoldsOnlyItsConsumerTest = invalidate::init.then(invalidate::readyChild(1))
    .then(invalidate::start(0)).then(invalidate::start(1)).then(invalidate::report(0, false))
    .then(invalidate::invalidateChild(1))
    .expect(invalidate::state.graph.holds == Set({ task: 0, child: 1, at: 0 }) and not(invalidate::canSettle(0)) and
      invalidate::safe)
    .then(invalidate::report(1, false))
    .expect(invalidate::canSettle(1) and invalidate::safe)
    .then(invalidate::settle(1)).then(invalidate::readyChild(1)).then(invalidate::settle(0))
    .then(invalidate::finish(0)).then(invalidate::finish(1)).then(invalidate::close)
    .expect(invalidate::state.closed.contains(0) and invalidate::safe)

  // R10, R31: explicit dependencies may replace a legacy wait by the whole child or one executable part.
  import v44_cases(CASE = named("composition-legacy-replace"), FAULT = "") as replace from "./v44_cases"
  pure val UNDECLARED_RELEASE = named("composition-legacy-replace").with("proposals",
    [proposal(0, replaceBase).with("refs", compositionRefs.union(Set({ from: 3, issue: 1, block: 999 })))
      .with("releases", Set(replacedWait))])
  import v44_cases(CASE = UNDECLARED_RELEASE, FAULT = "") as undeclared from "./v44_cases"
  run explicitSelectionReplacesLegacyWaitTest = replace::compositionStarted
    .expect(replace::versionRefusals == Set() and replace::state.graph.holds == Set(replacedWait) and replace::safe)
    .then(replace::version)
    .expect(replace::state.graph.holds == Set() and replace::state.info.needs.get(3) == Set(0, 1) and replace::safe)
  run missingLegacyReplacementRefusedTest = undeclared::compositionStarted
    .expect(undeclared::versionRefusals.contains("missing") and undeclared::safe)
    .then(undeclared::version)
    .expect(undeclared::state.graph.holds == Set(replacedWait) and
      undeclared::state.graph.acceptedRefs == compositionRefs and
      undeclared::state.notices.contains((0, "version-refused")) and undeclared::safe)

  // The Design: the owner adds task 2 for task 0's waiting defect and withdraws the defect. Task 2 runs, and the
  // issue closes with no next change.
  import v44_cases(CASE = named("defect-withdrawn"), FAULT = "") as withdraw from "./v44_cases"
  run selectedTaskTakesWaitingDefectTest = withdraw::init.then(withdraw::start(0)).then(withdraw::report(0, false))
    .then(withdraw::settle(0)).then(withdraw::ci(0)).then(withdraw::last(0)).then(withdraw::reportDefect(0))
    .then(withdraw::version)
    .expect(withdraw::state.present == Set(0, 1, 2) and withdraw::state.defects.exists(d => d.id == 0 and
      d.state == "taken" and d.at == 2) and withdraw::waitingDefects == Set() and withdraw::safe)
    .then(withdraw::merge(0)).then(withdraw::start(1)).then(withdraw::report(1, false)).then(withdraw::settle(1))
    .then(withdraw::finish(1)).then(withdraw::start(2)).then(withdraw::report(2, false)).then(withdraw::settle(2))
    .then(withdraw::finish(2)).then(withdraw::close)
    .expect(withdraw::state.closed.contains(0) and withdraw::state.generation.get(0) == 0 and withdraw::safe)

  import v44_cases(CASE = named("session-zero-review"), FAULT = "") as zeroReview from "./v44_cases"
  run stepZeroReviewAfterLostAuthorTest = zeroReview::zeroReviewPrefix.then(zeroReview::acquire(0))
    .expect(zeroReview::agent(0) != zeroReview::agent(3) and
      zeroReview::state.graph.authors.get(31) == zeroReview::agent(3) and
      zeroReview::state.graph.lossesLeft == 0 and zeroReview::state.notices.contains((0, "session-lost")) and zeroReview::safe)
    .then(zeroReview::pass(0, false)).then(zeroReview::settle(1)).then(zeroReview::finish(1)).then(zeroReview::close)
    .expect(zeroReview::state.closed.contains(0) and zeroReview::state.mainSet == Set(21, 31) and
      zeroReview::state.passes.exists(p => p.step == 0 and p.target == 1 and p.agent !=
        zeroReview::state.graph.authors.get(31)) and zeroReview::safe)

  import v44_cases(CASE = named("deferred-review"), FAULT = "") as deferred from "./v44_cases"
  run externalJoinedReviewDeferredToFixCountsTest = deferred::deferredReviewPrefix
    .expect(deferred::state.returns.get(0) == 0 and deferred::state.rounds.get(0) == 0 and
      deferred::state.fix.get(0).reviews.exists(r => r.step == 3 and r.target == 0 and r.rd == Set(1)) and deferred::safe)
    .then(deferred::endFix(0, false)).then(deferred::afterFix(0))
    .expect(deferred::state.returns.get(0) == 1 and deferred::state.rounds.get(0) == 1 and
      deferred::state.thresholds.contains((0, "review-cap", 1)) and deferred::safe)
    .then(deferred::rejoin(1))
    .then(deferred::acquire(2)).then(deferred::acquire(3))
    .then(deferred::pass(2, false)).then(deferred::pass(3, false)).then(deferred::settle(1))
    .then(deferred::tell(0)).then(deferred::ci(0)).then(deferred::last(0))
    .then(deferred::finish(1)).then(deferred::close)
    .expect(deferred::state.closed.contains(0) and deferred::state.returns.get(0) == 1 and deferred::state.rounds.get(0) == 1 and
      deferred::state.mainSet == Set(1) and deferred::safe)

  import v44_cases(CASE = named("selected-reparent"), FAULT = "") as selectedReparent from "./v44_cases"
  run selectedWorkflowReparentKeepsContinuingWorkerTest = selectedReparent::takeoverLive
    .then(selectedReparent::ack(1, 8)).then({
      nondet before = Set(selectedReparent::state).oneOf()
      selectedReparent::takeoverAt(1, 8, 0, 2).expect(
        selectedReparent::state.with("graph", before.graph).with("measured", before.measured) == before and
        selectedReparent::state.graph.containment.get(1) == 2 and
        selectedReparent::state.graph.definition == before.graph.definition and
        selectedReparent::state.graph.origins == before.graph.origins and
        selectedReparent::state.graph.authors == before.graph.authors and
        selectedReparent::state.graph.executors == before.graph.executors and selectedReparent::safe)
    }).then(selectedReparent::pass(1, false)).then(selectedReparent::settle(1))
    .expect(selectedReparent::state.passes.exists(p => p.step == 1 and p.agent == 2 and p.target == 1) and
      selectedReparent::state.graph.manager.get(1) == 8 and selectedReparent::safe)
    .then(selectedReparent::ack(2, 8)).then(selectedReparent::takeoverAt(2, 8, 0, 1))
    .expect(selectedReparent::state.graph.containment.get(2) == 0 and
      selectedReparent::state.graph.answers.exists(a => a.subject == 2 and a.reason == "containment-cycle") and
      selectedReparent::safe)

  import v44_cases(CASE = named("legacy-part-replace"), FAULT = "") as partReplace from "./v44_cases"
  run explicitPartReplacesLegacyWaitTest = partReplace::compositionStarted.then(partReplace::version)
    .expect(partReplace::state.graph.holds == Set() and partReplace::state.info.needs.get(3) == Set(1) and partReplace::safe)
    .then(partReplace::start(1)).then(partReplace::group(1, 0, true)).then(partReplace::group(1, 1, false))
    .then(partReplace::tell(1)).then(partReplace::start(3)).then(partReplace::group(3, 3, false))
    .expect(partReplace::phaseOf(2) == "wait" and partReplace::phaseOf(0) == "run" and
      partReplace::state.graph.revisions.get(3) == Set(1) and partReplace::safe)

  pure val EMPTY_RELEASE = named("legacy-part-replace").with("proposals",
    [proposal(0, replaceBase).with("refs", compositionRefs.filter(r => r.from != 3)).with("releases", Set(replacedWait))])
  import v44_cases(CASE = EMPTY_RELEASE, FAULT = "") as emptyRelease from "./v44_cases"
  run explicitEmptyDependenciesReplaceLegacyWaitTest = emptyRelease::compositionStarted.then(emptyRelease::version)
    .then(emptyRelease::start(3))
    .expect(emptyRelease::state.graph.holds == Set() and emptyRelease::state.info.needs.get(3) == Set() and
      emptyRelease::phaseOf(1) == "wait" and emptyRelease::safe)

  import v44_cases(CASE = named("issue-continuation"), FAULT = "") as childChange from "./v44_cases"
  run childCheckContinuesCanonicalIssueBesideParentTest = childChange::childMergedWithParentWorker
    .then(childChange::checkResult(1, 0, "fail")).then(childChange::endMerger(0)).then(childChange::continueIssue(1))
    .expect(childChange::state.generation.get(1) == 1 and childChange::state.generation.get(0) == 0 and
      childChange::state.graph.origins.get(4) == (1, 4) and childChange::state.graph.issueOf.get(4) == 1 and
      childChange::state.defects.exists(d => d.issue == 1 and d.state == "next" and d.at == 0) and
      not(childChange::canContinue(0)) and not(childChange::canStart(3)) and childChange::safe)
    .then(childChange::pass(2, false)).then(childChange::settle(2)).then(childChange::finish(2))
    .expect(childChange::phaseOf(4) == "wait" and childChange::state.merges.get(2) == 1 and childChange::safe)
    .then(childChange::start(4)).then(childChange::group(4, 4, true)).then(childChange::group(4, 5, false))
    .then(childChange::tell(4)).then(childChange::finish(4)).then(childChange::start(3))
    .expect(childChange::state.graph.revisions.get(3) == Set(1, 41) and childChange::state.head.get(3) == Set() and
      childChange::state.merges.get(0) == 1 and childChange::state.graph.authors.get(1) == 1 and childChange::safe)
    .then(childChange::group(3, 3, false)).then(childChange::finish(3)).then(childChange::check(1, 0))
    .then(childChange::closeIssue(1)).then(childChange::close)
    .expect(childChange::state.closed.contains(0) and childChange::state.closed.contains(1) and childChange::safe)
  run closedChildFailureNotifiesWithoutReopenTest = childChange::childMergedWithParentWorker
    .then(childChange::check(1, 0)).then(childChange::closeIssue(1)).then(childChange::checkResult(1, 0, "fail"))
    .expect(childChange::state.closed.contains(1) and not(childChange::state.closed.contains(0)) and
      childChange::waitingDefects == Set() and childChange::state.notices.contains((-1, "failed-after-close")) and
      childChange::safe)
    .then(childChange::pass(2, false)).then(childChange::settle(2)).then(childChange::finish(2))
    .expect(childChange::state.closed.contains(1) and childChange::safe)

  import v44_cases(CASE = named("request-cancel"), FAULT = "") as cancelledRequest from "./v44_cases"
  run cancelledPersonRequestRequeuesSameObligationTest = cancelledRequest::cancelledPersonContinuation
    .expect(cancelledRequest::state.versions[0].plan == restrict(nextChangePlan, Set(0)) and
      cancelledRequest::state.graph.dispositions.get(1) == cancelled(Set(), 1) and
      cancelledRequest::state.generation.get(0) == 1 and cancelledRequest::state.present == Set(0) and
      cancelledRequest::waitingDefects.exists(d => d.id == 0 and d.by == "person") and
      not(cancelledRequest::canClose) and cancelledRequest::safe)
    .then(cancelledRequest::nextChange)
    .expect(cancelledRequest::state.generation.get(0) == 2 and cancelledRequest::state.present == Set(0, 2) and
      cancelledRequest::state.defects.exists(d => d.id == 0 and d.state == "next" and d.at == 1) and
      cancelledRequest::state.merges.get(1) == 0 and cancelledRequest::safe)
    .then(cancelledRequest::defaultChange(2, 4)).then(cancelledRequest::close)
    .expect(cancelledRequest::state.defects.exists(d => d.id == 0 and d.state == "delivered") and
      cancelledRequest::state.graph.dispositions.get(1) == cancelled(Set(), 1) and
      cancelledRequest::state.merges.get(0) == 1 and cancelledRequest::state.merges.get(2) == 1 and cancelledRequest::safe)
  run personClosesCancelledRequestWithoutPassTest = cancelledRequest::cancelledPersonContinuation
    .then(cancelledRequest::manualClose)
    .expect(cancelledRequest::state.closed.contains(0) and cancelledRequest::state.graph.closes.get(0) == ["automatic", "person"] and
      cancelledRequest::state.graph.checkPasses == Set() and cancelledRequest::state.graph.productionPasses == Set() and
      cancelledRequest::state.defects.exists(d => d.id == 0 and d.state == "gone") and
      cancelledRequest::state.merges.get(1) == 0 and cancelledRequest::safe)
  import v44_cases(CASE = named("controller-cancel"), FAULT = "") as controllerCancel from "./v44_cases"
  run controllerCanWithdrawCancelledRequestTest = controllerCancel::mergedIndependent.then(controllerCancel::close)
    .then(controllerCancel::requestNewWork("controller")).then(controllerCancel::endMerger(0))
    .then(controllerCancel::nextChange).then(controllerCancel::version).then(controllerCancel::close)
    .expect(controllerCancel::state.present == Set(0) and controllerCancel::state.merges.get(1) == 0 and
      controllerCancel::state.defects.exists(d => d.state == "gone") and controllerCancel::safe)

  import v44_cases(CASE = named("ordinary-root"), FAULT = "") as ordinaryRoot from "./v44_cases"
  run closedUnmergedRootKeepsCanonicalRunHistoryTest = ordinaryRoot::ordinaryRootClosed
    .then(ordinaryRoot::requestNewWork("person"))
    .expect(ordinaryRoot::state.graph.runs.get(0) == 1 and ordinaryRoot::state.graph.runs.get(1) == 1 and
      ordinaryRoot::state.graph.doneRuns.contains((0, 0)) and ordinaryRoot::state.generation.get(0) == 0 and
      ordinaryRoot::state.writes.get(0) == 1 and ordinaryRoot::state.graph.authors.get(1) == 1 and
      ordinaryRoot::state.head.get(0) == Set(1) and ordinaryRoot::state.graph.history.exists(h =>
        h.task == 0 and h.runId == 0 and h.head == Set(1) and h.passes.exists(p => p.step == 1 and p.rd == Set(1))) and
      ordinaryRoot::safe)
    .then(ordinaryRoot::start(0)).then(ordinaryRoot::group(0, 0, true)).then(ordinaryRoot::group(0, 1, false))
    .then(ordinaryRoot::tell(0)).then(ordinaryRoot::ci(0)).then(ordinaryRoot::last(0)).then(ordinaryRoot::start(1))
    .then(ordinaryRoot::group(1, 2, true)).then(ordinaryRoot::group(1, 3, false)).then(ordinaryRoot::tell(1))
    .then(ordinaryRoot::finish(1)).then(ordinaryRoot::close)
    .expect(ordinaryRoot::state.mainSet == Set(1, 91, 111) and ordinaryRoot::state.writes.get(0) == 2 and
      ordinaryRoot::state.graph.doneRuns.contains((0, 0)) and ordinaryRoot::state.graph.origins.get(0) == (0, 0) and
      ordinaryRoot::state.defects.exists(d => d.kind == "request" and d.state == "delivered") and ordinaryRoot::safe)

  import v44_cases(CASE = named("ordinary-child"), FAULT = "") as ordinaryChild from "./v44_cases"
  run mergedSiblingDoesNotClassifyUnmergedChildTest = ordinaryChild::ordinaryChildClosed
    .then(ordinaryChild::requestWork(childRequest))
    .expect(ordinaryChild::state.graph.containment.get(1) == 0 and
      ordinaryChild::state.graph.runs.get(0) == 1 and ordinaryChild::state.graph.runs.get(1) == 1 and
      ordinaryChild::state.graph.runs.get(2) == 0 and ordinaryChild::state.graph.runs.get(3) == 0 and
      ordinaryChild::state.merges.get(2) == 1 and ordinaryChild::state.generation.get(1) == 0 and
      ordinaryChild::state.graph.doneRuns.contains((1, 0)) and ordinaryChild::state.graph.authors.get(1) == 1 and
      ordinaryChild::safe)
    .then(ordinaryChild::pass(3, false)).then(ordinaryChild::settle(4)).then(ordinaryChild::finish(4))
    .then(ordinaryChild::finishOrdinaryChild).then(ordinaryChild::close)
    .expect(ordinaryChild::state.closed.contains(0) and ordinaryChild::state.merges.get(2) == 1 and
      ordinaryChild::state.mainSet == Set(1, 91) and ordinaryChild::safe)
  import v44_cases(CASE = named("detached-child"), FAULT = "") as detached from "./v44_cases"
  run departedTreeChildRunsDetachedFromClosedRootTest = detached::ordinaryChildClosed.then(detached::manualClose)
    .then(detached::requestWork(childRequest.with("active", false)))
    .expect(detached::state.closed.contains(0) and not(detached::state.closed.contains(1)) and
      detached::state.graph.containment.get(1) == -1 and detached::canStart(0) and detached::completion and detached::safe)
    .then(detached::finishOrdinaryChild)
    .expect(detached::state.closed.contains(0) and detached::state.closed.contains(1) and
      detached::state.graph.runs.get(4) == 0 and detached::state.merges.get(2) == 1 and detached::safe)

  import v44_cases(CASE = named("request-empty-selected"), FAULT = "") as emptyRequest from "./v44_cases"
  action emptyPersonRequest = emptyRequest::init.then(emptyRequest::close).then(emptyRequest::requestNewWork("person"))
    .expect(emptyRequest::state.present == Set() and emptyRequest::state.generation.get(0) == 0 and
      not(emptyRequest::canClose) and emptyRequest::safe)
  run selectedEmptyPlanRequestStartsNoDefaultTest = emptyPersonRequest.then(emptyRequest::close.fail())
  run emptySelectedRequestUsesAuthoritativeOwnerPlanTest = emptyPersonRequest.then(emptyRequest::version)
    .expect(emptyRequest::state.present == Set(0) and emptyRequest::state.versions[0].plan == independent and
      emptyRequest::state.generation.get(0) == 0 and emptyRequest::safe)
    .then(emptyRequest::start(0)).then(emptyRequest::group(0, 0, true)).then(emptyRequest::group(0, 1, false))
    .then(emptyRequest::tell(0)).then(emptyRequest::finish(0)).then(emptyRequest::close)
    .expect(emptyRequest::state.mainSet == Set(1) and
      emptyRequest::state.defects.exists(d => d.state == "delivered") and emptyRequest::safe)
  run personEndsEmptySelectedRequestWithoutPassTest = emptyPersonRequest.then(emptyRequest::manualClose)
    .expect(emptyRequest::state.closed.contains(0) and emptyRequest::state.graph.checkPasses == Set() and
      emptyRequest::state.graph.production == Set() and emptyRequest::state.defects.forall(d => d.state == "gone") and
      emptyRequest::safe)
  import v44_cases(CASE = named("request-absent-plan"), FAULT = "") as absentPlan from "./v44_cases"
  run absentPlanRequestSelectsOriginalDefaultWorkTest = absentPlan::init
    .expect(absentPlan::state.present == Set() and absentPlan::state.graph.unplanned == Set(0) and
      absentPlan::state.closed.contains(0) and absentPlan::safe)
    .then(absentPlan::requestNewWork("controller"))
    .expect(absentPlan::state.present == Set(0) and absentPlan::state.graph.runs.get(0) == 1 and
      absentPlan::state.graph.origins.get(0) == (0, 0) and absentPlan::state.generation.get(0) == 0 and absentPlan::safe)
    .then(absentPlan::defaultChange(0, 0)).then(absentPlan::close)
    .expect(absentPlan::state.mainSet == Set(111) and absentPlan::state.merges.get(0) == 1 and
      absentPlan::state.merges.get(1) == 0 and absentPlan::safe)

  pure val PARENT_REQUEST_CASE = named("issue-continuation").with("composition",
    issueContinuationInputs.with("requests", Set(childRequest.with("by", "parent"))))
  import v44_cases(CASE = PARENT_REQUEST_CASE, FAULT = "") as parentRequest from "./v44_cases"
  run parentRequestsOneMergedChildContinuationTest = parentRequest::childMergedWithParentWorker
    .then(parentRequest::check(1, 0)).then(parentRequest::closeIssue(1))
    .then(parentRequest::requestWork(childRequest.with("by", "parent")))
    .expect(parentRequest::state.graph.containment.get(1) == 0 and parentRequest::phaseOf(0) == "done" and
      parentRequest::state.graph.runs.get(0) == 0 and parentRequest::state.graph.runs.get(1) == 0 and
      parentRequest::state.graph.personMayClose.get(1) == 0 and parentRequest::state.graph.closes.get(1) == ["automatic"] and
      parentRequest::safe)
    .then(parentRequest::endMerger(0)).then(parentRequest::continueIssue(1))
    .expect(parentRequest::state.generation.get(1) == 1 and parentRequest::state.generation.get(0) == 0 and
      parentRequest::state.present.contains(4) and parentRequest::phaseOf(2) == "run" and parentRequest::safe)
    .then(parentRequest::pass(2, false)).then(parentRequest::settle(2)).then(parentRequest::finish(2))
    .then(parentRequest::start(4)).then(parentRequest::group(4, 4, true)).then(parentRequest::group(4, 5, false))
    .then(parentRequest::tell(4)).then(parentRequest::finish(4)).then(parentRequest::start(3))
    .then(parentRequest::group(3, 3, false)).then(parentRequest::finish(3))
    .then(parentRequest::closeIssue(1)).then(parentRequest::close)
    .expect(parentRequest::state.merges.get(0) == 1 and parentRequest::state.merges.get(4) == 1 and
      parentRequest::state.defects.exists(d => d.by == "parent" and d.state == "delivered") and parentRequest::safe)

  pure val NESTED_NEXT_PLAN = independent.with("tasks", independent.tasks
    .put(1, td(Set()).with("sub", true).with("subAgent", 7)).put(2, td(Set()).with("parent", 1)))
    .with("steps", independent.steps.put(2, sd(2, 0, Impl, 3)).put(3, sd(2, 1, Review, 4)))
  pure val NESTED_NEXT = fixture("nested-next", NESTED_NEXT_PLAN, "approved", noBounds, Set())
    .with("composition", requestInputs)
  import v44_cases(CASE = NESTED_NEXT, FAULT = "") as nestedNext from "./v44_cases"
  run ownerContinuationSelectsWholeCanonicalBranchTest = nestedNext::mergedIndependent.then(nestedNext::close)
    .then(nestedNext::requestNewWork("person")).then(nestedNext::endMerger(0)).then(nestedNext::nextChange)
    .expect(nestedNext::state.present == Set(0, 1, 2) and nestedNext::state.graph.origins.get(1) == (0, 1) and
      nestedNext::state.graph.origins.get(2) == (-3, 2) and nestedNext::state.writes.get(0) == 1 and nestedNext::safe)
    .then(nestedNext::start(1)).then(nestedNext::start(2)).then(nestedNext::group(2, 2, true))
    .then(nestedNext::group(2, 3, false)).then(nestedNext::tell(2)).then(nestedNext::ci(2)).then(nestedNext::last(2))
    .then(nestedNext::subReport(1)).then(nestedNext::finish(1)).then(nestedNext::closeIssue(-3)).then(nestedNext::close)
    .expect(nestedNext::state.mainSet == Set(1, 21) and nestedNext::state.merges.get(0) == 1 and
      nestedNext::state.merges.get(1) == 1 and nestedNext::phaseOf(0) == "done" and nestedNext::safe)

  pure val VERSIONED_TWO_CHECKS = named("ci-two-checks")
    .with("bounds", named("ci-two-checks").bounds.with("versions", 1))
    .with("proposals", [proposal(0, restrict(sharedImplementer, Set(0)))
      .with("dispositions", Map(1 -> cancelled(Set(), 1)))])
  import v44_cases(CASE = VERSIONED_TWO_CHECKS, FAULT = "") as versionedChecks from "./v44_cases"
  run activeChecksExpireAcrossInactiveVersionSlotTest = versionedChecks::init.then(versionedChecks::start(0))
    .then(versionedChecks::group(0, 0, true)).then(versionedChecks::ciResult(0, "fail"))
    .then(versionedChecks::startFix(0)).then(versionedChecks::ciResult(100, "fail")).then(versionedChecks::version)
    .then(versionedChecks::runFix(0)).then(versionedChecks::endFix(0, true))
    .expect(versionedChecks::state.present == Set(0) and versionedChecks::state.fixedAt == Set() and
      versionedChecks::state.ci.get(0) == "none" and versionedChecks::state.ci.get(100) == "none" and versionedChecks::safe)
    .then(versionedChecks::afterFix(0)).then(versionedChecks::group(0, 1, false)).then(versionedChecks::tell(0))
    .then(versionedChecks::ciResult(100, "pass")).then(versionedChecks::finish(0)).then(versionedChecks::close)
    .expect(versionedChecks::state.mainSet == Set(1, 2) and versionedChecks::safe)

  // Two repositories: child view 0 merges in repository 1, foreign consumer 2 starts at readiness without copying
  // commits, and parent 0 closes only after child 1's actual merge and agreed verification pass.
  pure val TWO_REPO_PLAN = example("two-repo",
    Map(0 -> td(Set()).with("sub", true).with("subAgent", 7), 1 -> td(Set()).with("parent", 0), 2 -> td(Set(0))),
    Map(0 -> sd(1, 0, Impl, 1), 1 -> sd(1, 1, Review, 2), 2 -> sd(2, 0, Other, 3)))
  pure val TWO_REPO_CASE = fixture("two-repo", TWO_REPO_PLAN, "approved", noBounds, Set())
    .with("composition", noComposition.with("issues", Map(1 -> issueDef(0, 7).with("repository", 1).with("checks", Set(0)))))
  import v44_cases(CASE = TWO_REPO_CASE, FAULT = "") as twoRepo from "./v44_cases"
  run twoRepoChildMergesOwnCommitsForeignStartsAtReadinessTest = twoRepo::init.then(twoRepo::start(0))
    .then(twoRepo::start(1)).then(twoRepo::group(1, 0, true)).then(twoRepo::group(1, 1, false)).then(twoRepo::tell(1))
    .then(twoRepo::ci(1)).then(twoRepo::last(1)).then(twoRepo::subReport(0))
    .expect(twoRepo::canStart(2) and twoRepo::state.merges.get(0) == 0 and twoRepo::safe)
    .then(twoRepo::start(2))
    .expect(twoRepo::state.head.get(2) == Set() and twoRepo::state.graph.revisions.get(2) == Set(1) and
      twoRepo::state.merges.get(0) == 0 and twoRepo::safe)
    .then(twoRepo::group(2, 2, false)).then(twoRepo::last(2)).then(twoRepo::ci(2))
    .then(twoRepo::finish(0)).then(twoRepo::merge(2))
    .expect(twoRepo::state.mainSet == Set(1) and twoRepo::state.merges.get(0) == 1 and
      twoRepo::state.merges.get(2) == 1 and not(twoRepo::canClose) and twoRepo::safe)
    .then(twoRepo::close.fail())
  run twoRepoParentClosesAfterChildMergeAndChecksTest = twoRepo::init.then(twoRepo::start(0)).then(twoRepo::start(1))
    .then(twoRepo::group(1, 0, true)).then(twoRepo::group(1, 1, false)).then(twoRepo::tell(1)).then(twoRepo::ci(1))
    .then(twoRepo::last(1)).then(twoRepo::subReport(0)).then(twoRepo::start(2)).then(twoRepo::group(2, 2, false))
    .then(twoRepo::last(2)).then(twoRepo::ci(2)).then(twoRepo::finish(0)).then(twoRepo::merge(2))
    .then(twoRepo::check(1, 0)).then(twoRepo::closeIssue(1)).then(twoRepo::close)
    .expect(twoRepo::state.closed.contains(0) and twoRepo::state.closed.contains(1) and twoRepo::safe)

  // Containing merge where only child 1 requires a production look: one look opens, parent's check does not reopen it,
  // child 1's later check reopens it without creating a pass, and both issues wait on its pass.
  pure val CHILD_LOOK_CASE = fixture("child-production-look", TWO_REPO_PLAN, "approved", noBounds, Set())
    .with("composition", noComposition.with("issues",
      Map(0 -> issueDef(-1, 0).with("checks", Set(0)), 1 -> issueDef(0, 7).with("checks", Set(0)).with("production", true)))
      .with("observations", 1))
  import v44_cases(CASE = CHILD_LOOK_CASE, FAULT = "") as childLook from "./v44_cases"
  run childOnlyProductionLookReopensOnChildCheckTest = childLook::init.then(childLook::start(0))
    .then(childLook::start(1)).then(childLook::group(1, 0, true)).then(childLook::group(1, 1, false))
    .then(childLook::tell(1)).then(childLook::ci(1)).then(childLook::last(1)).then(childLook::subReport(0))
    .then(childLook::ci(0)).then(childLook::last(0)).then(childLook::start(2)).then(childLook::group(2, 2, false))
    .then(childLook::finish(2))
    .expect(childLook::state.graph.production == Set(2) and
      childLook::state.graph.merged.exists(e => e.task == 2 and e.requiring == Set(1)) and childLook::safe)
    .then(childLook::productionResult(2, "none")).then(childLook::check(0, 0))
    .expect(childLook::state.graph.productionEnded == Set(2) and childLook::state.graph.productionPasses == Set() and
      childLook::safe)
    .then(childLook::check(1, 0))
    .expect(childLook::state.graph.productionEnded == Set() and childLook::state.graph.productionPasses == Set() and
      not(childLook::canClose) and childLook::safe)
    .then(childLook::production(2)).then(childLook::closeIssue(1)).then(childLook::close)
    .expect(childLook::state.closed.contains(0) and childLook::state.closed.contains(1) and childLook::safe)

  // Consumed parent wait stays bound to Done run 0 when child 1 reruns; parent 0 is not reset and its next-change gate
  // reads only parent 0's own tasks, not child 1's new run 1.
  pure val CONSUMED_RERUN_PLAN = example("consumed-rerun",
    Map(0 -> td(Set()).with("sub", true).with("subAgent", 7), 1 -> td(Set()).with("parent", 0),
      2 -> td(Set(0)), 3 -> td(Set())),
    Map(0 -> sd(1, 0, Other, 1), 1 -> sd(2, 0, Impl, 2), 2 -> sd(2, 1, Review, 3),
      3 -> sd(3, 0, Impl, 4), 4 -> sd(3, 1, Review, 5)))
  pure val CONSUMED_RERUN_CASE = fixture("consumed-rerun", CONSUMED_RERUN_PLAN, "approved",
    noBounds.with("defects", 1), Set()).with("composition", noComposition.with("issues", Map(1 -> issueDef(0, 7)))
    .with("nextWork", Map(0 -> [3])).with("requests", Set(childRequest)))
  import v44_cases(CASE = CONSUMED_RERUN_CASE, FAULT = "") as consumedRerun from "./v44_cases"
  run consumedParentWaitAndNextChangeIgnoreChildRerunTest = consumedRerun::init.then(consumedRerun::start(0))
    .then(consumedRerun::start(1)).then(consumedRerun::group(1, 0, false)).then(consumedRerun::ci(1))
    .then(consumedRerun::last(1)).then(consumedRerun::subReport(0)).then(consumedRerun::ci(0)).then(consumedRerun::last(0))
    .then(consumedRerun::start(2)).then(consumedRerun::closeIssue(1)).then(consumedRerun::requestWork(childRequest))
    .expect(consumedRerun::state.graph.runs.get(0) == 1 and consumedRerun::state.graph.doneRuns.contains((0, 0)) and
      consumedRerun::phaseOf(0) == "wait" and consumedRerun::phaseOf(2) == "run" and
      consumedRerun::state.graph.runs.get(2) == 0 and consumedRerun::safe)
    .then(consumedRerun::group(2, 1, true)).then(consumedRerun::group(2, 2, false)).then(consumedRerun::tell(2))
    .then(consumedRerun::finish(2)).then(consumedRerun::reportDefect(2)).then(consumedRerun::endMerger(2))
    .expect(consumedRerun::canNextChange and consumedRerun::phaseOf(0) == "wait" and consumedRerun::safe)
    .then(consumedRerun::nextChange)
    .expect(consumedRerun::state.generation.get(0) == 1 and consumedRerun::state.present.contains(3) and
      consumedRerun::phaseOf(0) == "wait" and consumedRerun::safe)
    .then(consumedRerun::start(3)).then(consumedRerun::group(3, 3, true)).then(consumedRerun::group(3, 4, false))
    .then(consumedRerun::tell(3)).then(consumedRerun::finish(3)).then(consumedRerun::close)
    .expect(consumedRerun::state.closed.contains(0) and not(consumedRerun::state.closed.contains(1)) and
      consumedRerun::state.graph.runs.get(2) == 0 and consumedRerun::safe)

  // Unfinished delegated child run 0 retires and is replaced by run 1: unconsumed consumer 3 waits for run 1, and
  // parent 0 closes only after replacement run 1 is Done and child 1's agreed verification passes.
  pure val UNFINISHED_REPLACE_PLAN = example("unfinished-replace",
    Map(0 -> td(Set()).with("sub", true).with("subAgent", 7), 1 -> td(Set()).with("parent", 0),
      2 -> td(Set()), 3 -> td(Set(0))),
    Map(0 -> sd(1, 0, Impl, 1), 1 -> sd(1, 1, Review, 2), 2 -> sd(2, 0, Impl, 3),
      3 -> sd(2, 1, Review, 4), 4 -> sd(3, 0, Other, 5)))
  pure val UNFINISHED_REPLACE_CASE = fixture("unfinished-replace", UNFINISHED_REPLACE_PLAN, "approved", noBounds, Set())
    .with("composition", noComposition.with("issues",
      Map(1 -> issueDef(0, 7).with("repository", 1).with("checks", Set(0))))
      .with("closes", Map(1 -> 1)).with("requests", Set(childRequest)))
  import v44_cases(CASE = UNFINISHED_REPLACE_CASE, FAULT = "") as replacedChild from "./v44_cases"
  run unfinishedChildReplacedHoldsConsumerAndParentCloseTest = replacedChild::init.then(replacedChild::start(0))
    .then(replacedChild::start(1)).then(replacedChild::start(2)).then(replacedChild::group(2, 2, true))
    .then(replacedChild::group(2, 3, false)).then(replacedChild::tell(2)).then(replacedChild::finish(2))
    .then(replacedChild::personCloses(1)).then(replacedChild::requestWork(childRequest))
    .expect(replacedChild::state.graph.runs.get(0) == 1 and not(replacedChild::canStart(3)) and
      not(replacedChild::canClose) and replacedChild::safe)
    .then(replacedChild::start(0)).then(replacedChild::start(1)).then(replacedChild::group(1, 0, true))
    .then(replacedChild::group(1, 1, false)).then(replacedChild::tell(1)).then(replacedChild::ci(1))
    .then(replacedChild::last(1)).then(replacedChild::subReport(0)).then(replacedChild::finish(0))
    .then(replacedChild::start(3)).then(replacedChild::group(3, 4, false)).then(replacedChild::finish(3))
    .expect(replacedChild::state.graph.revisions.get(3) == Set(101) and not(replacedChild::canClose) and replacedChild::safe)
    .then(replacedChild::check(1, 0)).then(replacedChild::closeIssue(1)).then(replacedChild::close)
    .expect(replacedChild::state.closed.contains(0) and replacedChild::state.closed.contains(1) and replacedChild::safe)

  // A late report stamped on Done run 0 records a late defect with run 0's identity and never resets run 1.
  pure val LATE_RUN_REPORT_PLAN = example("late-run-report",
    Map(0 -> td(Set()).with("sub", true).with("subAgent", 7), 1 -> td(Set()).with("parent", 0),
      2 -> td(Set(0)).with("attests", Set(0)).with("hasAttests", true)),
    Map(0 -> sd(1, 0, Impl, 1), 1 -> sd(1, 1, Review, 2), 2 -> sd(2, 0, Tester, 3), 3 -> sd(2, 1, Other, 4)))
  pure val LATE_RUN_REPORT_CASE = fixture("late-run-report", LATE_RUN_REPORT_PLAN, "approved",
    noBounds.with("k", 1).with("stops", 1).with("versions", 1), Set())
    .with("composition", noComposition.with("issues", Map(1 -> issueDef(0, 7)))
      .with("closes", Map(1 -> 1)).with("requests", Set(childRequest)))
  import v44_cases(CASE = LATE_RUN_REPORT_CASE, FAULT = "") as lateRun from "./v44_cases"
  run lateRunZeroReportRecordsDefectWithoutResettingRunOneTest = lateRun::init.then(lateRun::start(0))
    .then(lateRun::start(1)).then(lateRun::group(1, 0, true)).then(lateRun::group(1, 1, false)).then(lateRun::tell(1))
    .then(lateRun::ci(1)).then(lateRun::last(1)).then(lateRun::subReport(0)).then(lateRun::start(2))
    .then(lateRun::group(2, 2, false)).then(lateRun::tell(0)).then(lateRun::ci(0)).then(lateRun::last(0))
    .then(lateRun::stop(2)).then(lateRun::restart(2)).then(lateRun::start(2)).then(lateRun::acquire(2))
    .then(lateRun::personCloses(1)).then(lateRun::requestWork(childRequest))
    .then(lateRun::failReport(2, Set(0), -1)).then(lateRun::settle(2))
    .expect(lateRun::phaseOf(0) == "wait" and lateRun::state.graph.runs.get(0) == 1 and
      lateRun::state.graph.doneRuns.contains((0, 0)) and
      lateRun::state.defects.exists(d => d.kind == "late" and d.issue == 1 and d.task == 0 and d.runId == 0) and
      lateRun::safe)

  // Human-only control: a state whose only enabled act is manualClose is reported by completion.
  pure val HUMAN_ONLY_EMPTY = named("request-empty-selected").with("bounds", noBounds).with("proposals", [])
  import v44_cases(CASE = HUMAN_ONLY_EMPTY, FAULT = "") as humanOnly from "./v44_cases"
  run manualCloseOnlyReportedByCompletionControlTest = humanOnly::init.then(humanOnly::close)
    .then(humanOnly::requestNewWork("person"))
    .expect(humanOnly::onlyPersonalClose and not(humanOnly::closed(0)) and not(humanOnly::completion))

  // Two implementation steps in the last joined group can consume all nine optional pushes in run 0.
  // The unmerged request starts run 1 with fresh capacity, without reusing any run-0 commit id.
  pure val RUN_WRITE_BUDGET_PLAN = example("run-write-budget",
    Map(0 -> td(Set()), 1 -> td(Set(0))),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(0, 0, Impl, 2), 2 -> sd(0, 0, Review, 3), 3 -> sd(1, 0, Other, 4)))
  pure val RUN_WRITE_BUDGET_CASE = fixture("run-write-budget", RUN_WRITE_BUDGET_PLAN, "approved", noBounds, Set())
    .with("composition", noComposition.with("personClose", true).with("requests", Set(requestDef("person"))))
  import v44_cases(CASE = RUN_WRITE_BUDGET_CASE, FAULT = "") as writeBudget from "./v44_cases"
  action joinedBudgetReports(push) = writeBudget::acquire(0).then(writeBudget::acquire(1)).then(writeBudget::acquire(2))
    .then(writeBudget::pass(0, push)).then(writeBudget::pass(1, push)).then(writeBudget::pass(2, false))
    .then(writeBudget::settle(0))
  action writingBudgetReplay = writeBudget::confirm(0, 0).then(joinedBudgetReports(true))
  action readingBudgetReplay = writeBudget::confirm(0, 0).then(joinedBudgetReports(false))
  run ordinaryRunRestoresWriteBudgetAndSeparatesCommitIdsTest = writeBudget::init.then(writeBudget::start(0))
    .then(joinedBudgetReports(true))
    .then(writingBudgetReplay).then(writingBudgetReplay).then(writingBudgetReplay).then(writingBudgetReplay)
    .then(writingBudgetReplay).then(writingBudgetReplay).then(writingBudgetReplay).then(writingBudgetReplay)
    .then(readingBudgetReplay).then(writeBudget::tell(0)).then(writeBudget::ci(0)).then(writeBudget::last(0))
    .expect(writeBudget::commitWidth == 90 and writeBudget::state.writes.get(0) == 9 and writeBudget::runWrites(0) == 9 and
      writeBudget::state.head.get(0) == Set(1, 2, 3, 4, 5, 6, 7, 8, 9, 11, 12, 13, 14, 15, 16, 17, 18, 19) and
      writeBudget::safe)
    .then(writeBudget::manualClose).then(writeBudget::requestNewWork("person")).then(writeBudget::start(0))
    .then(joinedBudgetReports(true)).then(readingBudgetReplay)
    .expect(writeBudget::state.writes.get(0) == 10 and writeBudget::state.writes.get(1) == 10 and
      writeBudget::runWrites(0) == 1 and writeBudget::runWrites(1) == 1 and
      writeBudget::decodedStep(91) == 0 and writeBudget::decodedStep(101) == 1 and
      writeBudget::state.graph.commitRuns.get(91) == 1 and writeBudget::state.graph.commitRuns.get(101) == 1 and
      writeBudget::state.head.get(0) == Set(1, 2, 3, 4, 5, 6, 7, 8, 9, 11, 12, 13, 14, 15, 16, 17, 18, 19, 91, 101) and
      writeBudget::state.graph.authors.get(1) == 1 and writeBudget::state.graph.authors.get(11) == 2 and writeBudget::safe)
    .then(writeBudget::tell(0)).then(writeBudget::ci(0)).then(writeBudget::last(0))
    .then(writeBudget::start(1)).then(writeBudget::group(1, 3, false)).then(writeBudget::finish(1)).then(writeBudget::close)
    .expect(writeBudget::state.mainSet == Set(1, 2, 3, 4, 5, 6, 7, 8, 9, 11, 12, 13, 14, 15, 16, 17, 18, 19, 91, 101) and
      writeBudget::state.graph.doneRuns.contains((0, 0)) and writeBudget::safe)

  // Detaching the child changes containment, not the historical scope of an actual containing merge.
  pure val MERGED_CHILD_DETACH_PLAN = example("merged-child-detach",
    Map(0 -> td(Set()).with("sub", true).with("subAgent", 7), 1 -> td(Set()).with("parent", 0)),
    Map(0 -> sd(1, 0, Impl, 1), 1 -> sd(1, 1, Review, 2)))
  pure val MERGED_CHILD_DETACH_CASE = fixture("merged-child-detach", MERGED_CHILD_DETACH_PLAN, "approved", noBounds, Set())
    .with("composition", noComposition.with("issues", Map(1 -> issueDef(0, 7).with("repository", 1)))
      .with("requests", Set(requestDef("controller"), childRequest.with("by", "controller").with("active", false))))
  import v44_cases(CASE = MERGED_CHILD_DETACH_CASE, FAULT = "") as detachedMerge from "./v44_cases"
  run parentMergeHistorySurvivesChildDetachmentTest = detachedMerge::init.then(detachedMerge::start(0))
    .then(detachedMerge::start(1)).then(detachedMerge::group(1, 0, true)).then(detachedMerge::group(1, 1, false))
    .then(detachedMerge::tell(1)).then(detachedMerge::ci(1)).then(detachedMerge::last(1))
    .then(detachedMerge::subReport(0)).then(detachedMerge::finish(0))
    .then(detachedMerge::closeIssue(1)).then(detachedMerge::close)
    .then(detachedMerge::requestWork(childRequest.with("by", "controller").with("active", false)))
    .expect(detachedMerge::state.graph.containment.get(1) == -1 and detachedMerge::state.graph.runs.get(0) == 0 and
      detachedMerge::state.mainSet == Set(1) and detachedMerge::safe)
    .then(detachedMerge::requestNewWork("controller"))
    .expect(detachedMerge::waitingDefects.exists(d => d.issue == 0 and d.kind == "request") and
      detachedMerge::canNextChange and detachedMerge::state.graph.runs.get(0) == 0 and detachedMerge::safe)
    .then(detachedMerge::nextChange)
    .expect(detachedMerge::state.generation.get(0) == 1 and detachedMerge::state.generation.get(1) == 0 and
      detachedMerge::state.graph.runs.get(0) == 0 and detachedMerge::state.graph.runs.get(1) == 0 and detachedMerge::safe)
}
