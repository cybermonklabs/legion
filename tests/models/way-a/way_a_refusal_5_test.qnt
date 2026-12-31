// -*- mode: Bluespec; -*-
module way_a_refusal_5_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }

  // G0, a variant of the model, not of the form: if a read by number could load a copy whose index block cannot be
  // loaded, step 4 would read r1's own copy 1, take the refusal for a lag and append on its own number again, refused
  // each time.
  run noIndexReadableTest =
    indexLostU4
      .then(if (FAULT == "noindex-readable") check("r1", "s1").then(again("r1", "s1")).then(again("r1", "s1"))
        .then(again("r1", "s1")).then(again("r1", "s1")) else noStep)
      .expect(MailGoesOn)

  // T5's rule: r2 finds no list of s2 that counted at place 4 and gives s2 a gap from there; u4 is told as missing.
  run listEndedCaseTest = listEnded.expect(allHold and ghost.gaps.exists(g => g._1 == "s2") and bkt.pseq == 5)
  // Fault E1 passes the message that it cannot read: the place passes u3, which neither session holds.
  run passUnreadableTest =
    badU3
      .then(if (FAULT == "pass-unreadable") handle("r1", "s1", false).then(handle("r1", "s2", false))
        .then(wk("r1")) else noStep)
      .expect(AtLeastOnce)
}
