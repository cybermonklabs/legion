// -*- mode: Bluespec; -*-
module way_a_refusal_2_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }

  // N3: r1 takes the empty mailbox for damage: it writes again on its own number, and is refused each time.
  run emptyAsDamageTest =
    agedOutU6.then(check("r1", "s1"))
      .then(if (FAULT == "empty-as-damage") again("r1", "s1").then(again("r1", "s1")).then(again("r1", "s1"))
        .then(again("r1", "s1")) else noStep)
      .expect(MailGoesOn)

  // L1: the slice is behind when s1's list is written again, and the older list ages out. r2 takes over at place 0,
  // counts the list written again from its own number, finds no list of s1 before u3, and passes u3, which s1 followed
  // when the log stored it.
  run listNotKeptTest =
    initProfile("behindList").then(publish("B")).then(rewrite("s1"))
      .then(if (FAULT == "list-not-kept") expire.then(takeover("r2")).then(handle("r2", "s1", false))
        .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
          .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
            .then(pushAny).then(storeAny).then(handle("r2", "s2", false)).then(wk("r2")) else noStep)
      .expect(AtLeastOnce)

  // AgedOut's case: r1 appends u6 for s1 on condition 0 naming its own number.
  run agedOutCaseTest =
    agedOutU6.then(check("r1", "s1"))
      .then(resend("r1", "s1")).then(pushAny).then(storeAny)
      .expect(agedOutSeen and allHold)
  run unreadableCaseTest =
    badU3.then(wk("r1")).then(readable)
      .then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(pushAny).then(storeAny)
      .then(wk("r1"))
      .expect(allHold and bkt.pseq == 3 and copiesOf("s1").size() == 1 and copiesOf("s2").size() == 1)
}
