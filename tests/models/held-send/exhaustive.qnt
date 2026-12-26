// -*- mode: Bluespec; -*-
/// One small instance for each kind of event, searched whole, and one fault for each rule.
module x_calm {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module x_crash {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 1), LAST = 5).* from "./held_send"
}
module x_down {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module x_rollback {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 3, "read" -> 1, "retry" -> 1, "old" -> 2, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module x_nats_restore {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 2, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module x_db_restore {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 2, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module x_both_restores {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 0, "old" -> 0, "session" -> 2, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 2, "natsRestore" -> 2, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_mark {
  import held_send(RULES = { mark: false, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 2, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_fence {
  import held_send(RULES = { mark: true, fence: false, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_witness {
  import held_send(RULES = { mark: true, fence: true, witness: false, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 2, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_resolver {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: false, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_reconcile {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: false, incarnation: true, vouched: true, age: true, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 2, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_incarnation {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: false, vouched: true, age: true, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 0, "old" -> 0, "session" -> 2, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 2, "natsRestore" -> 2, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_vouched {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: false, age: true, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 2, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_age {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: false, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_refusalKeeps {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: false, offerMark: true, withdraw: true, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_offerMark {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, offerMark: false, withdraw: true, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 1), LAST = 5).* from "./held_send"
}
module f_withdraw {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, offerMark: true, withdraw: false, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_offerWhole {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: false, offerChecked: true, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 2, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_offerChecked {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: true, offerChecked: false, keepBack: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 2, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_keepBack {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: true, offerChecked: true, keepBack: false, oldRefused: true }, BUDGET = Map("publish" -> 2, "read" -> 1, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 2, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_oldRefused {
  import held_send(RULES = { mark: true, fence: true, witness: true, resolver: true, reconcile: true, incarnation: true, vouched: true, age: true, refusalKeeps: true, offerMark: true, withdraw: true, offerWhole: true, offerChecked: true, keepBack: true, oldRefused: false }, BUDGET = Map("publish" -> 3, "read" -> 1, "retry" -> 1, "old" -> 2, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
