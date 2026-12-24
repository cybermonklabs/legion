// -*- mode: Bluespec; -*-
/// The instances of task_take the checks run. Each allows three faults.

/// Every rule of brief version 9, with crashed daemons coming back.
module task_take_all {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// A crashed daemon may never come back; a person releases after the old agents ended and the old daemon is fenced.
module task_take_person {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "PERSON", "PERSON-check", "FENCE"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Crashed daemons come back, and a person may also release.
module task_take_person_restart {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "PERSON", "PERSON-check", "FENCE"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// A person releases while an old agent may still run.
module task_take_person_nocheck {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "PERSON", "FENCE"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// A person releases without evidence that the old daemon can start nothing more.
module task_take_person_nofence {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// A repeated take after a release brings back the old grant.
module task_take_no_rid {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "PERSON", "PERSON-check", "FENCE"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// The daemon launches on its record without Dispatch's confirmation.
module task_take_no_confirm {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "PERSON", "PERSON-check", "FENCE"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// A released check of the waiting set cannot be taken again in its round.
module task_take_no_retake {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "CANCELWAIT", "CANCELNOPASS", "INDEP", "PERSON", "PERSON-check", "FENCE"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// A crashed daemon may never come back, and no one releases its task.
module task_take_no_restart {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-exist (check and key).
module task_take_no_exist {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-take.
module task_take_no_take {
  import task_take(RULES = Set("R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-attempt.
module task_take_no_attempt {
  import task_take(RULES = Set("R-take", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-idem.
module task_take_no_idem {
  import task_take(RULES = Set("R-take", "R-attempt", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-exist-check.
module task_take_no_exist_check {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-exist-key.
module task_take_no_exist_key {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-seen.
module task_take_no_seen {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-stop.
module task_take_no_stop {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-down.
module task_take_no_down {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-old.
module task_take_no_old {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but DSET.
module task_take_no_dset {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but REV.
module task_take_no_rev {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but REVPASS.
module task_take_no_revpass {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but NEWEST.
module task_take_no_newest {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but CORDER.
module task_take_no_corder {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but CANCELWAIT.
module task_take_no_cancelwait {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELNOPASS", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but CANCELNOPASS.
module task_take_no_cancelnopass {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "INDEP"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but INDEP.
module task_take_no_indep {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}
