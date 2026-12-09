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

  // The retained done-target-refused trace, using its existing bounds and all original actions in order.
  // v44_cases is unreduced: R1's three fused CI passes are explicit actions here, as in the other fixed traces.
  pure val DONE_INPUT_CONTINUATION_CASE = WITNESSES.select(r => r.name == "done-target-refused")[0]
  import v44_cases(CASE = DONE_INPUT_CONTINUATION_CASE, FAULT = "") as consumedDone from "./v44_cases"
  action consumedDoneInputWithLaterContinuation = consumedDone::init.then(consumedDone::start(0))
    .then(consumedDone::acquire(0)).then(consumedDone::failReport(0, Set(), -1)).then(consumedDone::settle(0))
    .then(consumedDone::restart(0)).then(consumedDone::start(0)).then(consumedDone::acquire(0))
    .then(consumedDone::pass(0, true)).then(consumedDone::settle(0)).then(consumedDone::ci(0))
    .then(consumedDone::start(1)).then(consumedDone::acquire(1)).then(consumedDone::start(3))
    .then(consumedDone::pass(1, false)).then(consumedDone::settle(1)).then(consumedDone::ci(1))
    .then(consumedDone::last(1)).then(consumedDone::tell(0)).then(consumedDone::last(0))
    .then(consumedDone::refuseMerge(1)).then(consumedDone::restart(1)).then(consumedDone::start(1))
    .then(consumedDone::acquire(1)).then(consumedDone::failReport(1, Set(0), -1)).then(consumedDone::settle(1))
    .then(consumedDone::last(1)).then(consumedDone::merge(1)).then(consumedDone::endMerger(1))
    .then(consumedDone::nextChange).then(consumedDone::start(4)).then(consumedDone::acquire(2))
    .expect(consumedDone::phaseOf(0) == "done" and consumedDone::phaseOf(1) == "done" and
      consumedDone::phaseOf(2) == "wait" and consumedDone::phaseOf(3) == "run" and consumedDone::phaseOf(4) == "run" and
      consumedDone::state.pos.get(3) == -1 and consumedDone::state.ci.get(3) == "none" and
      consumedDone::state.graph.needs.get(3) == Map(0 -> 0) and consumedDone::state.graph.runs.get(0) == 0 and
      consumedDone::state.head.get(3) == Set(1) and consumedDone::state.mainSet == Set(1) and
      consumedDone::state.info.nextWork.get(0) == [4] and consumedDone::state.generation.get(0) == 1 and
      consumedDone::state.defects.exists(d => d.id == 0 and d.kind == "late" and d.task == 0 and d.runId == 0 and
        d.state == "next" and d.work == Map(4 -> 0)) and consumedDone::viol == Set() and consumedDone::safe)
  run consumedDoneInputDoesNotWaitForLaterParentContinuationTest = consumedDoneInputWithLaterContinuation
    .then(consumedDone::subReport(3)).then(consumedDone::ci(3))
    .expect(consumedDone::phaseOf(3) == "last" and consumedDone::phaseOf(4) == "run" and
      consumedDone::state.ci.get(3) == "pass" and consumedDone::state.head.get(3) == Set(1) and
      consumedDone::state.graph.needs.get(3) == Map(0 -> 0) and consumedDone::state.graph.runs.get(0) == 0 and
      consumedDone::childWaitsAndReadiness and consumedDone::viol == Set() and consumedDone::safe)
  run pendingContinuationStillBlocksNewSubworkflowStartTest = consumedDoneInputWithLaterContinuation
    .expect({
      val waiting = consumedDone::state.with("phase", consumedDone::state.phase.set(3, consumedDone::state.phase.get(2)))
      val started = waiting.with("phase", waiting.phase.set(3, consumedDone::state.phase.get(4)))
      // Both positions stay -1 for this sub-owner start; a progress-position comparison would miss it.
      consumedDone::readinessStartViolation(waiting, started, 3)
    })
  run readyContinuationNeedNotMergeBeforeForeignConsumerStartsTest = childChange::childMergedWithParentWorker
    .then(childChange::checkResult(1, 0, "fail")).then(childChange::endMerger(0)).then(childChange::continueIssue(1))
    .then(childChange::start(4)).then(childChange::group(4, 4, true)).then(childChange::group(4, 5, false))
    .then(childChange::tell(4)).then(childChange::last(4))
    .expect(childChange::phaseOf(4) == "merging" and childChange::state.merges.get(4) == 0 and
      childChange::canStart(3) and childChange::safe)
    .then(childChange::start(3))
    .expect(childChange::phaseOf(3) == "run" and childChange::state.merges.get(4) == 0 and
      childChange::state.graph.revisions.get(3) == Set(1, 41) and
      childChange::childWaitsAndReadiness and childChange::viol == Set() and childChange::safe)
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

  // External interruption, c-composition-model's fixture ten: the original finding's acts, where a person closes the
  // parent whose task 2's merge is the running child's only route to a merge and the child's tasks then finish. The
  // child stands interrupted, its owner 7 is told the closed issue 0 and the merge of task 2, and it keeps its state,
  // work and references, unclosed, with no pass but its check's own and its head in the Work audit as not lost. A
  // resume of its agents repairs no route. Its owner's later version adds integration work over the retained original
  // work, task 3, which selects a valid route, and the child reaches its close under the ordinary guarantee.
  import v44_cases(CASE = named("composition-interruption"), FAULT = "") as interrupted from "./v44_cases"
  pure val CHILD_INTERRUPTED = Set({ unit: 0, issue: 0, merge: 2 }, { unit: 1, issue: 0, merge: 2 })
  run interruptedChildStandsUntilItsOwnerSelectsARouteTest = interrupted::parentClosedChildFinished
    .expect(interrupted::state.graph.interrupted == CHILD_INTERRUPTED and
      interrupted::state.graph.interruptNotices == CHILD_INTERRUPTED.map(x =>
        { to: 7, unit: x.unit, issue: x.issue, merge: x.merge }) and
      interrupted::phaseOf(0) == "done" and interrupted::phaseOf(1) == "done" and
      interrupted::state.writes.get(0) == 1 and interrupted::state.head.get(0) == Set(1) and
      interrupted::state.mainSet == Set() and not(interrupted::closed(1)) and interrupted::closed(0) and
      interrupted::state.graph.checkPasses == Set((1, 0)) and interrupted::noLostWork and
      interrupted::completion and interrupted::noSilentStuck and interrupted::safe)
    .then(interrupted::resume(1))
    .expect(interrupted::state.graph.interrupted == CHILD_INTERRUPTED and not(interrupted::closed(1)) and
      interrupted::state.graph.runs.get(0) == 0 and interrupted::state.graph.runs.get(1) == 0 and interrupted::safe)
    .then(interrupted::version)
    .expect(interrupted::state.graph.interrupted == Set() and interrupted::state.present == Set(0, 1, 2, 3) and
      interrupted::phaseOf(0) == "done" and interrupted::phaseOf(1) == "done" and interrupted::phaseOf(3) == "wait" and
      interrupted::state.graph.runs.get(0) == 0 and interrupted::state.graph.runs.get(1) == 0 and
      interrupted::didInterruptionRecovery and interrupted::safe)
    .then(interrupted::start(3)).then(interrupted::group(3, 3, false)).then(interrupted::finish(3))
    .then(interrupted::closeIssue(1))
    .expect(interrupted::closed(1) and interrupted::state.mainSet == Set(1) and
      interrupted::state.merges.get(3) == 1 and interrupted::state.graph.closes.get(1) == ["automatic"] and
      interrupted::completion and interrupted::safe)

  // Fixture eleven: the same close, with child 2, whose route is its own merge, and its part 4, which needs only child
  // 1's part 1 at its readiness, met before the close: neither is interrupted, and child 2 reaches its close. Task 5's
  // need of parent task 2 waits for a milestone that the close made unreachable: it stands interrupted, and its owner
  // 9 is told. Child 1 stands interrupted while its part 1 goes on to its done.
  import v44_cases(CASE = named("composition-interruption-scope"), FAULT = "") as scoped from "./v44_cases"
  pure val SCOPED_INTERRUPTED = Set({ unit: 0, issue: 0, merge: 2 }, { unit: 1, issue: 0, merge: 2 },
    { unit: 5, issue: 0, merge: 2 })
  run interruptionScopedToInvalidRoutesAndWaitsTest = scoped::init.then(scoped::start(0)).then(scoped::start(1))
    .then(scoped::group(1, 0, true)).then(scoped::group(1, 1, false)).then(scoped::manualClose)
    .expect(scoped::state.graph.interrupted == SCOPED_INTERRUPTED and scoped::state.graph.interruptNotices == Set(
      { to: 7, unit: 0, issue: 0, merge: 2 }, { to: 7, unit: 1, issue: 0, merge: 2 },
      { to: 9, unit: 5, issue: 0, merge: 2 }) and scoped::safe)
    .then(scoped::ci(1)).then(scoped::last(1)).then(scoped::start(3)).then(scoped::start(4))
    .then(scoped::group(4, 3, true)).then(scoped::group(4, 4, false)).then(scoped::ci(4)).then(scoped::last(4))
    .then(scoped::subReport(3)).then(scoped::finish(3)).then(scoped::closeIssue(2))
    .expect(scoped::closed(2) and scoped::state.mainSet == Set(31) and scoped::phaseOf(4) == "done" and
      scoped::state.graph.interrupted == SCOPED_INTERRUPTED and not(scoped::canStart(5)) and
      scoped::phaseOf(5) == "wait" and not(scoped::closed(1)) and scoped::safe)

  // R28: an unmet need is not interrupted if its milestone remains reachable without a replan, even while the target
  // work's delivery is interrupted. Part 4 can still use part 1's readiness after the close, unlike task 5's need.
  run reachableUnmetMilestoneDoesNotInterruptTest = scoped::init.then(scoped::start(0)).then(scoped::start(1))
    .then(scoped::manualClose)
    .expect(scoped::state.graph.interrupted == SCOPED_INTERRUPTED and scoped::safe)
    .then(scoped::group(1, 0, true)).then(scoped::group(1, 1, false)).then(scoped::ci(1)).then(scoped::last(1))
    .then(scoped::start(3)).then(scoped::start(4))
    .expect(not(scoped::state.graph.interrupted.exists(x => x.unit == 4)) and scoped::safe)

  pure val INTERRUPTED_TAKEOVER = named("composition-interruption").with("composition",
    interruptionInputs.with("takeovers", Set({ issue: 1, requester: 9, fence: 0, parent: -1 })))
  import v44_cases(CASE = INTERRUPTED_TAKEOVER, FAULT = "") as interruptOwner from "./v44_cases"
  run interruptionTellsCurrentManagingOwnerTest = interruptOwner::parentClosedChildFinished
    .then(interruptOwner::ack(1, 9)).then(interruptOwner::takeover(1, 9))
    .expect(interruptOwner::state.graph.interrupted == CHILD_INTERRUPTED and CHILD_INTERRUPTED.forall(x =>
      interruptOwner::state.graph.interruptNotices.contains({ to: 9, unit: x.unit, issue: x.issue, merge: x.merge })) and
      interruptOwner::state.graph.manager.get(1) == 9 and interruptOwner::safe)

  // Fixture twelve: child 1 carries Legion's label, so once a person closes its parent Legion hands it over as a
  // root of its own. The handover changes only its containment: its selected plan, identity, execution state and
  // evidence stay, and it starts no execution. Its route, judged again, still passes through the closed issue's
  // merge, so it stands interrupted until its owner's later version selects a valid route.
  import v44_cases(CASE = named("composition-labelled-handover"), FAULT = "") as labelled from "./v44_cases"
  action labelledHandover = {
    nondet before = Set(labelled::state).oneOf()
    labelled::handOver(1).expect(labelled::state.graph.containment.get(1) == -1 and
      labelled::state.with("graph", before.graph).with("measured", before.measured) == before and
      labelled::state.graph.with("containment", before.graph.containment) == before.graph and labelled::safe)
  }
  run labelledChildHandoverKeepsItsSelectionTest = labelled::init.then(labelled::start(0)).then(labelled::start(1))
    .then(labelled::group(1, 0, true)).then(labelled::manualClose)
    .expect(labelled::state.graph.interrupted == CHILD_INTERRUPTED and labelled::safe)
    .then(labelledHandover)
    .expect(labelled::state.graph.interrupted == CHILD_INTERRUPTED and labelled::state.graph.runs.get(1) == 0)
    .then(labelled::group(1, 1, false)).then(labelled::tell(1)).then(labelled::ci(1)).then(labelled::last(1))
    .then(labelled::subReport(0)).then(labelled::ci(0)).then(labelled::last(0))
    .expect(labelled::state.graph.interrupted == CHILD_INTERRUPTED and not(labelled::closed(1)) and labelled::safe)
    .then(labelled::version)
    .expect(labelled::state.graph.interrupted == Set() and labelled::safe)
    .then(labelled::start(3)).then(labelled::group(3, 3, false)).then(labelled::finish(3))
    .then(labelled::check(1, 0)).then(labelled::closeIssue(1))
    .expect(labelled::closed(1) and labelled::state.mainSet == Set(1) and labelled::safe)

  // A producer's only merge carrier is open, but the personal close made that carrier's prerequisite unreachable.
  // The producer's implementation and independent review already finished; it keeps its original head and is told
  // the carrier's actual closed-issue/merge cause, not treated as delivered or silently left without a route.
  pure val DEAD_CARRIER_CASE = fixture("composition-dead-carrier", deadCarrierPlan, "approved", noBounds, Set())
    .with("composition", deadCarrierInputs)
  import v44_cases(CASE = DEAD_CARRIER_CASE, FAULT = "") as deadCarrier from "./v44_cases"
  run finishedProducerWithUnreachableOpenCarrierIsInterruptedTest = deadCarrier::init
    .then(deadCarrier::start(6)).then(deadCarrier::group(6, 6, true)).then(deadCarrier::group(6, 7, false))
    .then(deadCarrier::tell(6)).then(deadCarrier::ci(6)).then(deadCarrier::last(6))
    .then(deadCarrier::start(0)).then(deadCarrier::start(1))
    .then(deadCarrier::group(1, 0, true)).then(deadCarrier::group(1, 1, false)).then(deadCarrier::manualClose)
    .expect(deadCarrier::phaseOf(6) == "done" and deadCarrier::state.head.get(6) == Set(61) and
      deadCarrier::state.mainSet == Set() and not(deadCarrier::closed(3)) and not(deadCarrier::closed(4)) and
      deadCarrier::state.graph.interrupted == SCOPED_INTERRUPTED.union(Set({ unit: 6, issue: 0, merge: 2 })) and
      deadCarrier::state.graph.interruptNotices.contains({ to: 10, unit: 6, issue: 0, merge: 2 }) and deadCarrier::safe)
    .then(deadCarrier::tell(1)).then(deadCarrier::ci(1)).then(deadCarrier::last(1))
    .then(deadCarrier::subReport(0)).then(deadCarrier::ci(0)).then(deadCarrier::last(0)).then(deadCarrier::check(1, 0))
    .then(deadCarrier::start(3)).then(deadCarrier::start(4))
    .then(deadCarrier::group(4, 3, true)).then(deadCarrier::group(4, 4, false)).then(deadCarrier::tell(4))
    .then(deadCarrier::ci(4)).then(deadCarrier::last(4)).then(deadCarrier::subReport(3)).then(deadCarrier::finish(3))
    .then(deadCarrier::closeIssue(2))
    .expect(deadCarrier::state.graph.interrupted.exists(x => x.unit == 6 and x.issue == 0 and x.merge == 2) and
      deadCarrier::state.mainSet == Set(31) and deadCarrier::state.head.get(6) == Set(61) and
      deadCarrier::noWorkflowProgress and deadCarrier::completion and deadCarrier::safe)

  // Restricted diagnostic: no later owner version is supplied here. Task 7 is real reserved continuation work,
  // but next-change-done still waits for interrupted task 5. The restored case below includes the Design's separate
  // R16 owner act with one explicit version and one original repair slot; it changes neither continuation gate.
  pure val INTERRUPTED_DEFECT_CASE = fixture("composition-interrupted-defect", interruptedDefectPlan, "approved",
    noBounds.with("defects", 1), Set()).with("composition", interruptedDefectInputs)
  import v44_cases(CASE = INTERRUPTED_DEFECT_CASE, FAULT = "") as mixedDefect from "./v44_cases"
  run unaffectedDefectBesideInterruptedTaskRemainsACompletionFindingTest = mixedDefect::init
    .then(mixedDefect::start(0)).then(mixedDefect::start(1))
    .then(mixedDefect::group(1, 0, true)).then(mixedDefect::group(1, 1, false)).then(mixedDefect::manualClose)
    .then(mixedDefect::tell(1)).then(mixedDefect::ci(1)).then(mixedDefect::last(1))
    .then(mixedDefect::subReport(0)).then(mixedDefect::ci(0)).then(mixedDefect::last(0)).then(mixedDefect::check(1, 0))
    .then(mixedDefect::start(3)).then(mixedDefect::start(4))
    .then(mixedDefect::group(4, 3, true)).then(mixedDefect::group(4, 4, false)).then(mixedDefect::tell(4))
    .then(mixedDefect::ci(4)).then(mixedDefect::last(4)).then(mixedDefect::subReport(3)).then(mixedDefect::finish(3))
    .then(mixedDefect::closeIssue(2))
    .then(mixedDefect::start(6)).then(mixedDefect::group(6, 6, true)).then(mixedDefect::group(6, 7, false))
    .then(mixedDefect::tell(6)).then(mixedDefect::finish(6))
    .expect(mixedDefect::phaseOf(5) == "wait" and mixedDefect::phaseOf(6) == "done" and
      mixedDefect::state.mainSet == Set(31, 61) and mixedDefect::continuation(3, 0) == 7 and
      mixedDefect::state.graph.issueOf.get(7) == 3 and not(mixedDefect::state.present.contains(7)) and mixedDefect::safe)
    .then(mixedDefect::reportDefect(6)).then(mixedDefect::endRetro(6, false))
    .expect(mixedDefect::waitingDefects.exists(d => d.kind == "role" and d.issue == 3 and d.task == 6) and
      mixedDefect::state.graph.interrupted == SCOPED_INTERRUPTED and
      not(mixedDefect::canContinue(3)) and not(mixedDefect::canEndMerger(6)) and not(mixedDefect::canCloseIssue(3)) and
      mixedDefect::noWorkflowProgress and not(mixedDefect::completion) and mixedDefect::noSilentStuck and
      mixedDefect::viol == Set())

  import v44_cases(CASE = named("composition-interruption-defect"), FAULT = "") as ownerRepair from "./v44_cases"
  // The report stays waiting on its original interrupted execution; ordinary close and continuation stay blocked.
  action interruptedChildRoleDefect(t) = ownerRepair::mixedDefectBeforeReport
    .then(ownerRepair::reportDefect(t)).then(ownerRepair::endRetro(6, false))
    .expect(ownerRepair::state.left.versions == 1 and ownerRepair::state.left.defects == 0 and
      ownerRepair::state.mainSet == Set(31, 61) and ownerRepair::state.notices.contains((t, "told")) and
      ownerRepair::waitingDefects.exists(d => d.id == 0 and d.task == t and d.issue == 1 and d.kind == "role") and
      ownerRepair::state.graph.manager.get(1) == 7 and ownerRepair::state.versions[1].owner == 9 and
      ownerRepair::state.graph.issueOf.get(8) == 3 and not(ownerRepair::canVersion) and
      not(ownerRepair::canInterruptVersion) and not(ownerRepair::canContinue(1)) and
      not(ownerRepair::canCloseIssue(1)) and not(ownerRepair::canCloseIssue(3)) and
      ownerRepair::phaseOf(5) == "wait" and ownerRepair::state.graph.interrupted == SCOPED_INTERRUPTED and
      ownerRepair::noWorkflowProgress and ownerRepair::completion and ownerRepair::noSilentStuck and
      ownerRepair::noLostWork and ownerRepair::externalInterruption and ownerRepair::viol == Set())

  run currentInterruptedViewRoleDefectWithinCompletionTest = interruptedChildRoleDefect(0)
  run currentInterruptedPartRoleDefectWithinCompletionTest = interruptedChildRoleDefect(1)

  // Counterfactual records isolate the exception's boundaries, not new reports or a wider defect budget.
  // These are predicate unit tests, NOT legal-bound mutant kills: a run-only relaxation is equivalent here.
  run interruptedRoleDefectOtherRunStillOwedTest = interruptedChildRoleDefect(0)
    .expect(not(ownerRepair::completionAt(ownerRepair::state.with("defects",
      ownerRepair::state.defects.map(d => d.with("runId", d.runId + 1))))))
  run interruptedProductionDefectStillOwedTest = interruptedChildRoleDefect(0)
    .expect(not(ownerRepair::completionAt(ownerRepair::state.with("defects",
      ownerRepair::state.defects.map(d => d.with("kind", "production"))))))
  run interruptedCheckDefectWithoutTaskStillOwedTest = interruptedChildRoleDefect(0)
    .expect(not(ownerRepair::completionAt(ownerRepair::state.with("defects",
      ownerRepair::state.defects.map(d => d.with("kind", "check").with("task", -1))))))
  run unaffectedRoleDefectBesideInterruptedRoleDefectStillOwedTest = interruptedChildRoleDefect(0)
    .expect(not(ownerRepair::completionAt(ownerRepair::state.with("defects",
      ownerRepair::state.defects.union(ownerRepair::state.defects.map(d =>
        d.with("id", 1).with("issue", 3).with("task", 6).with("runId", ownerRepair::state.graph.runs.get(6))))))))

  import v44_cases(CASE = named("composition-interruption-defect-route"), FAULT = "") as routeRepair from "./v44_cases"
  run repairedRouteRestoresRoleDefectObligationUntilRealRepairTest = routeRepair::interruptedRoleDefectBeforeRoute
    .expect(routeRepair::state.graph.interrupted == CHILD_INTERRUPTED and routeRepair::defectExcluded(1, 0) and
      routeRepair::waitingDefects.exists(d => d.id == 0 and d.task == 0 and d.runId == 0 and d.kind == "role") and
      routeRepair::state.notices.contains((0, "told")) and routeRepair::state.left.versions == 1 and
      routeRepair::versionRefusals == Set() and routeRepair::canVersion and routeRepair::safe)
    .then({
      nondet before = Set(routeRepair::state).oneOf()
      routeRepair::version
        .expect(routeRepair::state.graph.interrupted == Set() and not(routeRepair::defectExcluded(1, 0)) and
          routeRepair::state.defects == before.defects and routeRepair::waitingDefects == before.defects and
          routeRepair::state.present == before.present.union(Set(3)) and routeRepair::phaseOf(3) == "wait" and
          routeRepair::phaseOf(0) == "done" and routeRepair::phaseOf(1) == "done" and
          routeRepair::state.head == before.head and routeRepair::state.graph.runs == before.graph.runs and
          routeRepair::state.graph.needs == before.graph.needs and routeRepair::state.graph.parts == before.graph.parts and
          routeRepair::state.graph.acceptedRefs == before.graph.acceptedRefs and
          routeRepair::state.generation == before.generation and routeRepair::state.mainSet == Set() and
          routeRepair::state.left.versions == 0 and not(routeRepair::canCloseIssue(1)) and
          not(routeRepair::atCompletionEnd) and routeRepair::canStart(3) and routeRepair::safe)
        // The route repair really integrates the retained head, but it does not withdraw or repair the role report.
        .then(routeRepair::start(3)).then(routeRepair::group(3, 3, false)).then(routeRepair::finish(3))
        .expect(routeRepair::state.mainSet == Set(1) and routeRepair::state.defects == before.defects and
          not(routeRepair::defectExcluded(1, 0)) and not(routeRepair::canCloseIssue(1)) and
          not(routeRepair::atCompletionEnd) and routeRepair::canEndMerger(3) and routeRepair::safe)
        // All of this issue's original work and its integrator are now Done: its ordinary next change is lawful.
        .then(routeRepair::endMerger(3)).then(routeRepair::continueIssue(1))
        .expect(routeRepair::state.generation.get(1) == 1 and routeRepair::state.generation.get(0) == 0 and
          routeRepair::state.defects.exists(d => d.id == 0 and d.task == 0 and d.runId == 0 and
            d.kind == "role" and d.state == "next" and d.at == 0 and
            d.work.get(routeRepair::continuation(1, 0)) == 0) and
          routeRepair::phaseOf(routeRepair::continuation(1, 0)) == "wait" and
          routeRepair::state.merges.get(routeRepair::continuation(1, 0)) == 0 and
          not(routeRepair::atCompletionEnd) and routeRepair::safe)
        .then(routeRepair::runDefaultContinuation(1)).then(routeRepair::closeIssue(1))
        .expect(routeRepair::closed(1) and routeRepair::state.graph.interrupted == Set() and
          routeRepair::state.graph.closes.get(1) == ["automatic"] and routeRepair::state.mainSet.contains(1) and
          routeRepair::state.mainSet.size() == 2 and routeRepair::waitingDefects == Set() and
          routeRepair::state.defects.exists(d => d.id == 0 and d.task == 0 and d.runId == 0 and d.state == "next" and
            d.work.get(routeRepair::continuation(1, 0)) == 0) and
          routeRepair::state.merges.get(routeRepair::continuation(1, 0)) == 1 and
          routeRepair::state.graph.merged.exists(e => e.task == routeRepair::continuation(1, 0) and
            e.units.contains((routeRepair::continuation(1, 0), 0)) and e.added.size() == 1 and
            e.added.forall(c => routeRepair::state.info.implOf.get(e.task).contains(routeRepair::decodedStep(c)))) and
          routeRepair::state.graph.runs.get(0) == 0 and routeRepair::state.graph.runs.get(1) == 0 and
          routeRepair::state.head.get(0) == before.head.get(0) and routeRepair::state.head.get(1) == before.head.get(1) and
          routeRepair::atCompletionEnd and routeRepair::didOwnDefectRecovery and routeRepair::didDefectNotice and
          routeRepair::completion and routeRepair::noSilentStuck and
          routeRepair::noLostWork and routeRepair::externalInterruption and routeRepair::viol == Set() and routeRepair::safe)
    })

  import v44_cases(CASE = named("composition-interruption-own-defect"), FAULT = "") as heldDefect from "./v44_cases"
  run resumeFixtureChangesOnlyRecordedCreditTest = heldDefect::init.expect({
    val measured = named("composition-interruption-defect")
    val resumed = named("composition-interruption-own-defect")
    measured.composition.resumes == 0 and measured.composition.requests == Set() and
      resumed.composition.resumes == 1 and heldDefect::state.graph.resumesLeft == 1 and
      resumed.with("name", measured.name)
        .with("composition", resumed.composition.with("resumes", measured.composition.resumes)) == measured
  })
  run invalidRouteResumeKeepsOwnDefectExecutionTest = heldDefect::mixedOwnDefectWaiting
    .expect(heldDefect::state.graph.interrupted == SCOPED_INTERRUPTED and heldDefect::defectExcluded(1, 0) and
      heldDefect::state.notices.contains((0, "told")) and heldDefect::state.graph.resumesLeft == 1 and
      heldDefect::state.graph.requests == Set() and heldDefect::state.left.stops == 0 and heldDefect::safe)
    .then({
      nondet before = Set(heldDefect::state).oneOf()
      heldDefect::resume(1)
        .expect(heldDefect::state.with("graph", before.graph).with("measured", before.measured) == before and
          heldDefect::state.graph.with("resumesLeft", before.graph.resumesLeft) == before.graph and
          heldDefect::state.graph.resumesLeft == 0 and heldDefect::state.graph.runs.get(0) == 0 and
          heldDefect::state.graph.runs.get(1) == 0 and heldDefect::state.defects == before.defects and
          heldDefect::waitingDefects.exists(d => d.id == 0 and d.kind == "role" and d.task == 0 and d.runId == 0) and
          heldDefect::state.graph.interrupted == SCOPED_INTERRUPTED and heldDefect::defectExcluded(1, 0) and
          not(heldDefect::canCloseIssue(1)) and not(heldDefect::canContinue(1)) and not(heldDefect::canVersion) and
          heldDefect::noWorkflowProgress and heldDefect::completion and heldDefect::noSilentStuck and
          heldDefect::defectNotice and heldDefect::noLostWork and heldDefect::externalInterruption and heldDefect::safe)
    })
  // Reuse the existing interruption-notice fault on the own-defect state, without duplicating its catalog test.
  import v44_cases(CASE = named("composition-interruption-defect"), FAULT = "interruption-notice") as noHeldNotice
    from "./v44_cases"
  run ownDefectStillNeedsInterruptionNoticeControlTest = noHeldNotice::mixedOwnDefectWaiting
    .expect(noHeldNotice::state.graph.interrupted == SCOPED_INTERRUPTED and
      noHeldNotice::state.graph.interruptNotices == Set() and noHeldNotice::state.notices.contains((0, "told")) and
      noHeldNotice::defectNotice and noHeldNotice::noWorkflowProgress and not(noHeldNotice::noSilentStuck))

  // An independent positive notice witness: this role report has no interruption notice to substitute for it.
  import v44_cases(CASE = named("defect-returned"), FAULT = "") as plainDefectNotice from "./v44_cases"
  run roleDefectNoticeHasIndependentPositiveWitnessTest = plainDefectNotice::mergedIndependent
    .then(plainDefectNotice::reportDefect(0))
    .expect(plainDefectNotice::state.graph.interruptNotices == Set() and
      plainDefectNotice::waitingDefects.exists(d => d.kind == "role" and d.task == 0 and d.by == "role") and
      plainDefectNotice::state.notices.contains((0, "told")) and plainDefectNotice::didDefectNotice and
      plainDefectNotice::state.graph.defectNotices.contains({ defect: 0, to: 0 }) and
      plainDefectNotice::defectNotice and plainDefectNotice::safe)

  run requiredOwnerRepairWaitsForItsNoticedCauseTest = ownerRepair::init.then(ownerRepair::start(0))
    .expect(ownerRepair::state.left.versions == 1 and ownerRepair::state.versions.length() == 2 and
      ownerRepair::state.versions[1] == defectRepairProposal and ownerRepair::waitingDefects == Set() and
      ownerRepair::versionRefusals.contains("version-withdrawal") and not(ownerRepair::canVersion) and
      not(ownerRepair::versionEnabled) and not(ownerRepair::canInterruptVersion) and
      not(ownerRepair::state.present.contains(8)) and ownerRepair::safe)

  run noticedOwnerAddsOriginalRepairWithoutResumingInterruptedTaskTest = ownerRepair::mixedDefectWaiting
    .expect(ownerRepair::state.left.versions == 1 and ownerRepair::state.mainSet == Set(31, 61) and
      ownerRepair::state.notices.contains((6, "told")) and ownerRepair::state.defects.size() == 1 and
      ownerRepair::waitingDefects.exists(d => d.id == 0 and d.kind == "role" and d.issue == 3 and d.task == 6) and
      ownerRepair::state.graph.interrupted == SCOPED_INTERRUPTED and ownerRepair::phaseOf(5) == "wait" and
      ownerRepair::state.graph.issueOf.get(8) == 3 and ownerRepair::state.graph.manager.get(3) == 9 and
      ownerRepair::state.graph.fence.get(3) == 0 and ownerRepair::state.graph.input.sources.get(8) == 3 and
      ownerRepair::state.slots.tasks.keys().exclude(taskIds(interruptedDefectPlan)).contains(8) and
      defectRepairPlan.tasks.get(8).needs == Set() and defectRepairPlan.tasks.get(8).merges and
      ownerRepair::continuation(3, 0) == 7 and not(ownerRepair::state.present.contains(7)) and
      not(ownerRepair::state.present.contains(8)) and ownerRepair::versionRefusals == Set() and
      ownerRepair::canVersion and ownerRepair::versionEnabled and not(ownerRepair::canVersionWithoutNotices) and
      not(ownerRepair::canInterruptVersion) and not(ownerRepair::canContinue(3)) and
      not(ownerRepair::canEndMerger(6)) and not(ownerRepair::atCompletionEnd) and ownerRepair::safe)
    .then({
      nondet before = Set(ownerRepair::state).oneOf()
      ownerRepair::version
        .expect(ownerRepair::state.left.versions == 0 and ownerRepair::state.versions[0] == defectRepairProposal and
          not(ownerRepair::state.notices.contains((9, "version-refused"))) and
          ownerRepair::state.present == before.present.union(Set(8)) and ownerRepair::phaseOf(8) == "wait" and
          ownerRepair::state.defects == before.defects.map(d => if (d.id == 0)
            d.with("state", "taken").with("at", 8) else d) and ownerRepair::waitingDefects == Set() and
          ownerRepair::state.graph.runs == before.graph.runs and ownerRepair::state.generation == before.generation and
          ownerRepair::state.phase == before.phase and ownerRepair::state.pos == before.pos and
          ownerRepair::state.head == before.head and ownerRepair::state.writes == before.writes and
          ownerRepair::state.restarted == before.restarted and ownerRepair::state.passes == before.passes and
          ownerRepair::state.graph.acceptedRefs == before.graph.acceptedRefs and
          ownerRepair::state.graph.dispositions == before.graph.dispositions and
          ownerRepair::state.graph.interrupted == before.graph.interrupted and
          ownerRepair::state.graph.interruptNotices == before.graph.interruptNotices and
          ownerRepair::state.closed == before.closed and ownerRepair::state.graph.closes == before.graph.closes and
          ownerRepair::state.graph.input.nextWork == before.graph.input.nextWork and
          ownerRepair::continuation(3, 0) == 7 and not(ownerRepair::state.present.contains(7)) and
          not(ownerRepair::state.graph.interrupted.exists(x => x.unit == 8)) and
          ownerRepair::state.merges.get(8) == 0 and ownerRepair::state.writes.get(10) == 0 and
          ownerRepair::state.ci.get(8) == "none" and ownerRepair::canStart(8) and
          not(ownerRepair::atCompletionEnd) and not(ownerRepair::canCloseIssue(3)) and ownerRepair::safe)
        .then(ownerRepair::start(8)).then(ownerRepair::group(8, 10, true)).then(ownerRepair::group(8, 11, false))
        .then(ownerRepair::tell(8)).then(ownerRepair::finish(8))
        .expect(ownerRepair::phaseOf(8) == "done" and ownerRepair::state.writes.get(10) == 1 and
          ownerRepair::state.mainSet == before.mainSet.union(Set(101)) and ownerRepair::state.merges.get(8) == 1 and
          ownerRepair::state.graph.merged.exclude(before.graph.merged).map(e => e.task) == Set(8) and
          ownerRepair::state.graph.merged.exclude(before.graph.merged).exists(e =>
            e.task == 8 and e.runId == 0 and e.added == Set(101) and e.head.contains(101) and
            e.units.contains((8, 0)) and not(e.units.contains((5, before.graph.runs.get(5))))) and
          ownerRepair::state.defects == before.defects.map(d => if (d.id == 0)
            d.with("state", "taken").with("at", 8) else d) and ownerRepair::waitingDefects == Set() and
          before.present.forall(t => ownerRepair::state.phase.get(t) == before.phase.get(t) and
            ownerRepair::state.pos.get(t) == before.pos.get(t) and ownerRepair::state.head.get(t) == before.head.get(t) and
            ownerRepair::state.startHead.get(t) == before.startHead.get(t) and
            ownerRepair::state.base.get(t) == before.base.get(t) and
            ownerRepair::state.merges.get(t) == before.merges.get(t) and
            ownerRepair::state.retros.get(t) == before.retros.get(t) and
            ownerRepair::state.graph.needs.get(t) == before.graph.needs.get(t) and
            ownerRepair::state.graph.parts.get(t) == before.graph.parts.get(t)) and
          before.graph.definition.tasks.keys().forall(t =>
            ownerRepair::state.graph.definition.tasks.get(t) == before.graph.definition.tasks.get(t)) and
          before.graph.definition.steps.keys().forall(s =>
            ownerRepair::state.graph.definition.steps.get(s) == before.graph.definition.steps.get(s)) and
          ownerRepair::state.graph.runs == before.graph.runs and ownerRepair::state.generation == before.generation and
          ownerRepair::state.graph.history == before.graph.history and ownerRepair::state.restarted == before.restarted and
          before.passes.subseteq(ownerRepair::state.passes) and
          ownerRepair::state.graph.input.nextWork == before.graph.input.nextWork and
          ownerRepair::continuation(3, 0) == 7 and not(ownerRepair::state.present.contains(7)) and
          ownerRepair::state.graph.acceptedRefs == before.graph.acceptedRefs and
          ownerRepair::phaseOf(5) == "wait" and ownerRepair::state.present.contains(5) and
          ownerRepair::state.graph.interrupted == before.graph.interrupted and
          ownerRepair::state.graph.interruptNotices == before.graph.interruptNotices and
          ownerRepair::state.closed == before.closed and ownerRepair::state.graph.closes == before.graph.closes and
          not(ownerRepair::closed(3)) and not(ownerRepair::canCloseIssue(3)) and not(ownerRepair::canContinue(3)) and
          not(ownerRepair::canEndMerger(6)) and not(ownerRepair::didNextChange) and
          not(ownerRepair::didInterruptionRecovery) and ownerRepair::state.generation.get(3) == 0 and
          ownerRepair::atCompletionEnd and ownerRepair::completion and ownerRepair::noSilentStuck and
          ownerRepair::noLostWork and ownerRepair::viol == Set() and ownerRepair::safe)
    })

  // A tree can leave by automatic close too. This close is reached legally: all selected work has actually merged
  // and the child's agreed check has its own pass. The still-open labelled child is handed over without a new run.
  pure val AUTOMATIC_HANDOVER_CASE = named("composition-labelled-handover")
    .with("bounds", noBounds).with("proposals", [])
  import v44_cases(CASE = AUTOMATIC_HANDOVER_CASE, FAULT = "") as automaticTree from "./v44_cases"
  run labelledChildOfAutomaticallyClosedTreeIsHandedOverTest = automaticTree::readyParent
    .then(automaticTree::check(1, 0)).then(automaticTree::close)
    .expect(automaticTree::closed(0) and not(automaticTree::closed(1)) and
      automaticTree::state.graph.closes.get(0) == ["automatic"] and automaticTree::state.mainSet == Set(1) and
      automaticTree::state.graph.interrupted == Set() and automaticTree::safe)
    .then({
      nondet before = Set(automaticTree::state).oneOf()
      automaticTree::handOver(1).expect(automaticTree::state.graph.containment.get(1) == -1 and
        automaticTree::state.with("graph", before.graph).with("measured", before.measured) == before and
        automaticTree::state.graph.with("containment", before.graph.containment) == before.graph and automaticTree::safe)
    })
    .then(automaticTree::closeIssue(1)).expect(automaticTree::closed(1) and automaticTree::safe)

  // Earlier closes carry their actual source cause. An earlier personal close is diagnosed at init and still
  // interrupts delivery after handover; it is not counted as a new close action of this run.
  pure val HISTORICAL_PERSON_CASE = AUTOMATIC_HANDOVER_CASE.with("composition",
    labelledInputs.with("personClose", false).with("initialClosed", Map(0 -> "person")))
  import v44_cases(CASE = HISTORICAL_PERSON_CASE, FAULT = "") as historicalPerson from "./v44_cases"
  run historicalPersonalCloseRetainsItsInterruptionCauseTest = historicalPerson::init
    .expect(historicalPerson::state.graph.closes.get(0) == ["person"] and not(historicalPerson::didManualClose) and
      historicalPerson::state.graph.interrupted == CHILD_INTERRUPTED and CHILD_INTERRUPTED.forall(x =>
        historicalPerson::state.graph.interruptNotices.contains({ to: 7, unit: x.unit, issue: x.issue, merge: x.merge })) and
      historicalPerson::safe)
    .then(historicalPerson::handOver(1))
    .expect(historicalPerson::state.graph.containment.get(1) == -1 and
      historicalPerson::state.graph.definition == readinessPlan and historicalPerson::state.graph.runs.get(0) == 0 and
      historicalPerson::state.graph.runs.get(1) == 0 and historicalPerson::state.graph.interrupted == CHILD_INTERRUPTED)
    .then(historicalPerson::start(0)).then(historicalPerson::start(1))
    .then(historicalPerson::group(1, 0, true)).then(historicalPerson::group(1, 1, false)).then(historicalPerson::tell(1))
    .then(historicalPerson::ci(1)).then(historicalPerson::last(1)).then(historicalPerson::subReport(0))
    .then(historicalPerson::ci(0)).then(historicalPerson::last(0)).then(historicalPerson::check(1, 0))
    .expect(historicalPerson::state.graph.interrupted == CHILD_INTERRUPTED and historicalPerson::noWorkflowProgress and
      historicalPerson::state.mainSet == Set() and not(historicalPerson::closed(1)) and historicalPerson::safe)

  pure val HISTORICAL_AUTOMATIC_CASE = AUTOMATIC_HANDOVER_CASE.with("composition",
    labelledInputs.with("personClose", false).with("initialClosed", Map(0 -> "automatic")))
  import v44_cases(CASE = HISTORICAL_AUTOMATIC_CASE, FAULT = "") as historicalAutomatic from "./v44_cases"
  run historicalNonpersonalCloseIsNotAPersonalInterruptionTest = historicalAutomatic::init
    .expect(historicalAutomatic::state.graph.closes.get(0) == ["automatic"] and
      historicalAutomatic::state.graph.interrupted == Set() and
      historicalAutomatic::state.graph.interruptNotices == Set() and
      not(historicalAutomatic::didManualClose) and historicalAutomatic::safe)
    .then(historicalAutomatic::handOver(1))
    .expect(historicalAutomatic::state.graph.containment.get(1) == -1 and
      historicalAutomatic::state.graph.definition == readinessPlan and
      historicalAutomatic::state.graph.runs.get(1) == 0 and
      historicalAutomatic::state.graph.interrupted == Set() and historicalAutomatic::safe)
}
