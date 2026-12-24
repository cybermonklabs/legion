// -*- mode: Bluespec; -*-
/// The instances of task_take the checks run. Each allows three faults.

/// The page's rules, with crashed daemons coming back.
module task_take_all {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// The page's rules and R-ready (Dispatch checks readiness at the take).
module task_take_all_ready {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// A crashed daemon may never come back, and no one releases its task.
module task_take_no_restart {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// A crashed daemon may never come back; a person releases its tasks after their agents have ended.
module task_take_person {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "DSET", "RID", "CONFIRM", "R-ready", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// As task_take_person, but the person releases while an old agent may still run.
module task_take_person_nocheck {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "DSET", "RID", "CONFIRM", "R-ready", "PERSON"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// Crashed daemons come back, and a person may also release a down daemon's tasks.
module task_take_person_restart {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// As task_take_person_restart, but a repeated take after a release brings back the old grant.
module task_take_no_rid {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "CONFIRM", "R-ready", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// As task_take_person_restart, but the daemon launches on its record without confirming in Dispatch.
module task_take_no_confirm {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "R-ready", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// Every rule but R-take.
module task_take_no_take {
  import task_take(RULES = Set("R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// Every rule but R-attempt.
module task_take_no_attempt {
  import task_take(RULES = Set("R-take", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// Every rule but R-idem.
module task_take_no_idem {
  import task_take(RULES = Set("R-take", "R-attempt", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// Every rule but R-record.
module task_take_no_record {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// Every rule but R-exist-check.
module task_take_no_exist_check {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// Every rule but R-exist-key.
module task_take_no_exist_key {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// Every rule but R-seen.
module task_take_no_seen {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// Every rule but R-stop.
module task_take_no_stop {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// Every rule but R-down.
module task_take_no_down {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// Every rule but R-old.
module task_take_no_old {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// Every rule but DSET.
module task_take_no_dset {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// Every rule but R-exist (check and key).
module task_take_no_exist {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-seen", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// Every rule but R-seen and the launch key.
module task_take_no_seen_key {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-stop", "R-plan", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "R-ready"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}

/// Dispatch grants a take without comparing anything.
module task_take_no_plan {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-record", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val liveWitness = M::liveWitness
}
