/// The steps TestWindowSequenceAgreesWithTheModel and TestCapturedTraceIsAcceptedByTheModel
/// (model_sequence_test.go) drive the merge window through, each one of the merge-window model's
/// actions (tests/models/merge-window/merge_window.qnt), which this module calls and does not change.
/// Each step records itself in `taken`, so a trace says what the replay must drive: the action and its
/// arguments. Each state also records `rankControl`, the replay's rank control (merge_window.qnt, rankControlOf;
/// Verification v33, c-sequence): the model's verdicts under the window's code's rank until INFRA-6648's change to
/// CompareRank, and under the three rules between it and the model's, on the facts an evaluation of the state before
/// posts, and at the start on the start's facts.
/// A module that imports this one runs SCRIPT in order (`scripted`), or samples every step the replay drives
/// (`sampled`), a GitHub event delivered or lost as the model allows.
module windowActions {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  // One step: kind names the model's action, n the pull request it takes, failed a checks result,
  // delivered whether GitHub's event reaches Dispatch, and priority and board a new rank.
  type Taken = { kind: str, n: int, failed: bool, delivered: bool, priority: int, board: str }
  const SCRIPT: List[Taken]

  var taken: Taken
  var phase: int
  var rankControl: W::RankControl

  pure val started: Taken = { kind: "init", n: 0, failed: false, delivered: true, priority: 0, board: "" }

  action init = all { W::init, taken' = started, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }

  // The start of TestCapturedTraceIsAcceptedByTheModel's run, the strict reverse direction, which counts no known
  // failure of the rank: the model's start, but for #3's issue (EXAMPLE-1), which is of #2's project, at #2's priority
  // and at the board place below #2's, V. At the model's start #3 is of another project at #2's board place, U, where
  // the model orders the two by creation and the window's code ranks them equal, a known failure of the rank. Here the
  // code's rank and the model's order #3 below #2 alike, before INFRA-6648's change and after it: priority first,
  // then board rank within one project, the code's, gives every pair of the start the order the model's one board
  // order gives, and no issue blocks another.
  pure val capturedStart: W::Facts = { ...W::initialFacts,
    prs: W::initialFacts.prs.setBy(3, p => { ...p, rank: { ...p.rank, project: "A", boardRank: "V" } }) }
  // The start at facts f, with no step taken.
  action initAt(f: W::Facts): bool = all {
    W::state' = W::startState(f, List()), taken' = started, phase' = 0, rankControl' = W::rankControlAt(f),
  }

  // The model's action t names, recorded in taken, with the rank control of the posts an evaluation of the state
  // before would write.
  action take(t: Taken): bool = all {
    taken' = t,
    rankControl' = W::rankControlOf(W::state),
    any {
      all { t.kind == "approve", W::approve(t.n, t.delivered) },
      all { t.kind == "dismiss", W::dismiss(t.n, t.delivered) },
      all { t.kind == "checks", W::checks(t.n, t.failed, t.delivered) },
      all { t.kind == "rank", t.delivered, W::changeRank(t.n, t.priority, t.board) },
      all { t.kind == "enter", W::enter(t.n, t.delivered) },
      all { t.kind == "remove", W::removeByPerson(t.n, t.delivered) },
      all { t.kind == "evaluate", t.delivered, W::evaluate },
      all { t.kind == "reconcile", t.delivered, W::reconcile },
      all { t.kind == "idle", t.delivered, W::stutter },
    },
  }

  // The next step of SCRIPT.
  action scripted = all { phase < SCRIPT.length(), take(SCRIPT.nth(phase)), phase' = phase + 1 }

  // No step: the model's state stays as it is.
  action idle = all { take({ ...started, kind: "idle" }), phase' = phase }

  // Any step the replay drives. A GitHub event is delivered or lost, as the model's own loss budget
  // allows (merge_window.qnt, lossAllowed); a rank change, a pass, a read of GitHub and no step are
  // Dispatch's own, which no transport loses.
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
          nondet priority = Set(0, 1, 5).oneOf()
          nondet board = Set("B", "U", "V", "a").oneOf()
          take({ ...started, kind: "rank", n: n, priority: priority, board: board })
        },
        { nondet n = W::PRS.oneOf() take({ ...started, kind: "enter", n: n, delivered: delivered }) },
        { nondet n = W::PRS.oneOf() take({ ...started, kind: "remove", n: n, delivered: delivered }) },
        take({ ...started, kind: "evaluate" }),
        take({ ...started, kind: "reconcile" }),
        take({ ...started, kind: "idle" }),
      },
    }
  }

  // The check run at head h as the window's title shows it (mergewindow.Evaluate's judgeHead, then
  // headTitle): in the queue while a pull request at h is queued, naming no holder; else held, naming
  // the holders of every held pull request at h; else Not judged; else free.
  type Seen = { head: int, passes: bool, kind: str, holders: Set[int] }
  def seenAt(h: int): Seen = {
    val v = W::state.posted.get(h).verdict
    val kinds = v.members.keys().map(n => v.members.get(n).kind)
    val queued = kinds.contains("queued")
    {
      head: h,
      passes: v.passes,
      kind: if (queued) "queued" else if (kinds.contains("held")) "held"
        else if (kinds.contains("not-judged")) "not-judged" else "free",
      holders: if (queued) Set()
        else v.members.keys().filter(n => v.members.get(n).kind == "held").map(n => v.members.get(n).holders).flatten(),
    }
  }

  // The model's state shows o: at each head o names, the model posts the verdict o shows, and GitHub's
  // merge queue holds the pull requests o names.
  def shows(o: { heads: Set[Seen], queue: Set[int] }): bool = and {
    o.heads.forall(s => W::state.posted.get(s.head).present and seenAt(s.head) == s),
    W::PRS.filter(n => W::state.facts.prs.get(n).queued) == o.queue,
  }
}
