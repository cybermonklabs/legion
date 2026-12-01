// Deterministic schedule; initial cause/phase/hold/origin are chosen independently.
module stall_notice_stalls_replay {
  import stall_notice_stalls(DEEP = true) as R from "./stall_notice_stalls"
  var pc: int
  action init = all { R::init, pc' = 0 }
  action step = all {
    pc < 17,
    if (pc == 0) (if (R::d.cause == "checks-failed") R::publishProgress else R::observe)
    else if (pc == 1) (if (R::d.cause == "checks-failed") R::progressArrives else R::frame)
    else if (pc >= 2 and pc <= 4) R::clock
    else if (pc == 5) (if (R::d.cause == "mergeable-null") R::secondNull else R::frame)
    else if (pc >= 6 and pc <= 10) (if (R::d.cause == "dequeued") R::queueRead else R::frame)
    else if (pc == 11) (if (R::d.cause != "dequeued" or R::rec.phase == "merging") R::tell else R::frame)
    else if (pc == 12) (if (R::rec.phase == "awaiting_children" and not(R::historical(R::d.cause))) R::move else R::frame)
    else if (pc == 13) R::launch
    else if (pc == 14) R::resume
    else if (pc == 15) (if (R::d.rows.size() > 0) R::deliverAny else R::frame)
    else R::restart,
    pc' = pc + 1,
  }
  val safety = R::r4Safety
}

module stall_notice_r4_DequeueFallbackReplacement {
  import stall_notice_stalls(DEEP = true) as R from "./stall_notice_stalls"
  var pc: int
  action init = all { R::initWith("dequeued", "merging", true, "startup"), pc' = 0 }
  action step = all {
    pc < 9,
    if (pc == 0) R::observe
    else if (pc == 1) R::queueUnmerged
    else if (pc == 2) R::tell
    else if (pc == 3) R::launch
    else if (pc == 4) R::resume
    else if (pc == 5) R::retire
    else if (pc == 6) R::endRetired
    else if (pc == 7) R::launch
    else if (pc == 8) R::deliverAny
    else R::frame,
    pc' = pc + 1,
  }
}

module stall_notice_r4_ClosedTerminalRetry {
  import stall_notice_stalls(DEEP = true) as R from "./stall_notice_stalls"
  var pc: int
  action init = all { R::initWith("closed-unmerged", "testing", false, "startup"), pc' = 0 }
  action step = all {
    pc < 8,
    if (pc == 0) R::observe
    else if (pc == 1) R::tell
    else if (pc == 2) R::launch
    else if (pc == 3) R::resume
    else if (pc == 4) R::retire
    else if (pc == 5) R::endRetired
    else if (pc == 6) R::launch
    else if (pc == 7) R::deliverAny
    else R::frame,
    pc' = pc + 1,
  }
}

module stall_notice_r4_AcquisitionTerminalRetry {
  import stall_notice_stalls(DEEP = true) as R from "./stall_notice_stalls"
  var pc: int
  action init = all { R::initWith("acquisition-unavailable", "testing", false, "handoff"), pc' = 0 }
  action step = all {
    pc < 11,
    if (pc == 0) R::observe
    else if (pc == 1) R::clock
    else if (pc == 2) R::clock
    else if (pc == 3) R::clock
    else if (pc == 4) R::tell
    else if (pc == 5) R::launch
    else if (pc == 6) R::resume
    else if (pc == 7) R::retire
    else if (pc == 8) R::endRetired
    else if (pc == 9) R::launch
    else if (pc == 10) R::deliverAny
    else R::frame,
    pc' = pc + 1,
  }
}

module stall_notice_r4_HeldTerminalReplay {
  import stall_notice_stalls(DEEP = true) as R from "./stall_notice_stalls"
  var pc: int
  action init = all { R::initWith("checks-failed", "testing", true, "startup"), pc' = 0 }
  action step = all {
    pc < 9,
    if (pc == 0) R::publishProgress
    else if (pc == 1) R::progressArrives
    else if (pc == 2) R::tell
    else if (pc == 3) R::launch
    else if (pc == 4) R::resume
    else if (pc == 5) R::retire
    else if (pc == 6) R::endRetired
    else if (pc == 7) R::launch
    else if (pc == 8) R::deliverAny
    else R::frame,
    pc' = pc + 1,
  }
}

module stall_notice_r4_PartialReadThenWhole {
  import stall_notice_stalls(DEEP = true) as R from "./stall_notice_stalls"
  var pc: int
  action init = all { R::initWith("checks-missing", "reviewing", false, "startup"), pc' = 0 }
  action step = all {
    pc < 10,
    if (pc == 0) R::partialRead
    else if (pc == 1) R::observe
    else if (pc == 2) R::clock
    else if (pc == 3) R::clock
    else if (pc == 4) R::clock
    else if (pc == 5) R::wholeRead
    else if (pc == 6) R::tell
    else if (pc == 7) R::launch
    else if (pc == 8) R::resume
    else if (pc == 9) R::deliverAny
    else R::frame,
    pc' = pc + 1,
  }
}

module stall_notice_r4_MissingCheckHeadSource {
  import stall_notice_stalls(DEEP = true) as R from "./stall_notice_stalls"
  var pc: int
  action init = all { R::initWith("checks-missing", "testing", false, "head"), pc' = 0 }
  action step = all {
    pc < 7,
    if (pc == 0) R::observe
    else if (pc == 1) R::clock
    else if (pc == 2) R::clock
    else if (pc == 3) R::tell
    else if (pc == 4) R::launch
    else if (pc == 5) R::resume
    else if (pc == 6) R::deliverAny
    else R::frame,
    pc' = pc + 1,
  }
}

module stall_notice_r4_MissingCheckReopenSource {
  import stall_notice_stalls(DEEP = true) as R from "./stall_notice_stalls"
  var pc: int
  action init = all { R::initWith("checks-missing", "testing", false, "reopen"), pc' = 0 }
  action step = all {
    pc < 7,
    if (pc == 0) R::observe
    else if (pc == 1) R::clock
    else if (pc == 2) R::clock
    else if (pc == 3) R::tell
    else if (pc == 4) R::launch
    else if (pc == 5) R::resume
    else if (pc == 6) R::deliverAny
    else R::frame,
    pc' = pc + 1,
  }
}

module stall_notice_r4_UnreceivedHeldForward {
  import stall_notice_stalls(DEEP = true) as R from "./stall_notice_stalls"
  var pc: int
  action init = all { R::initIn("checks-failed", "testing", true, "startup", "free", false), pc' = 0 }
  action step = all {
    pc < 8,
    if (pc == 0) R::publishProgress
    else if (pc == 1) R::progressArrives
    else if (pc == 2) R::tell
    else if (pc == 3) R::launch
    else if (pc == 4) R::resume
    else if (pc == 5) R::deliverAny
    else if (pc == 6) R::acceptForwards
    else if (pc == 7) R::deliverAny
    else R::frame,
    pc' = pc + 1,
  }
}

module stall_notice_r4_UnreceivedHistoricalForward {
  import stall_notice_stalls(DEEP = true) as R from "./stall_notice_stalls"
  var pc: int
  action init = all { R::initIn("closed-unmerged", "testing", false, "startup", "free", false), pc' = 0 }
  action step = all {
    pc < 7,
    if (pc == 0) R::observe
    else if (pc == 1) R::tell
    else if (pc == 2) R::launch
    else if (pc == 3) R::resume
    else if (pc == 4) R::deliverAny
    else if (pc == 5) R::acceptForwards
    else if (pc == 6) R::deliverAny
    else R::frame,
    pc' = pc + 1,
  }
}

module stall_notice_r4_AppRecheckKeepsItsBasis {
  import stall_notice_stalls(DEEP = true) as R from "./stall_notice_stalls"
  var pc: int
  action init = all { R::initWith("checks-missing", "testing", false, "startup"), pc' = 0 }
  action step = all {
    pc < 8,
    if (pc == 0) R::observe
    else if (pc == 1 or pc == 2) R::clock
    else if (pc == 3) R::tell
    else if (pc == 4) R::appMismatch
    else if (pc == 5 or pc == 6) R::appRecheck
    else if (pc == 7) R::matchingApp
    else R::frame,
    pc' = pc + 1,
  }
}
