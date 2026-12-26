// -*- mode: Bluespec; -*-
/// One small instance for each kind of event, searched whole, and one fault for each rule.
module x_calm {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module x_crash {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 1), LAST = 5).* from "./held_send"
}
module x_down {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module x_rollback {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 3, "retry" -> 1, "old" -> 2, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module x_nats_restore {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 2, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module x_db_restore {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 2, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module x_both_restores {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 2, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 1, "natsRestore" -> 1, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_mark_nats_restore {
  import held_send(RULES = { mark: false, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 2, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_fence_calm {
  import held_send(RULES = { mark: true, fence: false, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_storeNamed_nats_restore {
  import held_send(RULES = { mark: true, fence: true, storeNamed: false, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 2, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_witness_db_restore {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: false, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 2, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_tryNamed_nats_restore {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: false, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 2, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_resolver_down {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: false, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_reconcile_db_restore {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: false, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 2, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_vouched_nats_restore {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: false, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 2, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_moveOld_nats_restore {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: false, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 2, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_age_down {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: false, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_refusalKeeps_calm {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: false, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_offerMark_crash {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: false, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 1), LAST = 5).* from "./held_send"
}
module f_offerChecked_nats_restore {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: false, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 2, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_withdraw_calm {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: false, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_offerWhole_nats_restore {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: false, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 2, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_oldRefused_rollback {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: true, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: false }, BUDGET = Map("publish" -> 3, "retry" -> 1, "old" -> 2, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_incarnation_both_restores {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: false, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 2, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 1, "natsRestore" -> 1, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_incarnation_db_restore {
  import held_send(RULES = { mark: true, fence: true, storeNamed: true, witness: true, tryNamed: true, resolver: true, reconcile: true, incarnation: false, vouched: true, moveOld: true, age: true, refusalKeeps: true, offerMark: true, offerChecked: true, withdraw: true, offerWhole: true, oldRefused: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 2, "natsRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
