// -*- mode: Bluespec; -*-
/// The rule with the marker and the seal. A publish can cross a restore.
module g_gate_db {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: false, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 1, "dbRestore" -> 1, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module g_gate_stream {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: false, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 1, "dbRestore" -> 0, "streamRestore" -> 1), LAST = 6).* from "./settle"
}
module g_sealState_down {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: false, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 1, "other" -> 0, "down" -> 2, "session" -> 2, "outage" -> 1, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module g_early_stream {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: false, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 1, "dbRestore" -> 0, "streamRestore" -> 1), LAST = 6).* from "./settle"
}
module g_seal_db {
  import settle(RULES = { marker: true, seal: false, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 1, "dbRestore" -> 1, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module g_seal_stream {
  import settle(RULES = { marker: true, seal: false, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 1, "dbRestore" -> 0, "streamRestore" -> 1), LAST = 6).* from "./settle"
}
module g_reseal_stream {
  import settle(RULES = { marker: true, seal: true, reseal: false, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 1, "dbRestore" -> 0, "streamRestore" -> 1), LAST = 6).* from "./settle"
}
module g_sealFirst_outage {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: false, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 1, "down" -> 0, "session" -> 3, "outage" -> 2, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module g_short_outage {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: false, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 1, "down" -> 0, "session" -> 3, "outage" -> 2, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module g_stopped_db_slow {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: false, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 2, "late" -> 1, "lost" -> 1, "slow" -> 1, "other" -> 0, "down" -> 1, "session" -> 2, "outage" -> 0, "dbRestore" -> 1, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module g_stopped_stream_slow {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: false, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 2, "late" -> 1, "lost" -> 1, "slow" -> 1, "other" -> 0, "down" -> 1, "session" -> 2, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 1), LAST = 6).* from "./settle"
}
module g_marker_calm {
  import settle(RULES = { marker: false, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 2, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 4, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module g_inWindow_outage {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: false, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 1, "down" -> 0, "session" -> 3, "outage" -> 2, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module g_newId_calm {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: false, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 2, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 4, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module g_settleAway_calm {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: false, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 2, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 4, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module g_restored_db {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: false, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 1, "dbRestore" -> 1, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module g_restored_stream {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: false, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 1, "dbRestore" -> 0, "streamRestore" -> 1), LAST = 6).* from "./settle"
}
module g_neverTried_db {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: false, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 1, "dbRestore" -> 1, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module g_fromFirst_calm {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: false, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 2, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 4, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module g_readDup_slow {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: false, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 2, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module g_rowGuard_slow {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: false, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 2, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module g_oneCopy_outage {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: false }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 1, "down" -> 0, "session" -> 3, "outage" -> 2, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module m_calm {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 2, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 4, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module m_slow {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 2, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module m_outage {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 1, "down" -> 0, "session" -> 3, "outage" -> 2, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module m_stream {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 1, "dbRestore" -> 0, "streamRestore" -> 1), LAST = 6).* from "./settle"
}
module m_db {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 3, "outage" -> 1, "dbRestore" -> 1, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module m_down {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 1, "slow" -> 1, "other" -> 0, "down" -> 2, "session" -> 2, "outage" -> 1, "dbRestore" -> 0, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module m_db_slow {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 2, "late" -> 1, "lost" -> 1, "slow" -> 1, "other" -> 0, "down" -> 1, "session" -> 2, "outage" -> 0, "dbRestore" -> 1, "streamRestore" -> 0), LAST = 6).* from "./settle"
}
module m_stream_slow {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 2, "late" -> 1, "lost" -> 1, "slow" -> 1, "other" -> 0, "down" -> 1, "session" -> 2, "outage" -> 0, "dbRestore" -> 0, "streamRestore" -> 1), LAST = 6).* from "./settle"
}
module m_both_lost {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 2, "late" -> 1, "lost" -> 1, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 2, "outage" -> 1, "dbRestore" -> 1, "streamRestore" -> 1), LAST = 6).* from "./settle"
}
module m_both {
  import settle(RULES = { marker: true, seal: true, reseal: true, gate: true, sealState: true, early: true, short: true, stopped: true, inWindow: true, newId: true, sealFirst: true, settleAway: true, restored: true, fromFirst: true, readDup: true, rowGuard: true, neverTried: true, oneCopy: true }, BUDGET = Map("try" -> 3, "late" -> 1, "lost" -> 0, "slow" -> 0, "other" -> 0, "down" -> 0, "session" -> 2, "outage" -> 0, "dbRestore" -> 1, "streamRestore" -> 1), LAST = 6).* from "./settle"
}
