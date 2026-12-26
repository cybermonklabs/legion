// -*- mode: Bluespec; -*-
module x_calm {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true }, BUDGET = Map("try" -> 3, "late" -> 2, "lost" -> 1, "session" -> 4, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module x_outage {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true }, BUDGET = Map("try" -> 3, "late" -> 2, "lost" -> 1, "session" -> 3, "outage" -> 2, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module x_db {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "session" -> 3, "outage" -> 1, "dbRestore" -> 1, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module x_stream {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "session" -> 3, "outage" -> 1, "dbRestore" -> 0, "streamRestore" -> 1), LAST = 6).* from "./settle"
}
module x_both {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 0, "session" -> 2, "outage" -> 1, "dbRestore" -> 1, "streamRestore" -> 1), LAST = 6).* from "./settle"
}
module f_marker_calm {
  import settle(RULES = { marker: false, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true }, BUDGET = Map("try" -> 3, "late" -> 2, "lost" -> 1, "session" -> 4, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_fence_outage {
  import settle(RULES = { marker: true, fence: false, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: true }, BUDGET = Map("try" -> 3, "late" -> 2, "lost" -> 1, "session" -> 3, "outage" -> 2, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_inWindow_outage {
  import settle(RULES = { marker: true, fence: true, inWindow: false, newId: true, moveFirst: true, settleAway: true, restored: true }, BUDGET = Map("try" -> 3, "late" -> 2, "lost" -> 1, "session" -> 3, "outage" -> 2, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_newId_calm {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: false, moveFirst: true, settleAway: true, restored: true }, BUDGET = Map("try" -> 3, "late" -> 2, "lost" -> 1, "session" -> 4, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_moveFirst_outage {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: false, settleAway: true, restored: true }, BUDGET = Map("try" -> 3, "late" -> 2, "lost" -> 1, "session" -> 3, "outage" -> 2, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_settleAway_calm {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: false, restored: true }, BUDGET = Map("try" -> 3, "late" -> 2, "lost" -> 1, "session" -> 4, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_restored_db {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: false }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "session" -> 3, "outage" -> 1, "dbRestore" -> 1, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module f_restored_stream {
  import settle(RULES = { marker: true, fence: true, inWindow: true, newId: true, moveFirst: true, settleAway: true, restored: false }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "session" -> 3, "outage" -> 1, "dbRestore" -> 0, "streamRestore" -> 1), LAST = 6).* from "./settle"
}
