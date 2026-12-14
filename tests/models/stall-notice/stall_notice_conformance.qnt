// -*- mode: Bluespec; -*-
module stall_notice_conformance {
  import stall_notice_fixtures.* from "./stall_notice_fixtures"
  pure val conformanceScenarios = Set({ issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: allPhases, rules: allRules, conflicts: Set(true, false), limits: { head: 2, base: 3, lost: 0, restarts: 1, ruleFails: 1, back: 1, close: 1, crash: 1, holds: 2, adv: 99 } })
  import stall_notice(
    ISSUES = Set("A"),
    LINE = defaultLine,
    SCENARIOS = conformanceScenarios,
    MAX_HEAD = 2,
    MAX_INFLIGHT = 2,
    MAIN_RULES = false,
    ALL_ROWS = true,
    INTERRUPTIONS = conformanceScenarios,
  ).* from "./stall_notice"
}

module stall_notice_conformance_sessions {
  import stall_notice_fixtures.* from "./stall_notice_fixtures"
  pure val conformanceSessionScenarios = Set({ issues: Set("A"), line: defaultLine, held: Set(false), redeliver: false, maxInflight: 2, phases: Set("testing", "reviewing", "retro", "merging"), rules: required, conflicts: Set(true), limits: { head: 2, base: 1, lost: 0, restarts: 0, ruleFails: 0, back: 1, close: 0, crash: 3, holds: 2, adv: 99 } })
  import stall_notice(
    ISSUES = Set("A"),
    LINE = defaultLine,
    SCENARIOS = conformanceSessionScenarios,
    MAX_HEAD = 2,
    MAX_INFLIGHT = 2,
    MAIN_RULES = false,
    ALL_ROWS = true,
    INTERRUPTIONS = conformanceSessionScenarios,
  ).* from "./stall_notice"
}
