/// The steps TestWindowCarryAgreesWithTheModel (model_carry_test.go) drives the merge window through, each one of the
/// merge-window model's actions (tests/models/merge-window/merge_window.qnt), which this module calls and does not
/// change: an approval at GitHub's head, a dismissal, a checks settlement, a push of a new head, a pass of the
/// evaluator, a read of GitHub, an entry to the merge queue and no step. A push is the model's
/// W::push(n, forward, resolved, nextHead, delivered): a forward merge of the base that resolved no conflict (forward,
/// not resolved), one that resolved a conflict (forward and resolved), or an own commit (not forward).
/// ownMerge also takes W::push with forward=false: the replay constructs a two-parent merge whose parents merge
/// cleanly but whose tree includes an own edit. Each step records itself in `taken`. Each state records `shown`:
/// the facts its posts were judged on and the readiness the model gives each pull request on them (readied), so the
/// replay holds the window's readiness to the model's own and computes none of it.
///
/// makerReview approves the current head as the account that makes the replay's merges. It takes W::approve:
/// approval carry needs no independent resolution read. `makers` records these approvals separately too, so the
/// replay compares their identities as well as the model's complete set of approved commits. No sampled run takes it.
///
/// The replay builds each head a trace creates as a real commit from the step that creates it, so a push goes to a
/// head no state names yet (fresh). A push and an entry to the merge queue are delivered: a lost push is repaired only
/// by the delivery reconcile's read of the pull request's head row, which the replay's harness does not drive, and
/// TestWindowSequenceAgreesWithTheModel drives a lost entry. A maker's review is delivered too.
/// A module starts at carryStart or resolvedStart (initAt) and runs SCRIPT in order (`scripted`), or samples
/// the original action vocabulary (`sampled`). Maker reviews and own edits inside clean merges are scripted.
module carryActions {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  // One step: kind names the model's action, n the pull request it takes, failed a checks result, delivered whether
  // GitHub's event reaches Dispatch, and forward, resolved and head a push's arguments.
  type Taken = { kind: str, n: int, failed: bool, delivered: bool, forward: bool, resolved: bool, head: int }
  const SCRIPT: List[Taken]

  // A pull request's readiness as the model gives it (W::readiness), with the basis it is ready on: its queue place
  // (queued), an approval at its head (head), or an approval carried across base merges (carried).
  // resolved is the subset of carried approvals whose suffix includes a conflict resolution, not a readiness barrier.
  type Readied = { ready: bool, unread: str, basis: str, carried: Set[int], resolved: Set[int] }
  // The facts a state's posts were judged on, and each pull request's readiness on them.
  type Shown = { facts: W::Facts, prs: int -> Readied }
  // Each pull request's approvals by carryMaker, at the commit each was given on: on GitHub (facts) and in Dispatch's
  // records (recorded), as the model keeps its own approvals. They are included in the model's approvals too.
  type Makers = { facts: int -> Set[int], recorded: int -> Set[int] }

  var taken: Taken
  var phase: int
  var shown: Shown
  var makers: Makers

  pure val started: Taken = { kind: "init", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 }
  pure val noMakers: Makers = { facts: W::PRS.mapBy(_ => Set()), recorded: W::PRS.mapBy(_ => Set()) }

  pure def readied(p: W::PullRequest): Readied = {
    val r = W::readiness(p)
    {
      ready: r.ready,
      unread: r.unread,
      basis: if (not(r.ready)) "" else if (p.queued) "queued" else if (p.approvals.contains(p.head)) "head" else "carried",
      carried: p.approvals.filter(c => c != p.head and p.carriedFrom.contains(c)),
      resolved: p.approvals.filter(c => c != p.head and p.carriedFrom.contains(c) and p.resolvedFrom.contains(c)),
    }
  }
  pure def shownAt(f: W::Facts): Shown = { facts: f, prs: W::PRS.mapBy(n => readied(f.prs.get(n))) }

  // The model's start, but for #3's issue (EXAMPLE-1), which is of #2's project at the board place below #2's, V
  // (sequence_actions.qnt, capturedStart): the window's code's rank and the model's order every pair of it alike, and no
  // step of this module changes a rank, so no known failure of the rank stands beside a readiness the replay compares.
  pure val carryStart: W::Facts = { ...W::initialFacts,
    prs: W::initialFacts.prs.setBy(3, p => { ...p, rank: { ...p.rank, project: "A", boardRank: "V" } }) }
  // carryStart with #2 at head 6, a forward merge of the base into its head 2 that resolved a conflict, its checks
  // passed there, and #4's head conflicting with head 6 alone (merge_window_test.qnt, resolvedHolderFacts).
  pure val resolvedStart: W::Facts = { ...carryStart, conflicts: Set((4, 6)),
    prs: carryStart.prs.setBy(2, p => { ...p, head: 6, factsHead: 6, checksHead: 6, carriedFrom: Set(2), resolvedFrom: Set(2) }) }

  // The start at facts f, with no step taken and no approval by carryMaker.
  action initAt(f: W::Facts): bool = all {
    W::state' = W::startState(f, List()), taken' = started, phase' = 0, shown' = shownAt(f), makers' = noMakers,
  }

