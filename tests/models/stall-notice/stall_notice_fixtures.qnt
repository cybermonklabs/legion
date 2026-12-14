// -*- mode: Bluespec; -*-
/// Shared finite fixtures. Inactive issues start done, closed, with no events or sessions.
module stall_notice_fixtures {
  pure val defaultLine = List("implementing", "testing", "reviewing", "accepting", "retro", "merging")
  pure val plannerFirst = List("planning", "implementing", "testing", "reviewing", "accepting", "retro", "merging")
  pure val plannerLast = List("implementing", "testing", "reviewing", "accepting", "planning", "retro", "merging")
  pure val allPhases = Set("admitted", "awaiting_children", "planning", "implementing", "testing", "reviewing", "accepting", "retro", "merging")
  // The members of phase.All an issue with an open pull request can stand in, as the model names
  // them: allPhases, the root's wait on a person, and a deployment-defined step. The README names
  // why verifying, done and held are not standing phases of their own.
  pure val censusPhases = allPhases.union(Set("awaiting_person", "step"))
  // A deployment's roles checker and linter run as two serial steps after the implementer. Both
  // stand in phase step; the model names the linter's place "step:linter" so the notice can
  // follow the running step's role, as conflictStepLeft does.
  pure val stepLine = List("implementing", "step", "step:linter", "accepting", "retro", "merging")
  pure val required = Set({ unread: false, strict: false, required: true })
  pure val allRules = Set(
    { unread: false, strict: false, required: false },
    { unread: false, strict: false, required: true },
    { unread: false, strict: true, required: false },
    { unread: false, strict: true, required: true },
    { unread: true, strict: false, required: false },
    { unread: true, strict: false, required: true },
    { unread: true, strict: true, required: false },
    { unread: true, strict: true, required: true }
  )
  pure val baseScenarios = Set(
    // Every standing phase of the census on the default steps, each rules combination, held and not held.
    { issues: Set("A"), line: defaultLine, held: Set(false, true), redeliver: false, maxInflight: 2, phases: censusPhases.exclude(Set("step")), rules: allRules, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } },
    // Both serial deployment-defined steps, each rules combination; the checker's pass moves the notice to the linter.
    { issues: Set("A"), line: stepLine, held: Set(false, true), redeliver: false, maxInflight: 2, phases: Set("step", "step:linter"), rules: allRules, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 1 } },
    // A planner before the implementer; no merge-forward stands before implementing.
    { issues: Set("A"), line: plannerFirst, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("planning", "implementing"), rules: allRules, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 1 } },
    // A planner after the implementer and acceptance; acceptance is not final.
    { issues: Set("A"), line: plannerLast, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("accepting", "planning"), rules: allRules, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 1 } },
    // A base push makes a conflict in implementing; a lost/expired event leaves it unread.
    { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("implementing"), rules: required, conflicts: Set(false), limits: { head: 0, base: 1, lost: 1, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } },
    // Two base pushes, each duplicated, may arrive in either order.
    { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: true, maxInflight: 2, phases: Set("testing"), rules: required, conflicts: Set(true), limits: { head: 0, base: 2, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } },
    // Restart between reads.
    { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("testing"), rules: required, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 1, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } },
    // Two inflight answers, including an older clean answer.
    { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("testing"), rules: required, conflicts: Set(false), limits: { head: 0, base: 1, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } },
    // Two conflicting heads, with duplicated/reordered synchronize deliveries.
    { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: true, maxInflight: 2, phases: Set("testing"), rules: required, conflicts: Set(true), limits: { head: 1, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } },
    // A transient rules-read failure in each applicable phase.
    { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: allPhases, rules: allRules, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 1, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } },
    // Entry withdraws an implementer ask; entry to merging asks the merger.
    { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("implementing", "retro"), rules: required, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 1 } },
    // An undelivered notice follows the owner, or replays at a later launch.
    { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("testing"), rules: required, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 1, close: 0, crash: 1, holds: 0, adv: 1 } },
    // Enter and leave an issue hold while its standing owner keeps the conflict.
    { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("testing"), rules: required, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 2, adv: 0 } },
  )
  // Every standing phase, base rule and held/unheld standing owner.
  pure val deepStanding = { issues: Set("A"), line: defaultLine, held: Set(false, true), redeliver: false, maxInflight: 2, phases: censusPhases.exclude(Set("step")), rules: allRules, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } }
  // A planner before implementing.
  pure val deepPlannerBefore = { issues: Set("A"), line: plannerFirst, held: Set(false), redeliver: false, maxInflight: 2, phases: allPhases, rules: allRules, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } }
  // A planner after implementing and acceptance.
  pure val deepPlannerAfter = { issues: Set("A"), line: plannerLast, held: Set(false), redeliver: false, maxInflight: 2, phases: allPhases, rules: allRules, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } }
  // Every base rule, with one failed rules read.
  pure val deepRulesFailure = { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: allPhases, rules: allRules, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 1, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } }
  // Three heads, including two synchronize events that may arrive late.
  pure val deepHeads = { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("testing"), rules: required, conflicts: Set(true), limits: { head: 2, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } }
  // Three base pushes on the same head.
  pure val deepBaseLife = { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("testing"), rules: required, conflicts: Set(true), limits: { head: 0, base: 3, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } }
  // Two initially clean pull requests on one base, then a base push that can conflict either.
  pure val deepTwoIssues = { issues: Set("A", "B"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 1, phases: Set("testing"), rules: required, conflicts: Set(false), limits: { head: 0, base: 1, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } }
  // A synchronize is delivered twice, in either order with older deliveries.
  pure val deepDuplicateHead = { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: true, maxInflight: 2, phases: Set("testing"), rules: required, conflicts: Set(true), limits: { head: 1, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } }
  // A base push is delivered twice.
  pure val deepDuplicateBase = { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: true, maxInflight: 2, phases: Set("testing"), rules: required, conflicts: Set(true), limits: { head: 0, base: 1, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } }
  // Two different base pushes are delivered in either order.
  pure val deepLateBase = { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("testing"), rules: required, conflicts: Set(true), limits: { head: 0, base: 2, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } }
  // A lost or expired base event can leave a new implementing conflict unread.
  pure val deepLostBase = { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("implementing"), rules: required, conflicts: Set(false), limits: { head: 0, base: 1, lost: 1, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } }
  // Restart while a read or confirmation is pending.
  pure val deepRestart = { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("testing"), rules: required, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 1, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } }
  // An older clean answer may arrive behind the conflict from one base push.
  pure val deepLateRead = { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("testing"), rules: required, conflicts: Set(false), limits: { head: 0, base: 1, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } }
  // A session ends, then a new launch may receive the notice.
  pure val deepSessions = { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("testing"), rules: required, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 2, holds: 0, adv: 0 } }
  // An undelivered implementing notice follows the forward handoff to testing.
  pure val deepForwardNotice = { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("implementing"), rules: Set({ unread: false, strict: false, required: false }), conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 1 } }
  // An undelivered testing notice follows the return to implementing.
  pure val deepBackwardNotice = { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("testing"), rules: Set({ unread: false, strict: false, required: false }), conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 1, close: 0, crash: 0, holds: 0, adv: 0 } }
  // Entry to testing withdraws the implementer ask.
  pure val deepWithdrawAsk = { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("implementing"), rules: required, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 1 } }
  // Entry to merging asks the merger.
  pure val deepMergerEntry = { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("retro"), rules: required, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 1 } }
  // One close and reopen preserve the head notice receipt.
  pure val deepReopen = { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("testing"), rules: required, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 1, crash: 0, holds: 0, adv: 0 } }
  // Enter and leave an issue hold without changing its standing owner.
  pure val deepHold = { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("testing"), rules: required, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 2, adv: 0 } }
  // The post-review hold tells reviewing's owner; the implementer's ask cannot substitute for it.
  pure val liveReview = { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 1, phases: Set("reviewing"), rules: required, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } }
  // Each missing owner path keeps one stable head, one read in flight and no environment moves.
  pure val liveOtherOwners = { issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 1, phases: Set("admitted", "awaiting_person", "awaiting_children", "accepting", "retro", "merging"), rules: required, conflicts: Set(true), limits: { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } }
  pure val livePlannerBefore = { ...liveOtherOwners, line: plannerFirst, phases: Set("planning", "accepting") }
  pure val livePlannerAfter = { ...liveOtherOwners, line: plannerLast, phases: Set("planning", "accepting") }
  pure val liveStep = { ...liveOtherOwners, line: stepLine, phases: Set("step") }
  // A clean head in merging whose one base push may conflict it: merging's one read can answer
  // `unknown` before GitHub computes the conflict.
  pure val liveMergingBase = { ...liveOtherOwners, phases: Set("merging"), conflicts: Set(false), limits: { ...liveOtherOwners.limits, base: 1 } }
  pure val liveOwnerPaths = Set(liveOtherOwners, livePlannerBefore, livePlannerAfter, liveStep, liveMergingBase)
  // CI checks a replacement head; the larger deep head case keeps two answers.
  pure val ciLiveHeads = { ...deepHeads, maxInflight: 1, limits: { ...deepHeads.limits, head: 1 } }
  pure val ciLiveScenarios = Set(deepLostBase, ciLiveHeads, liveReview,
    { ...deepSessions, limits: { ...deepSessions.limits, crash: 1 } }).union(liveOwnerPaths)
  pure val deepLiveScenarios = ciLiveScenarios.union(Set(deepSessions, deepHeads, deepTwoIssues))
  pure val deepScenarios = baseScenarios.union(Set(
    deepStanding,
    deepPlannerBefore,
    deepPlannerAfter,
    deepRulesFailure,
    deepHeads,
    deepBaseLife,
    deepTwoIssues,
    deepDuplicateHead,
    deepDuplicateBase,
    deepLateBase,
    deepLostBase,
    deepRestart,
    deepLateRead,
    deepSessions,
    deepForwardNotice,
    deepBackwardNotice,
    deepWithdrawAsk,
    deepMergerEntry,
    deepReopen,
    deepHold,
  ))
  pure val simScenarios = baseScenarios.union(Set({ issues: Set("A", "B", "C", "D", "E", "F"), line: defaultLine, held: Set(false, true), redeliver: true, maxInflight: 2, phases: allPhases, rules: allRules, conflicts: Set(true, false), limits: { head: 3, base: 30, lost: 1, restarts: 1, ruleFails: 2, back: 2, close: 1, crash: 2, holds: 4, adv: 99 } }))
}
