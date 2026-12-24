// -*- mode: Bluespec; -*-
/// Scripted runs of task_take: each rule's break with the rule left out, and the same runs with every rule.

module task_take_test_no_take {
  import task_take(RULES = Set("R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run secondTakeGrantedTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D1"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("confirm", "D2"))
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .then(M::mv("ask", "D2"))
    .then(M::mv("work", "D2"))
    .expect(not(M::p1w) and M::p1a)

  run bothInOneStepTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D1"))
    .then(M::mv("take", "D2"))
    .then(M::takeBoth)
    .then(M::mv("receive", "D1"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("confirm", "D2"))
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .then(M::mv("ask", "D2"))
    .then(M::mv("work", "D2"))
    .expect(M::p1w and not(M::canMove(M::s, { kind: "confirm", d: "D1", k: "" })))
}

module task_take_test_no_attempt {
  import task_take(RULES = Set("R-take", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run oldReportCountsTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::stopAs("D1"))
    .then(M::mv("release", "D1"))
    .then(M::mv("deliverRelease", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("deliverReport", "D1"))
    .expect(not(M::p3))
}

module task_take_test_no_old {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run oldReportAppliedTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::stopAs("D1"))
    .then(M::mv("release", "D1"))
    .then(M::mv("deliverRelease", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("deliverReport", "D1"))
    .expect(not(M::p3))
}

module task_take_test_no_idem {
  import task_take(RULES = Set("R-take", "R-attempt", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run lostAnswerStrandsTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::loseAnswerOf("D1"))
    .expect(not(M::p2))
}

module task_take_test_no_exist {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run relaunchAfterCrashTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .expect(not(M::p1w) and not(M::p1a))
}

module task_take_test_no_exist_key {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run inFlightRelaunchTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .expect(not(M::p1w) and not(M::p1a))
}

module task_take_test_no_exist_check {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run keyAloneHoldsTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .expect(M::p1w and M::p1a and M::s.live.size() == 1)
}

module task_take_test_no_seen {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run nextLaunchUnseenTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("seeEnd", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("ask", "D1"))
    .expect(M::p1w and not(M::p1))

  run ownerTraceCheckSeesLaunch0Test =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("seeEnd", "D1"))
    .then(M::mv("confirm", "D1"))
    .expect(M::p1w and not(M::canMove(M::s, { kind: "launch", d: "D1", k: "" })))

  run ownerTraceAfterCrashCheckSeesLaunch0Test =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("seeEnd", "D1"))
    .then(M::mv("confirm", "D1"))
    .expect(M::p1w and not(M::canMove(M::s, { kind: "launch", d: "D1", k: "" })))
}

module task_take_test_no_seen_check {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-key", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run ownerTraceBothWorkTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("seeEnd", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .expect(not(M::p1w) and not(M::p1a))

  run ownerTraceAfterCrashBothWorkTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("seeEnd", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .expect(not(M::p1w) and not(M::p1a))
}

module task_take_test_no_asknewest_seen {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"

  run twoLaunchesBothWorkTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("seeEnd", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .expect(not(M::p1w))
}

module task_take_test_no_asknewest {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"

  run noSecondLaunchWithSeenTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .expect(not(M::canMove(M::s, { kind: "seeEnd", d: "D1", k: "" })) and M::p1w)
}

module task_take_test_no_stop {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run releaseWhileAgentRunsTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::stopAs("D1"))
    .then(M::mv("release", "D1"))
    .then(M::mv("deliverRelease", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("confirm", "D2"))
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .then(M::mv("ask", "D2"))
    .then(M::mv("work", "D2"))
    .expect(not(M::p1w) and M::p1a)
}

module task_take_test_no_down {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run launchWithoutYesTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("ask", "D1"))
    .expect(M::p1w and M::p3 and not(M::canMove(M::s, { kind: "work", d: "D1", k: "" })))
}

module task_take_test_no_rev {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run takeOfRemovedTaskTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::changePlanTo("removed"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .expect(not(M::p4))
}

module task_take_test_no_revpass {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run voidedPassKeepsRevisionTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::changePlanTo("voided"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .expect(not(M::p4))
}

module task_take_test_no_newest {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run olderLaunchReportsTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("seeEnd", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .expect(not(M::p7) and M::p3)
}

module task_take_test_no_dset {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run newCheckWhileDaemonDownTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::mvk("checkTake", "D1", "K1"))
    .then(M::mvk("checkLaunch", "D1", "K1"))
    .then(M::crashAs("D1"))
    .then(M::checkFailAs("K1"))
    .then(M::mvk("checkTake", "D2", "K2"))
    .then(M::mvk("checkLaunch", "D2", "K2"))
    .expect(not(M::p5))
}

module task_take_test_no_corder {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run takenBeforeConfirmedAfterTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::mvk("checkTake", "D1", "K1"))
    .then(M::mvk("checkLaunch", "D1", "K1"))
    .then(M::mvk("checkTake", "D2", "K2"))
    .then(M::checkFailAs("K1"))
    .then(M::mvk("checkLaunch", "D2", "K2"))
    .expect(not(M::p5))
}

module task_take_test_no_rid {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"

  run retakeBringsBackReleaseTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::loseAnswerOf("D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("personRelease", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("confirm", "D2"))
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .then(M::mv("ask", "D2"))
    .then(M::mv("work", "D2"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("read", "D1"))
    .then(M::mv("retake", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .expect(not(M::p1w))
}

module task_take_test_no_confirm {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"

  run staleAnswerLaunchedWhileDownTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("personRelease", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .then(M::mv("ask", "D2"))
    .then(M::mv("work", "D2"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::downAs)
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .expect(M::p1w and not(M::p1) and not(M::canMove(M::s, { kind: "work", d: "D1", k: "" })))
}

module task_take_test_no_agentask {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"

  run reviewerTraceWithoutAskTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("personRelease", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("confirm", "D2"))
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .then(M::mv("work", "D2"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("work", "D1"))
    .expect(not(M::p1w))
}

module task_take_test_ask_noattempt {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKWAIT", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"

  run sameTeamRetakeWorksTwiceTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("personRelease", "D1"))
    .then(M::mv("lost", "D1"))
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("launchStale", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .expect(not(M::p1w))

  run reopenWorksTwiceTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::reopenAs)
    .then(M::mv("adopt", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("launchStale", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .expect(not(M::p1w))
}

module task_take_test_no_askteam {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKATTEMPT", "ASKWAIT", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"

  run reviewerTraceAttemptCatchesTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("personRelease", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("confirm", "D2"))
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .then(M::mv("ask", "D2"))
    .then(M::mv("work", "D2"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .expect(M::p1w and not(M::canMove(M::s, { kind: "work", d: "D1", k: "" })))

  run ownerOrderWorksUnheldTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("personRelease", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .expect(not(M::p9) and M::s.holder == "")

  run ownerOrderThenD2BothWorkTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("personRelease", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("confirm", "D2"))
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .then(M::mv("ask", "D2"))
    .then(M::mv("work", "D2"))
    .expect(not(M::p1w))
}

module task_take_test_no_askteam_attempt {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKWAIT", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"

  run reviewerTraceWorksTwiceTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("personRelease", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("confirm", "D2"))
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .then(M::mv("ask", "D2"))
    .then(M::mv("work", "D2"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .expect(not(M::p1w))
}

module task_take_test_no_askwait {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"

  run workUnansweredWhileDownTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("personRelease", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("confirm", "D2"))
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .then(M::mv("ask", "D2"))
    .then(M::mv("work", "D2"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::downAs)
    .then(M::mv("work", "D1"))
    .expect(not(M::p1w))
}

module task_take_test_person_nocheck {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "PERSON"), MAX_FAULTS = 3) as M from "./task_take"

  run personReleasesEarlyTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("personRelease", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("confirm", "D2"))
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .then(M::mv("ask", "D2"))
    .then(M::mv("work", "D2"))
    .expect(not(M::p1w))

  run personReleasesCheckEarlyTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::mvk("checkTake", "D1", "K1"))
    .then(M::mvk("checkLaunch", "D1", "K1"))
    .then(M::mvk("checkTake", "D2", "K2"))
    .then(M::mvk("checkLaunch", "D2", "K2"))
    .then(M::checkFailAs("K2"))
    .then(M::crashAs("D1"))
    .then(M::mvk("personReleaseCheck", "D1", "K1"))
    .then(M::mvk("checkTake", "D2", "K1"))
    .then(M::mvk("checkLaunch", "D2", "K1"))
    .expect(not(M::p1w))
}

module task_take_test_no_retake {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"

  run releasedCheckNotRetakenTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::mvk("checkTake", "D1", "K1"))
    .then(M::mvk("checkLaunch", "D1", "K1"))
    .then(M::mvk("checkTake", "D2", "K2"))
    .then(M::mvk("checkLaunch", "D2", "K2"))
    .then(M::checkFailAs("K2"))
    .then(M::crashAs("D1"))
    .then(M::checkDiesAs("K1"))
    .then(M::mvk("personReleaseCheck", "D1", "K1"))
    .expect(not(M::p6) and not(M::canMove(M::s, { kind: "checkTake", d: "D2", k: "K1" })))
}

module task_take_test_no_cancelwait {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run cancelledStillWaitedTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::mvk("checkTake", "D1", "K1"))
    .then(M::mvk("checkLaunch", "D1", "K1"))
    .then(M::mvk("checkTake", "D2", "K2"))
    .then(M::mvk("checkLaunch", "D2", "K2"))
    .then(M::checkFailAs("K2"))
    .then(M::cancelAs("K1"))
    .expect(not(M::p6) and not(M::canMove(M::s, { kind: "closeRound", d: "D1", k: "" })))
}

module task_take_test_no_cancelnopass {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run cancelledCountsAsPassTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::cancelAs("K1"))
    .then(M::mvk("checkTake", "D2", "K2"))
    .then(M::mvk("checkLaunch", "D2", "K2"))
    .then(M::mvk("checkPass", "D2", "K2"))
    .then(M::mv("merge", "D1"))
    .expect(not(M::p8))
}

module task_take_test_no_indep {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run mergeWithoutIndependentTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::cancelAs("K1"))
    .then(M::mvk("checkTake", "D2", "K2"))
    .then(M::mvk("checkLaunch", "D2", "K2"))
    .then(M::mvk("checkPass", "D2", "K2"))
    .then(M::mv("merge", "D1"))
    .expect(not(M::p8))
}

module task_take_test_no_restart {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run deadDaemonStrandsTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::crashAs("D1"))
    .expect(not(M::p2))
}

module task_take_test_person {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"

  run personReleasesDeadDaemonTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::crashAs("D1"))
    .expect(M::p2)

  run personWaitsForOldAgentTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::crashAs("D1"))
    .expect(not(M::canMove(M::s, { kind: "personRelease", d: "D1", k: "" })) and M::p2)

  run releasedCheckRetakenSameRoundTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::mvk("checkTake", "D1", "K1"))
    .then(M::mvk("checkLaunch", "D1", "K1"))
    .then(M::mvk("checkTake", "D2", "K2"))
    .then(M::mvk("checkLaunch", "D2", "K2"))
    .then(M::checkFailAs("K2"))
    .then(M::crashAs("D1"))
    .then(M::checkDiesAs("K1"))
    .then(M::mvk("personReleaseCheck", "D1", "K1"))
    .then(M::mvk("checkTake", "D2", "K1"))
    .then(M::mvk("checkLaunch", "D2", "K1"))
    .then(M::mvk("checkPass", "D2", "K1"))
    .then(M::mv("closeRound", "D1"))
    .expect(M::p1w and M::p5 and M::p6 and M::s.attempt == 2 and M::s.holder == "D1")
}

module task_take_test_person_restart {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"

  run retakeAfterReleaseRefusedTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::loseAnswerOf("D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("personRelease", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("confirm", "D2"))
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .then(M::mv("ask", "D2"))
    .then(M::mv("work", "D2"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("read", "D1"))
    .then(M::mv("retake", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .expect(not(M::canMove(M::s, { kind: "confirm", d: "D1", k: "" })) and M::p1w)

  run staleAnswerNotLaunchedTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("personRelease", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("confirm", "D2"))
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .then(M::mv("ask", "D2"))
    .then(M::mv("work", "D2"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::downAs)
    .expect(not(M::canMove(M::s, { kind: "launch", d: "D1", k: "" })) and not(M::canMove(M::s, { kind: "confirm", d: "D1", k: "" })) and M::p1w)

  run unspentConfirmationDoesNotBlockReleaseTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("personRelease", "D1"))
    .expect(M::s.holder == "")

  run reviewerTraceAskSaysNoTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("personRelease", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("confirm", "D2"))
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .then(M::mv("ask", "D2"))
    .then(M::mv("work", "D2"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .expect(M::p1w and not(M::p1) and not(M::canMove(M::s, { kind: "work", d: "D1", k: "" })))

  run sameTeamRetakeAskSaysNoTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("personRelease", "D1"))
    .then(M::mv("lost", "D1"))
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("launchStale", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .expect(M::p1w and not(M::p1) and not(M::canMove(M::s, { kind: "work", d: "D1", k: "" })))

  run yesThenGapThenWorkTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("restart", "D1"))
    .then(M::downAs)
    .then(M::mv("work", "D1"))
    .expect(M::p1w)

  run ownerOrderAskSaysNoTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("personRelease", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .expect(M::p1w and M::p9 and not(M::canMove(M::s, { kind: "work", d: "D1", k: "" })))
}

module task_take_test_all {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT"), MAX_FAULTS = 3) as M from "./task_take"

  run secondTakeRefusedTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D1"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .expect(not(M::canMove(M::s, { kind: "confirm", d: "D2", k: "" })) and M::p1w)

  run bothInOneStepOneWinsTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D1"))
    .then(M::mv("take", "D2"))
    .then(M::takeBoth)
    .then(M::mv("receive", "D1"))
    .then(M::mv("receive", "D2"))
    .expect(M::s.holder == "D1" and not(M::canMove(M::s, { kind: "confirm", d: "D2", k: "" })))

  run oldReportIgnoredTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::stopAs("D1"))
    .then(M::mv("release", "D1"))
    .then(M::mv("deliverRelease", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("deliverReport", "D1"))
    .expect(M::p3 and not(M::s.done))

  run lostAnswerAdoptedTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::loseAnswerOf("D1"))
    .expect(M::p2)

  run noRelaunchAfterCrashTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("confirm", "D1"))
    .expect(not(M::canMove(M::s, { kind: "launch", d: "D1", k: "" })) and M::p1w)

  run inFlightRelaunchDedupedTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("start", "D1"))
    .expect(M::p1w and M::p1a)

  run releaseWaitsForAgentTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::stopAs("D1"))
    .expect(not(M::canMove(M::s, { kind: "release", d: "D1", k: "" })))

  run takeOfRemovedRefusedTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::changePlanTo("removed"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .expect(M::p4 and M::s.holder == "")

  run voidedInputPassesComparisonNowRefusedTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::changePlanTo("voided"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .expect(M::p4 and M::s.holder == "")

  run reopenKeepsHolderTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::reopenAs)
    .then(M::mv("seeEnd", "D1"))
    .then(M::mv("adopt", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .expect(M::p1w and M::p3 and M::s.holder == "D1" and M::s.live.exists(x => x.a == 2))

  run nextLaunchAfterSeenEndTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::dieAs("D1"))
    .then(M::mv("seeEnd", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .expect(M::p1w and M::s.live.exists(x => x.a == 1 and x.ln == 1))

  run olderLaunchReportRefusedTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("seeEnd", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .expect(M::p7 and not(M::s.done))

  run newCheckRefusedWhileDaemonDownTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::mvk("checkTake", "D1", "K1"))
    .then(M::mvk("checkLaunch", "D1", "K1"))
    .then(M::crashAs("D1"))
    .then(M::checkFailAs("K1"))
    .expect(M::p5 and not(M::canMove(M::s, { kind: "checkTake", d: "D2", k: "K2" })))

  run unconfirmedCheckCannotStartTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::mvk("checkTake", "D1", "K1"))
    .then(M::mvk("checkLaunch", "D1", "K1"))
    .then(M::mvk("checkTake", "D2", "K2"))
    .then(M::checkFailAs("K1"))
    .expect(M::p5 and not(M::canMove(M::s, { kind: "checkLaunch", d: "D2", k: "K2" })))

  run cancelledCheckRoundClosesTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::mvk("checkTake", "D1", "K1"))
    .then(M::mvk("checkLaunch", "D1", "K1"))
    .then(M::mvk("checkTake", "D2", "K2"))
    .then(M::mvk("checkLaunch", "D2", "K2"))
    .then(M::checkFailAs("K2"))
    .then(M::cancelAs("K1"))
    .then(M::mv("closeRound", "D1"))
    .expect(M::p6 and M::s.attempt == 2)

  run mergeBlockedWithoutIndependentTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::cancelAs("K1"))
    .then(M::mvk("checkTake", "D2", "K2"))
    .then(M::mvk("checkLaunch", "D2", "K2"))
    .then(M::mvk("checkPass", "D2", "K2"))
    .expect(not(M::canMove(M::s, { kind: "merge", d: "D1", k: "" })) and M::p8)

  run mergeWithBothChecksTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::mvk("checkTake", "D1", "K1"))
    .then(M::mvk("checkLaunch", "D1", "K1"))
    .then(M::mvk("checkPass", "D1", "K1"))
    .then(M::mvk("checkTake", "D2", "K2"))
    .then(M::mvk("checkLaunch", "D2", "K2"))
    .then(M::mvk("checkPass", "D2", "K2"))
    .then(M::mv("merge", "D1"))
    .expect(M::p8 and M::s.merged)

  run reopenShapeAskSaysNoTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::reopenAs)
    .then(M::mv("adopt", "D1"))
    .then(M::mv("confirm", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .then(M::mv("work", "D1"))
    .then(M::mv("launchStale", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("ask", "D1"))
    .expect(M::p1w and not(M::p1) and not(M::canMove(M::s, { kind: "work", d: "D1", k: "" })))
}
