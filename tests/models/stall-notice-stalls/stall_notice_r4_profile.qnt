// Isolated profiles of the exact R4 scenario families used by the CI and deep checks.
module stall_notice_r4_ci {
  import stall_notice_stalls(DEEP = false) as R from "./stall_notice_stalls"
  action init = R::ciInit
  action step = R::ciStep
  val safety = R::r4Safety
}

module stall_notice_r4_standing {
  import stall_notice_stalls(DEEP = false) as R from "./stall_notice_stalls"
  action init = R::scenarioInit(Set("standing"))
  action step = R::ciStep
  val safety = R::r4Safety
}

module stall_notice_r4_parent {
  import stall_notice_stalls(DEEP = false) as R from "./stall_notice_stalls"
  action init = R::scenarioInit(Set("parent"))
  action step = R::ciStep
  val safety = R::r4Safety
}

module stall_notice_r4_phase {
  import stall_notice_stalls(DEEP = false) as R from "./stall_notice_stalls"
  action init = R::scenarioInit(Set("phase"))
  action step = R::ciStep
  val safety = R::r4Safety
}

module stall_notice_r4_repair {
  import stall_notice_stalls(DEEP = false) as R from "./stall_notice_stalls"
  action init = R::scenarioInit(Set("repair"))
  action step = R::ciStep
  val safety = R::r4Safety
}

module stall_notice_r4_head {
  import stall_notice_stalls(DEEP = false) as R from "./stall_notice_stalls"
  action init = R::scenarioInit(Set("head"))
  action step = R::ciStep
  val safety = R::r4Safety
}

module stall_notice_r4_generation {
  import stall_notice_stalls(DEEP = false) as R from "./stall_notice_stalls"
  action init = R::scenarioInit(Set("generation"))
  action step = R::ciStep
  val safety = R::r4Safety
}

module stall_notice_r4_restart {
  import stall_notice_stalls(DEEP = false) as R from "./stall_notice_stalls"
  action init = R::scenarioInit(Set("restart"))
  action step = R::ciStep
  val safety = R::r4Safety
}

module stall_notice_r4_partial {
  import stall_notice_stalls(DEEP = false) as R from "./stall_notice_stalls"
  action init = R::scenarioInit(Set("partial"))
  action step = R::ciStep
  val safety = R::r4Safety
}

module stall_notice_r4_approval {
  import stall_notice_stalls(DEEP = false) as R from "./stall_notice_stalls"
  action init = R::scenarioInit(Set("approval"))
  action step = R::ciStep
  val safety = R::r4Safety
}

module stall_notice_r4_contexts {
  import stall_notice_stalls(DEEP = true) as R from "./stall_notice_stalls"
  action init = R::scenarioInit(Set("contexts"))
  action step = R::ciStep
  val safety = R::r4Safety
}

module stall_notice_r4_recur {
  import stall_notice_stalls(DEEP = true) as R from "./stall_notice_stalls"
  action init = R::scenarioInit(Set("recur"))
  action step = R::ciStep
  val safety = R::r4Safety
}

module stall_notice_r4_hold {
  import stall_notice_stalls(DEEP = true) as R from "./stall_notice_stalls"
  action init = R::scenarioInit(Set("hold"))
  action step = R::ciStep
  val safety = R::r4Safety
}

module stall_notice_r4_deep {
  import stall_notice_stalls(DEEP = true) as R from "./stall_notice_stalls"
  action init = R::deepInit
  action step = R::ciStep
  val safety = R::r4Safety
}

module stall_notice_r4_forward {
  import stall_notice_stalls(DEEP = false) as R from "./stall_notice_stalls"
  action init = R::scenarioInit(Set("forward"))
  action step = R::ciStep
  val safety = R::r4Safety
}

module stall_notice_r4_app {
  import stall_notice_stalls(DEEP = false) as R from "./stall_notice_stalls"
  action init = R::scenarioInit(Set("app"))
  action step = R::ciStep
  val safety = R::r4Safety
}

// Same receipt probe in each temporal instance: it must miss at CI and reach at deep.
module stall_notice_r4_ci_live {
  import stall_notice_stalls(DEEP = false) as R from "./stall_notice_stalls"
  action init = R::liveInit
  action step = R::liveStep
  val receiptAfterMoveRestart = R::d.moved and R::d.restarted and R::rec.phase == "reviewing"
    and R::rec.launches.get("tester") > 0 and R::d.receipts.exists(r => r.role == "reviewer")
}

module stall_notice_r4_deep_live {
  import stall_notice_stalls(DEEP = true) as R from "./stall_notice_stalls"
  action init = R::liveInit
  action step = R::liveStep
  val receiptAfterMoveRestart = R::d.moved and R::d.restarted and R::rec.phase == "reviewing"
    and R::rec.launches.get("tester") > 0 and R::d.receipts.exists(r => r.role == "reviewer")
}
