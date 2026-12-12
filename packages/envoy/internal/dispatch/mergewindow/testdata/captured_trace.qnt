// TestCapturedTraceIsAcceptedByTheModel (model_sequence_test.go) writes this module, with
// -update-captured, from what the merge window did in the harness, and requires on each run that the
// window still does it. Quint runs the module: the model takes the same steps and must show what the
// window showed, so the model accepts the window's run.
module capturedTrace {
  import windowActions(SCRIPT = [
    { kind: "approve", n: 1, failed: false, delivered: true, priority: 0, board: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, priority: 0, board: "" },
    { kind: "enter", n: 1, failed: false, delivered: false, priority: 0, board: "" },
    { kind: "reconcile", n: 0, failed: false, delivered: true, priority: 0, board: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, priority: 0, board: "" },
    { kind: "checks", n: 2, failed: true, delivered: true, priority: 0, board: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, priority: 0, board: "" }
  ]) as A from "./sequence_actions"

  // What the window showed before the first step and after each: the check run at each head it had
  // posted at, and the pull requests in GitHub's merge queue.
  pure val SEEN = [
    { heads: Set({ head: 1, passes: true, kind: "free", holders: Set() }, { head: 2, passes: true, kind: "free", holders: Set() }, { head: 3, passes: false, kind: "held", holders: Set(2) }, { head: 4, passes: false, kind: "held", holders: Set(2) }), queue: Set() },
    { heads: Set({ head: 1, passes: true, kind: "free", holders: Set() }, { head: 2, passes: true, kind: "free", holders: Set() }, { head: 3, passes: false, kind: "held", holders: Set(2) }, { head: 4, passes: false, kind: "held", holders: Set(2) }), queue: Set() },
    { heads: Set({ head: 1, passes: true, kind: "free", holders: Set() }, { head: 2, passes: false, kind: "held", holders: Set(1) }, { head: 3, passes: false, kind: "held", holders: Set(2) }, { head: 4, passes: false, kind: "held", holders: Set(1, 2) }), queue: Set() },
    { heads: Set({ head: 1, passes: true, kind: "free", holders: Set() }, { head: 2, passes: false, kind: "held", holders: Set(1) }, { head: 3, passes: false, kind: "held", holders: Set(2) }, { head: 4, passes: false, kind: "held", holders: Set(1, 2) }), queue: Set(1) },
    { heads: Set({ head: 1, passes: true, kind: "free", holders: Set() }, { head: 2, passes: false, kind: "held", holders: Set(1) }, { head: 3, passes: false, kind: "held", holders: Set(2) }, { head: 4, passes: false, kind: "held", holders: Set(1, 2) }), queue: Set(1) },
    { heads: Set({ head: 1, passes: true, kind: "queued", holders: Set() }, { head: 2, passes: false, kind: "held", holders: Set(1) }, { head: 3, passes: false, kind: "held", holders: Set(2) }, { head: 4, passes: false, kind: "held", holders: Set(1, 2) }), queue: Set(1) },
    { heads: Set({ head: 1, passes: true, kind: "queued", holders: Set() }, { head: 2, passes: false, kind: "held", holders: Set(1) }, { head: 3, passes: false, kind: "held", holders: Set(2) }, { head: 4, passes: false, kind: "held", holders: Set(1, 2) }), queue: Set(1) },
    { heads: Set({ head: 1, passes: true, kind: "queued", holders: Set() }, { head: 2, passes: false, kind: "held", holders: Set(1) }, { head: 3, passes: true, kind: "free", holders: Set() }, { head: 4, passes: false, kind: "held", holders: Set(1) }), queue: Set(1) }
  ]

  action init = A::initAt(A::capturedStart)

  // Each step requires what the window showed of the state before it, then takes the script's next
  // step; the last requires what the window showed after the script, and stutters.
  action step = any {
    all { A::phase < SEEN.length() - 1, A::shows(SEEN.nth(A::phase)), A::scripted },
    all { A::phase == SEEN.length() - 1, A::shows(SEEN.nth(A::phase)), A::idle },
  }
}