  // Whether facts f name head h: as a pull request's head, the head its facts or its checks were read at, an approved
  // commit, a forward-merge ancestor or a commit a resolution separates from the head.
  pure def names(f: W::Facts, h: int): bool = W::PRS.exists(n => {
    val p = f.prs.get(n)
    or {
      p.head == h, p.factsHead == h, p.checksHead == h,
      p.approvals.contains(h), p.carriedFrom.contains(h), p.resolvedFrom.contains(h),
    }
  })
  // A head no state of the trace names yet: the commit a push to it creates is the replay's to build.
  def fresh(h: int): bool = not(names(W::state.facts, h)) and not(names(W::state.recorded, h))

  // A maker's first review is delivered while an evaluation is already owed.
  def makerReviewable(n: int): bool = and {
    makers.facts.get(n) == Set(), W::state.pending.size() > 0,
    W::state.facts.prs.get(n).status == "open",
  }
  // carryMaker's approvals after step t. Its review is its approval at #n's head, on GitHub and in Dispatch's records,
  // where it replaces any earlier approval of its, since GitHub keeps one standing opinion for each reviewer. A
  // dismissal takes back every approval of #n on GitHub, and in Dispatch's records where its event is delivered
  // (W::dismiss). A reconcile reads GitHub's approvals into Dispatch's records (W::reconcile). No other step changes
  // them: a push keeps the approvals of older heads, as the model's push does.
  def makersAfter(t: Taken): Makers =
    if (t.kind == "makerReview") {
      val at = Set(W::state.facts.prs.get(t.n).head)
      { facts: makers.facts.set(t.n, at), recorded: makers.recorded.set(t.n, at) }
    } else if (t.kind == "dismiss") {
      facts: makers.facts.set(t.n, Set()),
      recorded: if (t.delivered) makers.recorded.set(t.n, Set()) else makers.recorded,
    } else if (t.kind == "reconcile") { ...makers, recorded: makers.facts }
    else makers

  // The model's action t names, recorded in taken. Only an evaluation posts (merge_window.qnt, evaluateWith): on the
  // facts evaluationFacts gives, at each head a subject is at, so shown is the readiness on those facts after one and
  // stays as it was after any other step.
  action take(t: Taken): bool = all {
    taken' = t,
    shown' = if (t.kind == "evaluate") shownAt(W::evaluationFacts(W::state)) else shown,
    makers' = makersAfter(t),
    any {
      all { t.kind == "approve", W::approve(t.n, t.delivered) },
      all { t.kind == "dismiss", W::dismiss(t.n, t.delivered) },
      all { t.kind == "checks", W::checks(t.n, t.failed, t.delivered) },
      all { t.kind == "push", t.delivered, fresh(t.head), W::push(t.n, t.forward, t.resolved, t.head, t.delivered) },
      all { t.kind == "ownMerge", t.delivered, not(t.forward), not(t.resolved), fresh(t.head),
        W::push(t.n, false, false, t.head, t.delivered) },
      all { t.kind == "makerReview", t.delivered, makerReviewable(t.n), W::approve(t.n, true) },
      all { t.kind == "enter", t.delivered, W::enter(t.n, t.delivered) },
      all { t.kind == "evaluate", t.delivered, W::evaluate },
      all { t.kind == "reconcile", t.delivered, W::reconcile },
      all { t.kind == "idle", t.delivered, W::stutter },
    },
  }

  // The next step of SCRIPT.
  action scripted = all { phase < SCRIPT.length(), take(SCRIPT.nth(phase)), phase' = phase + 1 }

  // The original sampled vocabulary. An approval, a dismissal and a checks event are delivered or lost, as the
  // model's loss budget allows (merge_window.qnt, lossAllowed); a push goes to a fresh head. The directed scripts
  // additionally exercise makerReview and ownMerge without changing this sample's choices or seed.
  action sampled = {
    nondet delivered = Set(true, false).oneOf()
    all {
      phase' = phase,
      any {
        { nondet n = W::PRS.oneOf() take({ ...started, kind: "approve", n: n, delivered: delivered }) },
        { nondet n = W::PRS.oneOf() take({ ...started, kind: "dismiss", n: n, delivered: delivered }) },
        {
          nondet n = W::PRS.oneOf()
          nondet failed = Set(true, false).oneOf()
          take({ ...started, kind: "checks", n: n, failed: failed, delivered: delivered })
        },
        {
          nondet n = W::PRS.oneOf()
          nondet forward = Set(true, false).oneOf()
          nondet resolved = (if (forward) Set(true, false) else Set(false)).oneOf()
          nondet h = W::HEADS.oneOf()
          take({ ...started, kind: "push", n: n, forward: forward, resolved: resolved, head: h })
        },
        { nondet n = W::PRS.oneOf() take({ ...started, kind: "enter", n: n }) },
        take({ ...started, kind: "evaluate" }),
        take({ ...started, kind: "reconcile" }),
        take({ ...started, kind: "idle" }),
      },
    }
  }
}
