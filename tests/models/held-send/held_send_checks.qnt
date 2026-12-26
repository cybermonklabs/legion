// -*- mode: Bluespec; -*-
/// The instances the checks run: the full construction, earlier designs, and one fault for each rule.
module full {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 3, "retry" -> 1, "old" -> 2, "session" -> 1, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 1, "natsRestore" -> 1), LAST = 5).* from "./held_send"
}
module full_hold_again {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 3, "retry" -> 1, "old" -> 2, "session" -> 3, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 0, "natsRestore" -> 0), LAST = 5).* from "./held_send"
}
module read_only {
  import held_send(RULES = { mark: true, fence: false, witness: false, resolver: false, reconcile: false, incarnation: false, vouched: true, age: true, refusalKeeps: true, oldRefused: false }, BUDGET = Map("publish" -> 2, "read" -> 3, "retry" -> 1, "old" -> 2, "session" -> 1, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 1, "natsRestore" -> 1), LAST = 5).* from "./held_send"
}
module mark_and_fence {
  import held_send(RULES = { mark: true, fence: true, witness: false, resolver: false, reconcile: false, incarnation: false, vouched: true, age: true, refusalKeeps: true, oldRefused: false }, BUDGET = Map("publish" -> 2, "read" -> 3, "retry" -> 1, "old" -> 2, "session" -> 1, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 1, "natsRestore" -> 1), LAST = 5).* from "./held_send"
}
module no_mark {
  import held_send(RULES = { mark: false, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 3, "retry" -> 1, "old" -> 2, "session" -> 1, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 1, "natsRestore" -> 1), LAST = 5).* from "./held_send"
}
module no_fence {
  import held_send(RULES = { mark: true, fence: false, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 3, "retry" -> 1, "old" -> 2, "session" -> 1, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 1, "natsRestore" -> 1), LAST = 5).* from "./held_send"
}
module no_witness {
  import held_send(RULES = { mark: true, fence: true, witness: false, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 3, "retry" -> 1, "old" -> 2, "session" -> 1, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 1, "natsRestore" -> 1), LAST = 5).* from "./held_send"
}
module no_resolver {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: false, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 3, "retry" -> 1, "old" -> 2, "session" -> 1, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 1, "natsRestore" -> 1), LAST = 5).* from "./held_send"
}
module no_reconcile {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: false, incarnation: true, vouched: true, age: true, refusalKeeps: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 3, "retry" -> 1, "old" -> 2, "session" -> 1, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 1, "natsRestore" -> 1), LAST = 5).* from "./held_send"
}
module no_incarnation {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: false, vouched: true, age: true, refusalKeeps: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 3, "retry" -> 1, "old" -> 2, "session" -> 1, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 1, "natsRestore" -> 1), LAST = 5).* from "./held_send"
}
module no_vouched {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: false, age: true, refusalKeeps: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 3, "retry" -> 1, "old" -> 2, "session" -> 1, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 1, "natsRestore" -> 1), LAST = 5).* from "./held_send"
}
module no_age {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: false, refusalKeeps: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 3, "retry" -> 1, "old" -> 2, "session" -> 1, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 1, "natsRestore" -> 1), LAST = 5).* from "./held_send"
}
module no_refusalKeeps {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: false, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 3, "retry" -> 1, "old" -> 2, "session" -> 1, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 1, "natsRestore" -> 1), LAST = 5).* from "./held_send"
}
module no_oldRefused {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, oldRefused: false }, BUDGET = Map("publish" -> 2, "read" -> 3, "retry" -> 1, "old" -> 2, "session" -> 1, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 1, "natsRestore" -> 1), LAST = 5).* from "./held_send"
}
module full_small {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 2, "retry" -> 1, "old" -> 1, "session" -> 1, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 1, "natsRestore" -> 1), LAST = 4).* from "./held_send"
}
