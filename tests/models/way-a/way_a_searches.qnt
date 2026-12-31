// -*- mode: Bluespec; -*-
// Every profile, for simulation; `--init` picks one profile alone.
module wayASim {
  import wayA.* from "./way_a"
  action init = nondet p = PROFILES.oneOf() initProfile(p)
  action initTwoOwners = initProfile("twoOwners")
  action initRights = initProfile("rights")
  action initLateCopy = initProfile("lateCopy")
  action initNoQuorum = initProfile("noQuorum")
  action initReadPause = initProfile("readPause")
  action initReplicaStarts = initProfile("replicaStarts")
  action initStaleLeader = initProfile("staleLeader")
  action initLogRestore = initProfile("logRestore")
  action initMboxRestore = initProfile("mboxRestore")
  action initUnloadable = initProfile("unloadable")
  action initAgedOut = initProfile("agedOut")
  action initBehindList = initProfile("behindList")
  action initTakeoverClose = initProfile("takeoverClose")
  action initAllMeet = initProfile("allMeet")
  action initLeaderLag = initProfile("leaderLag")
  action initListEnds = initProfile("listEnds")
  action initBadEntry = initProfile("badEntry")
  action initLogCut = initProfile("logCut")
  action step = systemStep
}

// TLC's runs of one profile each, since TLC starts from `init`: the profiles with a takeover, a pause or a lost answer.
module wayATwoOwnersTlc {
  import wayA.* from "./way_a"
  action init = initProfile("twoOwners")
  action step = systemStep
  val checks: bool = wayAChecks
}

module wayALogCutTlc {
  import wayA.* from "./way_a"
  action init = initProfile("logCut")
  action step = systemStep
  val checks: bool = wayAChecks
}

// Profile "tiny" with writes that are stored and answered "refused, no number", at most twice.
module wayATinyNoNumTlc {
  import wayA.* from "./way_a"
  action init = initProfile("tinyNoNum")
  action step = systemStep
  val checks: bool = wayAChecks and c30Checks and noLandedNoNumber
}

// Profile "tiny" with the fall-back of a row, at most twice.
module wayATinyRowTlc {
  import wayA.* from "./way_a"
  action init = initProfile("tinyRow")
  action step = systemStep
  val checks: bool = wayAChecks and c30Checks and noCopyAfterRowBack
}

// From `initRowLoss`, a row that falls back to an earlier value of its own or is gone.
module wayARowLossTlc {
  import wayA.* from "./way_a"
  action init = initRowLoss("rowLoss")
  action step = systemStep
  val checks: bool = wayAChecks and c30Checks
}

// The same, where the row can only be gone.
module wayARowLossZeroTlc {
  import wayA.* from "./way_a"
  action init = initRowLoss("rowLossZero")
  action step = systemStep
  val checks: bool = wayAChecks and c30Checks
}

// The aged starts (profiles "rowAged" and "rowAgedZero").
module wayARowAgedTlc {
  import wayA.* from "./way_a"
  action init = initRowLoss("rowAged")
  action step = systemStep
  val checks: bool = wayAChecks and c30Checks
}

module wayARowAgedZeroTlc {
  import wayA.* from "./way_a"
  action init = initRowLoss("rowAgedZero")
  action step = systemStep
  val checks: bool = wayAChecks
}

// Rule A's aged start with one message to come (profile "rowAgedPub").
module wayARowAgedPubTlc {
  import wayA.* from "./way_a"
  action init = initRowLoss("rowAgedPub")
  action step = systemStep
  val checks: bool = wayAChecks and c30Checks
}

// R2 (1)'s start "rowRestored" (`initBegan`), with one session, for the search of LossTold from it.
module wayARowRestoredTlc {
  import wayA.* from "./way_a"
  action init = initBegan("rowRestored")
  action step = systemStep
  val checks: bool = wayAChecks and c30Checks
}

// The smallest profile, which TLC can check to its end: run with one session.
module wayATinyTlc {
  import wayA.* from "./way_a"
  action init = initProfile("tiny")
  action step = systemStep
  val checks: bool = wayAChecks
}

// The same with a loss of the log's start, a loss of fan-out's bucket, or the quiet log.
module wayATinyLossTlc {
  import wayA.* from "./way_a"
  action init = initProfile("tinyLoss")
  action step = systemStep
  val checks: bool = wayAChecks
}

module wayATinyLostTlc {
  import wayA.* from "./way_a"
  action init = initProfile("tinyLost")
  action step = systemStep
  val checks: bool = wayAChecks
}

module wayATinyQuietTlc {
  import wayA.* from "./way_a"
  action init = initProfile("tinyQuiet")
  action step = systemStep
  val checks: bool = wayAChecks
}

module wayATakeoverCloseTlc {
  import wayA.* from "./way_a"
  action init = initProfile("takeoverClose")
  action step = systemStep
  val checks: bool = wayAChecks
}

module wayALeaderLagTlc {
  import wayA.* from "./way_a"
  action init = initProfile("leaderLag")
  action step = systemStep
  val checks: bool = wayAChecks
}

module wayABadEntryTlc {
  import wayA.* from "./way_a"
  action init = initProfile("badEntry")
  action step = systemStep
  val checks: bool = wayAChecks
}

module wayALogRestoreTlc {
  import wayA.* from "./way_a"
  action init = initProfile("logRestore")
  action step = systemStep
  val checks: bool = wayAChecks and c30Checks
}

module wayAAllMeetTlc {
  import wayA.* from "./way_a"
  action init = initProfile("allMeet")
  action step = systemStep
  val checks: bool = wayAChecks
}
