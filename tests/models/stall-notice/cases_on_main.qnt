// -*- mode: Bluespec; -*-
/// #3924 (INFRA-1588), testing attempt 8, replayed under the old daemon policy.
/// Observed: head commits and earliest head-branch check-suite creation times, used as
/// push-time estimates below; main's #4243 mergedAt; phases from `dispatch steps --issue INFRA-1588`.
/// Sources: dispatch://INFRA-6565/artifact/real-conflict-cases-md
/// and the checks-red records in dispatch://INFRA-6559/spec
/// (09:58:48Z, 11:24:14Z, 12:53:49Z on 2026-11-28).
/// Reconstructed, not historical GitHub answers: `git merge-tree --write-tree --name-only`
/// against main at each event says heads 97d9bc53 / 9f54c4a4 conflict, 04decaa3 / 454cc7d5
/// are clean, and main's #4243 makes 454cc7d5 conflict. These are model heads 0..3.
/// Assumed: immediate webhook delivery and GitHub computation, every readApplied answer,
/// the exact first/second-read schedule (two 30-second ticks), successful rules reads,
/// the single required check `ci-ok`, tester launch/readiness, and no outbox delivery.
/// GitHub keeps no historical mergeable answers; these reads are a possible schedule,
/// not a recovered daemon trace. merge-tree and the CI-start signal disagree on 20 of
/// 403 pushes across the six researched PRs; neither establishes a past GitHub answer.
/// Omitted: earlier heads and head 2/3's CI; neither changes the assertions in this run.

module cases_on_main {
  // The rules of main at 824cea7ea76f, under which the run happened.
  import stall_notice(
    ISSUES = Set("A"),
    LINE = List("implementing", "testing", "reviewing", "accepting", "retro", "merging"),
    SCENARIOS = Set({ issues: Set("A"), line: List("implementing", "testing", "reviewing", "accepting", "retro", "merging"), held: Set(false), redeliver: false, maxInflight: 2, phases: Set("admitted", "implementing", "testing", "reviewing", "accepting", "retro", "merging"), rules: Set({ unread: false, strict: false, required: true }), conflicts: Set(true, false), limits: { head: 3, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } }),
    MAX_HEAD = 3,
    MAX_INFLIGHT = 1,
    MAIN_RULES = true,
    ALL_ROWS = true,
  ).* from "./stall_notice"

  pure val required: Rules = { unread: false, strict: false, required: true }

  /// Assumed read: GitHub has computed the reconstructed conflict state before answering.
  run readApplied: bool = compute("A").then(readWith("A", false)).then(applyRead("A", 0))
  /// Assumed second-read schedule: exactly a minute after the assumed first answer.
  run confirmed: bool = tick.then(tick).then(confirmRowWith("A", false, false)).then(applyRead("A", 0))

  /// Testing attempt 8 of INFRA-1588, 2026-11-28 09:48Z to 12:55Z.
  run attempt8: bool =
    initWith(Map("A" -> "implementing"), Map("A" -> true), required)
      // Head 97d9bc53: earliest suite 09:48:37Z; conflict reconstructed by merge-tree (head 0).
      .then(applyHeadEvent("A")).then(readApplied).then(confirmed)
      // Observed handoff 09:58:47Z. Tester launch and this handoff read/answer are assumed.
      .then(advance("A")).then(launchWith("A", TESTER)).then(readWith("A", false)).then(applyRead("A", 0))
      // Head 9f54c4a4: earliest suite 11:22:36Z; conflict reconstructed (head 1); reads assumed.
      .then(pushHeadWith("A", true, false)).then(applyHeadEvent("A")).then(readApplied).then(confirmed)
      // Heads 04decaa3 / 454cc7d5: suites 11:52:53Z / 12:13:35Z; reconstructed clean (2 / 3).
      .then(pushHeadWith("A", false, false)).then(applyHeadEvent("A")).then(readApplied)
      .then(pushHeadWith("A", false, false)).then(applyHeadEvent("A")).then(readApplied)
      // Observed main merge #4243 at 12:51:53Z; conflict reconstructed; reads assumed.
      .then(pushBaseWith(Map("A" -> true), false)).then(applyBaseEvent).then(readApplied).then(confirmed)
      // Observed tester failure and return to implementing at 12:55:25Z.
      .then(moveBack("A"))

  def rows(kind: str): Set[(str, int)] = outbox.filter(m => m.kind == kind).map(m => (m.role, m.head))

  /// With this assumed read schedule the old rules queue the three observed checks-red
  /// heads (0, 1, 3), plus holds and asks. This checks queueing, not historical deliveries.
  run attempt8OnMainTest =
    attempt8.expect(and {
      rows(CONFLICT_NOTICE) == Set((ARCHITECT, 0), (ARCHITECT, 1), (ARCHITECT, 3)),
      rows(HOLD) == Set((TESTER, 0), (TESTER, 1), (TESTER, 3)),
      rows(ASK) == Set((IMPLEMENTER, 0), (IMPLEMENTER, 1), (IMPLEMENTER, 3)),
      rows(NOTICE) == Set(),
      not(roundGoesOn),
    })
}
