module notice_delivery_replay_path {
  const PATH: str
  import notice_delivery(BUDGET = { churn: 2, ctrl: 0, losses: 0 }, SKEWS = Set(1)) as M from "./notice_delivery"
  var phase: int
  var requestKeep: int

  action init = all { M::init, phase' = 0, requestKeep' = 0 }

  action carry = {
    nondet r = M::rows.oneOf()
    all { M::carry(r, false, false), requestKeep' = M::keepLeft(r) }
  }

  action sweep = {
    nondet c = M::copies.oneOf()
    if (M::expired(c)) M::drop(c, false) else M::tick
  }

  action step = all {
    phase' = phase + 1,
    if (phase == 3) carry else all {
      requestKeep' = requestKeep,
      any {
        all { phase == 0, M::keepFor, M::role.live == (PATH == "stored" or PATH == "takeover"), M::tellHolder(M::ROLE) },
        all { phase == 1, M::tellHolder(M::CTRL) },
        all { phase == 2, M::raise },
        all { phase == 4, nondet a = M::answers.oneOf() M::answer(a) },
        all { phase == 5, PATH == "kept", M::roleChanges },
        all { phase == 6, PATH == "kept", nondet c = M::copies.oneOf() M::handOver(c) },
        all { phase == 5, PATH == "stored", nondet c = M::copies.oneOf() M::ack(c) },
        all { phase == 6, PATH == "stored", M::tick },
        all { phase == 7, PATH == "stored", nondet p = M::reports.oneOf() M::report(p) },
        all { phase == 5, PATH == "takeover", M::roleChanges },
        all { phase == 6, PATH == "takeover", nondet c = M::copies.oneOf() M::takeover(c) },
        all { phase == 7, PATH == "takeover", M::roleChanges },
        all { phase == 8, PATH == "takeover", nondet c = M::copies.oneOf() M::handOver(c) },
        all { phase >= 5, PATH == "expiry", sweep },
      },
    },
  }

  observation keptCopyExpired = M::copies.exists(c => c.state == M::DROPPED)
}

module notice_delivery_kept_replay {
  import notice_delivery_replay_path(PATH = "kept").*
}

module notice_delivery_stored_replay {
  import notice_delivery_replay_path(PATH = "stored").*
}

module notice_delivery_takeover_replay {
  import notice_delivery_replay_path(PATH = "takeover").*
}

module notice_delivery_expiry_replay {
  import notice_delivery_replay_path(PATH = "expiry").*
}

module notice_delivery_lost_reply_replay {
  import notice_delivery(BUDGET = { churn: 0, ctrl: 0, losses: 1 }, SKEWS = Set(1)) as M from "./notice_delivery"
  var phase: int
  var requestKeep: int

  action init = all { M::init, phase' = 0, requestKeep' = 0 }

  action step = all {
    phase' = phase + 1,
    if (phase == 3) {
      nondet r = M::rows.oneOf()
      all { M::carry(r, false, true), requestKeep' = M::keepLeft(r) }
    } else all {
      requestKeep' = requestKeep,
      any {
        all { phase == 0, M::keepFor, M::role.live, M::tellHolder(M::ROLE) },
        all { phase == 1, M::tellHolder(M::CTRL) },
        all { phase == 2, M::raise },
        all { phase == 4, nondet a = M::answers.oneOf() M::answer(a) },
        all { phase == 5, nondet c = M::copies.oneOf() M::ack(c) },
        all { phase == 6, M::tick },
        all { phase == 7, nondet p = M::reports.oneOf() M::report(p) },
      },
    },
  }
}
