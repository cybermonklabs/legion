// -*- mode: Bluespec; -*-
/// One small instance for each kind of event, searched whole, and one fault for each rule.
module f_mark_rec_restore {
  import held_send(RULES = { mark: false, claim: true, tryNamed: true, unclaimedOnly: true, retire: true, checked: true, compare: true, incarnation: true, oldRefused: true, oldRelayBlind: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "recRestore" -> 1, "streamRestore" -> 0, "answerLost" -> 1), LAST = 5).* from "./held_send"
}
module f_claim_crash {
  import held_send(RULES = { mark: true, claim: false, tryNamed: true, unclaimedOnly: true, retire: true, checked: true, compare: true, incarnation: true, oldRefused: true, oldRelayBlind: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "recRestore" -> 0, "streamRestore" -> 0, "answerLost" -> 2), LAST = 5).* from "./held_send"
}
module f_tryNamed_calm {
  import held_send(RULES = { mark: true, claim: true, tryNamed: false, unclaimedOnly: true, retire: true, checked: true, compare: true, incarnation: true, oldRefused: true, oldRelayBlind: true }, BUDGET = Map("publish" -> 3, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "recRestore" -> 0, "streamRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_unclaimedOnly_crash {
  import held_send(RULES = { mark: true, claim: true, tryNamed: true, unclaimedOnly: false, retire: true, checked: true, compare: true, incarnation: true, oldRefused: true, oldRelayBlind: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "recRestore" -> 0, "streamRestore" -> 0, "answerLost" -> 2), LAST = 5).* from "./held_send"
}
module f_retire_calm {
  import held_send(RULES = { mark: true, claim: true, tryNamed: true, unclaimedOnly: true, retire: false, checked: true, compare: true, incarnation: true, oldRefused: true, oldRelayBlind: true }, BUDGET = Map("publish" -> 3, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "recRestore" -> 0, "streamRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_checked_rec_restore {
  import held_send(RULES = { mark: true, claim: true, tryNamed: true, unclaimedOnly: true, retire: true, checked: false, compare: true, incarnation: true, oldRefused: true, oldRelayBlind: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "recRestore" -> 1, "streamRestore" -> 0, "answerLost" -> 1), LAST = 5).* from "./held_send"
}
module f_compare_db_restore {
  import held_send(RULES = { mark: true, claim: true, tryNamed: true, unclaimedOnly: true, retire: true, checked: true, compare: false, incarnation: true, oldRefused: true, oldRelayBlind: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 1, "recRestore" -> 0, "streamRestore" -> 0, "answerLost" -> 1), LAST = 5).* from "./held_send"
}
module f_incarnation_db_restore {
  import held_send(RULES = { mark: true, claim: true, tryNamed: true, unclaimedOnly: true, retire: true, checked: true, compare: true, incarnation: false, oldRefused: true, oldRelayBlind: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 1, "recRestore" -> 0, "streamRestore" -> 0, "answerLost" -> 1), LAST = 5).* from "./held_send"
}
module f_incarnation_all_restores {
  import held_send(RULES = { mark: true, claim: true, tryNamed: true, unclaimedOnly: true, retire: true, checked: true, compare: true, incarnation: false, oldRefused: true, oldRelayBlind: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 2, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 1, "recRestore" -> 1, "streamRestore" -> 1, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module f_oldRefused_rollback {
  import held_send(RULES = { mark: true, claim: true, tryNamed: true, unclaimedOnly: true, retire: true, checked: true, compare: true, incarnation: true, oldRefused: false, oldRelayBlind: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 2, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "recRestore" -> 0, "streamRestore" -> 0, "answerLost" -> 1), LAST = 5).* from "./held_send"
}
module f_oldRelayBlind_rollback {
  import held_send(RULES = { mark: true, claim: true, tryNamed: true, unclaimedOnly: true, retire: true, checked: true, compare: true, incarnation: true, oldRefused: true, oldRelayBlind: false }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 2, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "recRestore" -> 0, "streamRestore" -> 0, "answerLost" -> 1), LAST = 5).* from "./held_send"
}
module x_calm {
  import held_send(RULES = { mark: true, claim: true, tryNamed: true, unclaimedOnly: true, retire: true, checked: true, compare: true, incarnation: true, oldRefused: true, oldRelayBlind: true }, BUDGET = Map("publish" -> 3, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "recRestore" -> 0, "streamRestore" -> 0, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
module x_crash {
  import held_send(RULES = { mark: true, claim: true, tryNamed: true, unclaimedOnly: true, retire: true, checked: true, compare: true, incarnation: true, oldRefused: true, oldRelayBlind: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "recRestore" -> 0, "streamRestore" -> 0, "answerLost" -> 2), LAST = 5).* from "./held_send"
}
module x_down {
  import held_send(RULES = { mark: true, claim: true, tryNamed: true, unclaimedOnly: true, retire: true, checked: true, compare: true, incarnation: true, oldRefused: true, oldRelayBlind: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 1, "natsDown" -> 1, "dbRestore" -> 0, "recRestore" -> 0, "streamRestore" -> 0, "answerLost" -> 1), LAST = 5).* from "./held_send"
}
module x_rollback {
  import held_send(RULES = { mark: true, claim: true, tryNamed: true, unclaimedOnly: true, retire: true, checked: true, compare: true, incarnation: true, oldRefused: true, oldRelayBlind: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 2, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "recRestore" -> 0, "streamRestore" -> 0, "answerLost" -> 1), LAST = 5).* from "./held_send"
}
module x_stream_restore {
  import held_send(RULES = { mark: true, claim: true, tryNamed: true, unclaimedOnly: true, retire: true, checked: true, compare: true, incarnation: true, oldRefused: true, oldRelayBlind: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "recRestore" -> 0, "streamRestore" -> 1, "answerLost" -> 1), LAST = 5).* from "./held_send"
}
module x_rec_restore {
  import held_send(RULES = { mark: true, claim: true, tryNamed: true, unclaimedOnly: true, retire: true, checked: true, compare: true, incarnation: true, oldRefused: true, oldRelayBlind: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 0, "recRestore" -> 1, "streamRestore" -> 0, "answerLost" -> 1), LAST = 5).* from "./held_send"
}
module x_envoy_restore_down {
  import held_send(RULES = { mark: true, claim: true, tryNamed: true, unclaimedOnly: true, retire: true, checked: true, compare: true, incarnation: true, oldRefused: true, oldRelayBlind: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 2, "dispatchDown" -> 0, "natsDown" -> 1, "dbRestore" -> 0, "recRestore" -> 1, "streamRestore" -> 1, "answerLost" -> 1), LAST = 5).* from "./held_send"
}
module x_db_restore {
  import held_send(RULES = { mark: true, claim: true, tryNamed: true, unclaimedOnly: true, retire: true, checked: true, compare: true, incarnation: true, oldRefused: true, oldRelayBlind: true }, BUDGET = Map("publish" -> 2, "retry" -> 1, "old" -> 0, "session" -> 3, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 1, "recRestore" -> 0, "streamRestore" -> 0, "answerLost" -> 1), LAST = 5).* from "./held_send"
}
module x_all_restores {
  import held_send(RULES = { mark: true, claim: true, tryNamed: true, unclaimedOnly: true, retire: true, checked: true, compare: true, incarnation: true, oldRefused: true, oldRelayBlind: true }, BUDGET = Map("publish" -> 2, "retry" -> 0, "old" -> 0, "session" -> 2, "dispatchDown" -> 0, "natsDown" -> 0, "dbRestore" -> 1, "recRestore" -> 1, "streamRestore" -> 1, "answerLost" -> 0), LAST = 5).* from "./held_send"
}
