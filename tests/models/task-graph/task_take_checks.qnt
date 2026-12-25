// -*- mode: Bluespec; -*-
/// The instances of task_take the checks run. Each allows three faults.

/// Every rule of brief version 21, CLOSETASK, rule 13's CONFREADY, and version 34's CHECKREADY and RECONFIRM, with crashed daemons coming back.
module task_take_all {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// A crashed daemon may never come back; a person releases after its agents ended.
module task_take_person {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Crashed daemons come back, and a person may also release.
module task_take_person_restart {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// A person releases while an old agent may still run.
module task_take_person_nocheck {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM", "PERSON"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// A repeated take after a release brings back the old grant.
module task_take_no_rid {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// The daemon launches on its record without Dispatch's confirmation.
module task_take_no_confirm {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Agents work without asking Dispatch.
module task_take_no_agentask {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// The owner's earlier wording: the ask does not name the attempt.
module task_take_ask_noattempt {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// The ask does not check the team.
module task_take_no_askteam {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// The ask checks neither the team nor the attempt.
module task_take_no_askteam_attempt {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// The ask does not check the newest launch.
module task_take_no_asknewest {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// No newest-launch check, and no R-seen.
module task_take_no_asknewest_seen {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// An agent works without an answer while Dispatch is down.
module task_take_no_askwait {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// A released check of the waiting set cannot be taken again in its round.
module task_take_no_retake {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// A crashed daemon may never come back, and no one releases its task.
module task_take_no_restart {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-exist (check and key).
module task_take_no_exist {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// No R-seen, and an existence check that misses a live agent.
module task_take_no_seen_check {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-key", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Mutant: the look may come before the close (daemon and person).
module task_take_no_close {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Rule 8 of brief version 21 as written: the close covers only the closed attempt.
module task_take_no_closetask {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM", "PERSON", "PERSON-check"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Mutant: the open drops the findings held while X was closed.
module task_take_no_findkeep {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Mutant: held findings stay after a new attempt got them.
module task_take_no_findonce {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Control: a daemon that finds its team's task closed does not finish the release.
module task_take_no_finish {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Mutant (rule 13): the confirmation does not check that X is still ready.
module task_take_no_confirm_ready {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Mutant (version 34): a check is confirmed on an attempt of X that is no longer current.
module task_take_no_checkready {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Mutant (version 34): after a refused confirmation the team confirms only with its old revision.
module task_take_no_reconfirm {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Control (version 34): after a refused confirmation the team releases X.
module task_take_refuse_release {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "REFUSEREL"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-take.
module task_take_no_take {
  import task_take(RULES = Set("R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-attempt.
module task_take_no_attempt {
  import task_take(RULES = Set("R-take", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-idem.
module task_take_no_idem {
  import task_take(RULES = Set("R-take", "R-attempt", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-exist-check.
module task_take_no_exist_check {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-exist-key.
module task_take_no_exist_key {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-seen.
module task_take_no_seen {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-stop.
module task_take_no_stop {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-down.
module task_take_no_down {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but R-old.
module task_take_no_old {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but DSET.
module task_take_no_dset {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but REV.
module task_take_no_rev {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but REVPASS.
module task_take_no_revpass {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but NEWEST.
module task_take_no_newest {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but CORDER.
module task_take_no_corder {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but CANCELWAIT.
module task_take_no_cancelwait {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELNOPASS", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but CANCELNOPASS.
module task_take_no_cancelnopass {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "INDEP", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}

/// Every rule but INDEP.
module task_take_no_indep {
  import task_take(RULES = Set("R-take", "R-attempt", "R-idem", "R-exist-check", "R-exist-key", "R-seen", "R-stop", "R-down", "R-old", "RESTART", "DSET", "RID", "CONFIRM", "REV", "REVPASS", "NEWEST", "CORDER", "RETAKE", "CANCELWAIT", "CANCELNOPASS", "AGENTASK", "ASKNEWEST", "ASKTEAM", "ASKATTEMPT", "ASKWAIT", "CLOSE", "CLOSETASK", "FINDKEEP", "FINDONCE", "FINISH", "CONFREADY", "CHECKREADY", "RECONFIRM"), MAX_FAULTS = 3) as M from "./task_take"
  action init = M::init
  action step = M::step
  val p1w = M::p1w
  val p1 = M::p1
  val p1a = M::p1a
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val p11 = M::p11
  val liveWitness = M::liveWitness
  val mergeWitness = M::mergeWitness
}
