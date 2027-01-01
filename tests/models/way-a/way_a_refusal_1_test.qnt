// -*- mode: Bluespec; -*-
module way_a_refusal_1_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  // r1's copy of A for s1 is stored, but r1 hears "refused, no number". It sends it again on the same condition; the
  // store refuses that, naming the copy's number; r1 reads that copy, finds its own, and goes on: one copy, and r1 has
  // passed A.
  run landedNoNumberCaseTest =
    initProfile("tinyNoNum").then(publish("A")).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(all {
        wire.exists(w => w.stage != "client"),
        nondet w = wire.filter(x => x.stage != "client").oneOf() storeApply(w, true, false, true),
      })
      .then(resend("r1", "s1")).then(pushAny).then(storeAny).then(check("r1", "s1"))
      .expect(allHold and mbox.copies.size() == 1 and nodes.get("r1").pend.get("s1").st == "idle"
        and nodes.get("r1").sc.get("s1") == 3)

  // Fault 2: r1 copies u3 for s2 while P is public and pauses with the copy in flight. P closes; r2 takes over, skips
  // u3 for s2, s2's rights get a new hash, and r2 writes u5 under the new name on condition 0. r1's late copy lands
  // under the old name first; with the condition on the exact subject, r2's copy is stored too and names no copy before.
  run exactSubjectTest =
    initProfile("rights").then(s2GetsU3).then(pushAny).then(pause("r1")).then(close).then(takeover("r2"))
      .then(readList("r2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(handle("r2", "s2", false)).then(rehash("s2")).then(publish("B")).then(handle("r2", "s2", false))
      .then(handle("r2", "s2", false)).then(storeAny).then(pushAny).then(storeAny)
      .expect(ChainIntact)

  // N4': r2 takes over before r1's late copy of u3 for s1 lands; the copy's body then cannot be read. r2's write is
  // refused naming that copy's number, above r2's own; r2 takes 0 as its condition, and is refused each time.
  run zeroOnNamedTest =
    initProfile("unloadable").then(publish("B")).then(takeover("r2")).then(handle("r1", "s1", false))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny).then(damage("s1"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(pushAny)
      .then(storeAny).then(check("r2", "s1"))
      .then(if (FAULT == "zero-on-named") again("r2", "s1").then(again("r2", "s1")).then(again("r2", "s1"))
        .then(again("r2", "s1")) else noStep)
      .expect(MailGoesOn)
  run unreadableStopCaseTest = badU3.then(wk("r1")).expect(badEntrySeen and allHold and bkt.pseq == 2)
}
