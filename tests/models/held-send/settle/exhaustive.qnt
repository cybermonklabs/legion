// -*- mode: Bluespec; -*-
module f_marker_calm {
  import settle(RULES = { marker: false, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 2, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 4, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_fence_outage {
  import settle(RULES = { marker: true, fence: false, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 1, "down" -> 0, "session" -> 3, "outage" -> 2, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_inWindow_outage {
  import settle(RULES = { marker: true, fence: true, inWindow: false, newId: true, moveFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 1, "down" -> 0, "session" -> 3, "outage" -> 2, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_newId_calm {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: false, moveFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 2, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 4, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_moveFirst_outage {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: false, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 1, "down" -> 0, "session" -> 3, "outage" -> 2, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_settleAway_calm {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: false, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 2, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 4, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_restored_db {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: false, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 1, "dbRestore" -> 1, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_restored_stream {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: false, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 1, "dbRestore" -> 0, "streamRestore" -> 1), LAST = 6).* from "./settle"
}
module f_fromFirst_calm {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true, fromFirst: false, readDup: true, rowGuard: true, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 2, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 4, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_readDup_slow {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: false, rowGuard: true, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 2, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_rowGuard_slow {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: false, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 2, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_oneCopy_outage {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, moveAll: true, oneCopy: false }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 1, "down" -> 0, "session" -> 3, "outage" -> 2, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_readDup_rowGuard_slow {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: false, rowGuard: false, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 2, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module x_calm {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 2, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 4, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module x_slow {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 2, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module x_outage {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 1, "down" -> 0, "session" -> 3, "outage" -> 2, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module x_down {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 1, "other" -> 0, "down" -> 2, "session" -> 2, "outage" -> 1, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module x_db {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 1, "dbRestore" -> 1, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module x_stream {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 1, "dbRestore" -> 0, "streamRestore" -> 1), LAST = 6).* from "./settle"
}
module x_both {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 0, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 2, "outage" -> 1, "dbRestore" -> 1, "streamRestore" -> 1), LAST = 6).* from "./settle"
}
module f_neverTried_db {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: false, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 1, "dbRestore" -> 1, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_moveAll_stream {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, moveAll: false, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 1, "dbRestore" -> 0, "streamRestore" -> 1), LAST = 6).* from "./settle"
}
module x_both_lost {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, moveAll: true, oneCopy: true }, BUDGET = Map("try" -> 2, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 2, "outage" -> 1, "dbRestore" -> 1, "streamRestore" -> 1), LAST = 6).* from "./settle"
}
