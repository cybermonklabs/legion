/// Real-effect cap/tail/read-gap replay vocabulary. Every transition calls the unchanged model action.
module capTailActions {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  type Taken = { kind: str, n: int, failed: bool, delivered: bool, result: str }
  const SCRIPT: List[Taken]
  var taken: Taken
  var phase: int
  pure val started: Taken = { kind: "init", n: 0, failed: false, delivered: true, result: "" }

  // Keep rank independent of the known rank gaps: one project, distinct board places,
  // no start prerequisites and no conflicts. All four requests start approved at their heads.
  pure val start: W::Facts = { ...W::initialFacts, conflicts: Set(),
    prs: W::initialFacts.prs.keys().mapBy(n => {
      val p = W::initialFacts.prs.get(n)
      { ...p, approvals: Set(n), rank: { ...p.rank, project: "A", priority: 1,
        boardRank: Map(1 -> "B", 2 -> "U", 3 -> "V", 4 -> "a").get(n) } }
    }) }
  pure val neverRead: W::Facts = { ...start, everRead: false }
  // #3 stays free at a full optional cap, while #4 is still held by #1's rank and queued stay.
  pure val optional: W::Facts = { ...start, windowRequired: false, conflicts: Set((4, 1)) }
  action initAt(f: W::Facts): bool = all {
    W::state' = W::startState(f, List()), taken' = started, phase' = 0,
  }
  action init = initAt(start)

  action take(t: Taken): bool = all {
    taken' = t,
    any {
      all { t.kind == "configureCap", W::configureCap(t.n) },
      all { t.kind == "changeWindowRequired", W::changeWindowRequired(t.n == 1) },
      all { t.kind == "readGap", W::readGap },
      all { t.kind == "removeTail", W::removeTail },
      all { t.kind == "build", W::build },
      all { t.kind == "groupResult", W::groupResult(t.n, t.result) },
      all { t.kind == "approve", W::approve(t.n, t.delivered) },
      all { t.kind == "checks", W::checks(t.n, t.failed, t.delivered) },
      all { t.kind == "enter", W::enter(t.n, t.delivered) },
      all { t.kind == "evaluate", W::evaluate },
      all { t.kind == "reconcile", W::reconcile },
      all { t.kind == "idle", W::stutter },
    },
  }
  action scripted = all { phase < SCRIPT.length(), take(SCRIPT.nth(phase)), phase' = phase + 1 }

  // Reads and delivered events remain real reconcile/refresh operations. A sampled queue
  // change runs only with a fresh complete read; readGap and reconcile still explore aging.
  action sampled = all {
    phase' = phase,
    any {
      { nondet n = W::CAPS.oneOf() take({ ...started, kind: "configureCap", n: n }) },
      { nondet required = Set(0, 1).oneOf() take({ ...started, kind: "changeWindowRequired", n: required }) },
      take({ ...started, kind: "readGap" }),
      all { W::state.facts.readAge == 0, take({ ...started, kind: "removeTail" }) },
      all { W::state.facts.readAge == 0, take({ ...started, kind: "build" }) },
      {
        nondet index = W::state.groups.indices().oneOf()
        nondet result = Set("passed", "failed", "timed-out").oneOf()
        all { W::state.facts.readAge == 0, take({ ...started, kind: "groupResult", n: index, result: result }) }
      },
      { nondet n = W::PRS.oneOf() take({ ...started, kind: "approve", n: n }) },
      {
        nondet n = W::PRS.oneOf()
        nondet failed = Set(true, false).oneOf()
        take({ ...started, kind: "checks", n: n, failed: failed })
      },
      { nondet n = W::PRS.oneOf()
        all { W::state.facts.readAge == 0, take({ ...started, kind: "enter", n: n }) } },
      take({ ...started, kind: "evaluate" }),
      take({ ...started, kind: "reconcile" }),
      take({ ...started, kind: "idle" }),
    },
  }
}
