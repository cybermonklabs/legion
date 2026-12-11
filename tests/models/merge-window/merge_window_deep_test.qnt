/// Regressions of `merge_window_deep`'s two candidate inductive invariants (README, "Induction predicate and finite
/// carriers"). Each case evaluates `strengthened`, `holdersSound` or `verdictSound` of that module on a concrete state of
/// its instance: a candidate keeps each reachable state named here and refuses each unreachable state that breaks its
/// proof. No case is a proof: the Apalache rows check each candidate's start, its step and its implications.
/// A module's own instance is not visible to a module that imports it, so this module imports `merge_window` again
/// with the deep module's requests and heads: a state on other requests or heads is no state of that instance.
module merge_window_deep_test {
  import merge_window_deep as D from "./merge_window_deep"
  import merge_window(PRS = Set(1, 2, 4), HEADS = Set(1, 2, 3, 4, 5, 6)) as W from "./merge_window"

  // The deep module's start, at transition counter 0.
  pure val start: W::State = W::startState(W::initialFacts, List())
  // What `readGap` writes: both read ages advance by one.
  pure def afterGap(s: W::State): W::State = {
    val f = { ...s.facts, readAge: s.facts.readAge + 1 }
    val r = { ...s.recorded, readAge: s.recorded.readAge + 1 }
    { ...W::record(W::touched(s, "gap"), f, r, true), tailPending: s.tailPending and not(W::givesWay(f)) }
  }
  // What `reconcile` writes: its complete read sets both read ages to 0.
  pure def afterReconcile(s: W::State): W::State = {
    val f = W::readGitHub(s.facts)
    { ...s, facts: f, recorded: f, pending: W::PRS, lastExit: W::emptyExit }
  }

  // ## The two read ages move together
  //
  // The start sets the actual and the recorded read age to 0, `readGap` advances both, the reconcile sets both to 0,
  // and no other step writes either. A state whose recorded age is ahead of the actual one is unreachable: `readGap`,
  // whose guard reads the actual age alone, takes it to a recorded age outside READ_AGES.
  pure val agesApart: W::State = { ...start, recorded: { ...start.recorded, readAge: 2 } }
  run readAgesApartLeaveReadAgesTest = all {
    assert(agesApart.facts.readAge == 0 and agesApart.recorded.readAge == 2 and agesApart.counts.get("gap") == 0),
    assert(agesApart.counts.get("gap") <= W::READ_GAP and agesApart.facts.readAge <= W::READ_GAP),
    assert(afterGap(agesApart).recorded.readAge == 3),
    assert(not(D::factsTyped(afterGap(agesApart).recorded))),
  }
  run strengthenedRefusesReadAgesApartTest = all { assert(not(D::strengthened(agesApart, 3))) }
  run holdersSoundRefusesReadAgesApartTest = all { assert(not(D::holdersSound(agesApart, 3))) }
  // The start, two read gaps and the reconcile after them: both candidates keep each of these states.
  run candidatesKeepTheReadGapsTest = {
    val oneGap = afterGap(start)
    val twoGaps = afterGap(oneGap)
    val read = afterReconcile(twoGaps)
    all {
      assert(oneGap.facts.readAge == 1 and oneGap.recorded.readAge == 1),
      assert(twoGaps.facts.readAge == 2 and twoGaps.recorded.readAge == 2 and W::givesWay(twoGaps.facts)),
      assert(twoGaps.counts.get("gap") == W::READ_GAP + 1),
      assert(read.facts.readAge == 0 and read.recorded.readAge == 0),
      assert(D::strengthened(start, 0)),
      assert(D::holdersSound(start, 0)),
      assert(D::strengthened(oneGap, 1)),
      assert(D::holdersSound(oneGap, 1)),
      assert(D::strengthened(twoGaps, 2)),
      assert(D::holdersSound(twoGaps, 2)),
      assert(D::strengthened(read, 3)),
      assert(D::holdersSound(read, 3)),
    }
  }

  // ## Unread reviews and unread checks are reasons a verdict names
  //
  // The state after `failedRead(2, kind, 1)` and the evaluator's pass after it, as the two actions write it: both
  // copies of the facts carry the failed read, and every post is that pass's (`postAll`), so head 2's post is current.
  // Request 2's readiness names the fact it could not read, and so does its verdict (`ownUnread`).
  pure def unreadPosted(kind: str): W::State = {
    val f = W::unreadIn(W::initialFacts, 2, kind, (2, 1))
    val read = W::record(W::touched(start, "unread"), f, f, true)
    { ...read, posted: W::postAll(f), pending: Set(), ownPush: Set(), wasHeld: W::heldMembers(W::postAll(f)) }
  }
  run unreadReviewsPostIsSoundTest = {
    val s = unreadPosted("reviews")
    val v = s.posted.get(2).verdict
    all {
      assert(W::current(s, 2)),
      assert(v.members.get(2) == W::verdict(2, "not-judged", Set(), Set("reviews"))),
      assert(D::verdictSound(s.facts, 2, v)),
      assert(D::holdersSound(s, 2)),
      assert(D::strengthened(s, 2)),
    }
  }
  run unreadChecksPostIsSoundTest = {
    val s = unreadPosted("checks")
    val v = s.posted.get(2).verdict
    all {
      assert(W::current(s, 2)),
      assert(v.members.get(2) == W::verdict(2, "not-judged", Set(), Set("checks"))),
      assert(D::verdictSound(s.facts, 2, v)),
      assert(D::holdersSound(s, 2)),
      assert(D::strengthened(s, 2)),
    }
  }

  // ## No race before the second transition
  //
  // Counter 0 is the start itself, and one transition from the start races no request: every post of the start is
  // current, so an entry that its posts admit passes on the facts too. A race takes two transitions (the saved race: a
  // lost entry, then an entry on a stale post), so a racing state at counter 2 or 3 stays in the candidate, which
  // `noRaceFromInductiveStart` reads to show that `inductiveInit` admits a state.
  pure val raced: W::State = { ...start, raceEntry: true }
  run strengthenedRefusesAnEarlyRaceTest = all {
    assert(not(D::strengthened(raced, 0))),
    assert(not(D::strengthened(raced, 1))),
  }
  run strengthenedRefusesAnotherStateAtCounterZeroTest = all { assert(not(D::strengthened(afterGap(start), 0))) }
  run strengthenedKeepsALaterRaceTest = all {
    assert(D::strengthened(raced, 2)),
    assert(D::strengthened(raced, 3)),
  }

  run candidatesKeepOptionalConfiguredCapTest = {
    val f = { ...W::initialFacts, queueCap: 1, windowRequired: false }
    val s = W::startState(f, List())
    all {
      assert(D::factsTyped(f)),
      assert(D::strengthened(s, 3) and D::holdersSound(s, 3)),
      assert(not(s.capStarted) and not(s.tailPending)),
      assert(W::enforcedCap(f) == 0),
    }
  }
  run candidatesKeepEnforcedInitialCapTest = {
    val f = { ...W::initialFacts, queueCap: 1 }
    val s = W::startState(f, List())
    all {
      assert(D::strengthened(s, 3) and D::holdersSound(s, 3)),
      assert(s.capStarted and not(s.tailPending)),
      assert(W::enforcedCap(f) == 1),
    }
  }
  run requiredWindowBudgetTest = all {
    assert(D::bookkeepingTyped({ ...start, counts: start.counts.set("window-required", W::WINDOW_REQUIRED_CHANGES) }, 3)),
    assert(not(D::bookkeepingTyped({ ...start, counts: start.counts.set("window-required", W::WINDOW_REQUIRED_CHANGES + 1) }, 3))),
  }
}
