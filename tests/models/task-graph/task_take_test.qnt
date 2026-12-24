// -*- mode: Bluespec; -*-
/// Scripted runs of task_take: each rule's break with the rule left out, and the same runs with every rule.

module task_take_test_no_take {
  import task_take(RULES = Set("R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"

  run secondTakeGrantedTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D1"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .expect(not(M::p1) and M::p1a)

  run bothInOneStepTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D1"))
    .then(M::mv("take", "D2"))
    .then(M::takeBoth)
    .then(M::mv("receive", "D1"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .expect(M::p1 and M::p1a and not(M::canMove(M::s, { kind: "launch", d: "D1", k: "" })))
}

module task_take_test_no_attempt {
  import task_take(RULES = Set("R-take", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"

  run oldReportCountsTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::stopAs("D1"))
    .then(M::mv("read", "D1"))
    .then(M::mv("release", "D1"))
    .then(M::mv("deliverRelease", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("deliverReport", "D1"))
    .expect(not(M::p3))
}

module task_take_test_no_old {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"

  run oldReportAppliedTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::stopAs("D1"))
    .then(M::mv("read", "D1"))
    .then(M::mv("release", "D1"))
    .then(M::mv("deliverRelease", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("deliverReport", "D1"))
    .expect(not(M::p3))
}

module task_take_test_no_idem {
  import task_take(RULES = Set("R-take", "R-attempt", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"

  run lostAnswerStrandsTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::loseAnswerOf("D1"))
    .expect(not(M::p2))
}

module task_take_test_no_record {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"

  run launchBeforeRecordTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::dieAs("D1"))
    .then(M::mv("adopt", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .expect(M::p1 and M::p2)
}

module task_take_test_no_exist {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"

  run relaunchAfterCrashTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .expect(not(M::p1) and not(M::p1a))
}

module task_take_test_no_exist_key {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"

  run inFlightRelaunchTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("start", "D1"))
    .expect(not(M::p1) and not(M::p1a))
}

module task_take_test_no_exist_check {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"

  run keyAloneHoldsTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .expect(M::p1 and M::p1a)
}

module task_take_test_no_seen {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"

  run relaunchUnseenKeyHoldsTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("start", "D1"))
    .expect(M::p1)
}

module task_take_test_no_seen_key {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"

  run relaunchUnseenTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("start", "D1"))
    .expect(not(M::p1) and not(M::p1a))
}

module task_take_test_no_stop {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"

  run releaseWhileAgentRunsTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::stopAs("D1"))
    .then(M::mv("read", "D1"))
    .then(M::mv("release", "D1"))
    .then(M::mv("deliverRelease", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .expect(not(M::p1) and M::p1a)
}

module task_take_test_no_down {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"

  run launchWithoutYesTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .expect(not(M::p3))
}

module task_take_test_no_plan {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM"), MAX_FAULTS = 3) as M from "./task_take"

  run takeOfRemovedTaskTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::changePlanTo("removed"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .expect(not(M::p4))
}

module task_take_test_page {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM"), MAX_FAULTS = 3) as M from "./task_take"

  run voidedInputPassesComparisonTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::changePlanTo("voided"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .expect(not(M::p4))

  run reopenedInputRefusedTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::changePlanTo("reopened"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .expect(M::p4 and M::s.holder == "")

  run removedRefusedTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::changePlanTo("removed"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .expect(M::p4 and M::s.holder == "")
}

module task_take_test_no_dset {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"

  run newCheckWhileDaemonDownTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::mvk("checkTake", "D1", "K1"))
    .then(M::crashAs("D1"))
    .then(M::checkFailAs("K1"))
    .then(M::mvk("checkTake", "D2", "K2"))
    .expect(not(M::p5))
}

module task_take_test_no_rid {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "CONFIRM", "R-ready", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"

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
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("read", "D1"))
    .then(M::mv("retake", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .expect(not(M::p1))
}

module task_take_test_no_confirm {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "R-ready", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"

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
    .then(M::mv("restart", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::downAs)
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .expect(not(M::p1) and M::p1a)
}

module task_take_test_no_restart {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"

  run deadDaemonStrandsTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::crashAs("D1"))
    .expect(not(M::p2))

  run roundWaitsForDeadCheckTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::mvk("checkTake", "D1", "K1"))
    .then(M::mvk("checkTake", "D2", "K2"))
    .then(M::checkFailAs("K2"))
    .then(M::crashAs("D1"))
    .then(M::checkDiesAs("K1"))
    .expect(not(M::canMove(M::s, { kind: "closeRound", d: "D1", k: "" })) and not(M::canMove(M::s, { kind: "checkRelaunch", d: "D1", k: "K1" })))
}

module task_take_test_person {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "DSET", "RID", "CONFIRM", "R-ready", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"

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
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::crashAs("D1"))
    .expect(not(M::canMove(M::s, { kind: "personRelease", d: "D1", k: "" })) and M::p2)

  run roundFinishesThroughReleaseTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::mvk("checkTake", "D1", "K1"))
    .then(M::mvk("checkTake", "D2", "K2"))
    .then(M::checkFailAs("K2"))
    .then(M::crashAs("D1"))
    .then(M::checkDiesAs("K1"))
    .then(M::mvk("personReleaseCheck", "D1", "K1"))
    .then(M::mvk("checkTake", "D2", "K1"))
    .then(M::mvk("checkPass", "D2", "K1"))
    .then(M::mv("closeRound", "D1"))
    .expect(M::p1 and M::p5 and M::s.attempt == 2 and M::s.holder == "D1")

  run checkReleaseWaitsForAgentTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::mvk("checkTake", "D1", "K1"))
    .then(M::mvk("checkTake", "D2", "K2"))
    .then(M::checkFailAs("K2"))
    .then(M::crashAs("D1"))
    .expect(not(M::canMove(M::s, { kind: "personReleaseCheck", d: "D1", k: "K1" })))
}

module task_take_test_person_nocheck {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "DSET", "RID", "CONFIRM", "R-ready", "PERSON"), MAX_FAULTS = 3) as M from "./task_take"

  run personReleasesEarlyTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("personRelease", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .expect(not(M::p1))

  run personReleasesCheckEarlyTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::mvk("checkTake", "D1", "K1"))
    .then(M::mvk("checkTake", "D2", "K2"))
    .then(M::checkFailAs("K2"))
    .then(M::crashAs("D1"))
    .then(M::mvk("personReleaseCheck", "D1", "K1"))
    .then(M::mvk("checkTake", "D2", "K1"))
    .expect(not(M::p1))
}

module task_take_test_all {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"

  run secondTakeRefusedTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D1"))
    .then(M::mv("take", "D2"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("deliverTake", "D2"))
    .then(M::mv("receive", "D2"))
    .expect(not(M::canMove(M::s, { kind: "launch", d: "D2", k: "" })) and M::p1)

  run bothInOneStepOneWinsTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("read", "D2"))
    .then(M::mv("take", "D1"))
    .then(M::mv("take", "D2"))
    .then(M::takeBoth)
    .then(M::mv("receive", "D1"))
    .then(M::mv("receive", "D2"))
    .expect(M::s.holder == "D1" and not(M::canMove(M::s, { kind: "launch", d: "D2", k: "" })))

  run oldReportIgnoredTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::stopAs("D1"))
    .then(M::mv("read", "D1"))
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
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("restart", "D1"))
    .expect(not(M::canMove(M::s, { kind: "launch", d: "D1", k: "" })) and M::p1)

  run inFlightRelaunchDedupedTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::crashAs("D1"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("start", "D1"))
    .expect(M::p1 and M::p1a)

  run releaseWaitsForAgentTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::stopAs("D1"))
    .then(M::mv("read", "D1"))
    .expect(not(M::canMove(M::s, { kind: "release", d: "D1", k: "" })))

  run takeOfRemovedRefusedTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::changePlanTo("removed"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .expect(M::p4)

  run voidedInputRefusedWithReadyTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::changePlanTo("voided"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .expect(M::p4)

  run reopenKeepsHolderTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::reopenAs)
    .then(M::mv("seeEnd", "D1"))
    .then(M::mv("adopt", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .expect(M::p1 and M::p3 and M::s.holder == "D1" and M::s.live.exists(x => x.a == 2))

  run relaunchAfterSeenEndTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::dieAs("D1"))
    .then(M::mv("seeEnd", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .expect(M::p1 and M::s.live.exists(x => x.a == 1))

  run newCheckRefusedWhileDaemonDownTest =
    M::init
    .then(M::mv("read", "D1"))
    .then(M::mv("take", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::mv("launch", "D1"))
    .then(M::mv("start", "D1"))
    .then(M::mv("report", "D1"))
    .then(M::mv("deliverReport", "D1"))
    .then(M::mvk("checkTake", "D1", "K1"))
    .then(M::crashAs("D1"))
    .then(M::checkFailAs("K1"))
    .expect(M::p5 and not(M::canMove(M::s, { kind: "checkTake", d: "D2", k: "K2" })))
}

module task_take_test_person_restart {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"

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
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("read", "D1"))
    .then(M::mv("retake", "D1"))
    .then(M::mv("deliverTake", "D1"))
    .then(M::mv("receive", "D1"))
    .expect(not(M::canMove(M::s, { kind: "launch", d: "D1", k: "" })) and M::p1)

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
    .then(M::mv("launch", "D2"))
    .then(M::mv("start", "D2"))
    .then(M::mv("restart", "D1"))
    .then(M::mv("receive", "D1"))
    .then(M::downAs)
    .expect(not(M::canMove(M::s, { kind: "launch", d: "D1", k: "" })) and M::p1)
}
