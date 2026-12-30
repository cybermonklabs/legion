// -*- mode: Bluespec; -*-
module way_a_refusal_test {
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

  // N3: r1 takes the empty mailbox for damage: it writes again on its own number, and is refused each time.
  run emptyAsDamageTest =
    agedOutU6.then(check("r1", "s1"))
      .then(if (FAULT == "empty-as-damage") again("r1", "s1").then(again("r1", "s1")).then(again("r1", "s1"))
        .then(again("r1", "s1")) else noStep)
      .expect(MailGoesOn)

  // Fault 3: a refusal counted as done drops u6 for s1, and then for s2; the slice's place passes u6.
  run refusalDoneTest =
    agedOutU6.then(handle("r1", "s2", false)).then(pushAny).then(storeAny).then(wk("r1")).expect(AtLeastOnce)
  // Without the gap, r2 passes u4 for s2 silently.
  run listEndedTest = listEnded.expect(AtLeastOnce)

  // G0, a variant of the model, not of the form: if a read by number could load a copy whose index block cannot be
  // loaded, step 4 would read r1's own copy 1, take the refusal for a lag and append on its own number again, refused
  // each time.
  run noIndexReadableTest =
    indexLostU4
      .then(if (FAULT == "noindex-readable") check("r1", "s1").then(again("r1", "s1")).then(again("r1", "s1"))
        .then(again("r1", "s1")).then(again("r1", "s1")) else noStep)
      .expect(MailGoesOn)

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

  // F1: the stream is full when r1's copy of u3 for s1 arrives. Taken as refused for good, the copy is passed; once
  // room returns, s2's copy is stored and the slice's place passes u3, which s1 does not hold.
  run fullForGoodTest =
    initProfile("allMeet").then(publish("B")).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(handle("r1", "s1", false)).then(pushAny).then(fill).then(storeAny).then(room)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(pushAny)
      .then(storeAny).then(wk("r1"))
      .expect(AtLeastOnce)

  // AgedOut's case: r1 appends u6 for s1 on condition 0 naming its own number.
  run agedOutCaseTest =
    agedOutU6.then(check("r1", "s1"))
      .then(resend("r1", "s1")).then(pushAny).then(storeAny)
      .expect(agedOutSeen and allHold)

  // The hub's build answers an error for an index that cannot be loaded: r1's write of u4 waits, with its condition,
  // until the index is repaired, and is then stored after copy 1.
  run lostIndexCaseTest =
    indexLostU4.then(repair).then(resend("r1", "s1")).then(pushAny).then(storeAny)
      .expect(allHold and copiesOf("s1").size() == 2 and ghost.alerts == 0)
  // U1, upstream's answer 0: the resend is stored at 3 naming 0, and a walk back from s1's newest copy never reaches
  // u4's copy.
  run resendOverLostIndexTest = resendOverLostIndex.expect(WalkBackComplete)
  // The hub's build refuses the resend with an error, and it waits with its condition.
  run resendOverLostIndexCaseTest =
    resendOverLostIndex.expect(allHold and copiesOf("s1").size() == 2 and nodes.get("r1").pend.get("s1").st == "retry")

  // T5's rule: r2 finds no list of s2 that counted at place 4 and gives s2 a gap from there; u4 is told as missing.
  run listEndedCaseTest = listEnded.expect(allHold and ghost.gaps.exists(g => g._1 == "s2") and bkt.pseq == 5)
  run unreadableStopCaseTest = badU3.then(wk("r1")).expect(badEntrySeen and allHold and bkt.pseq == 2)
  run unreadableCaseTest =
    badU3.then(wk("r1")).then(readable)
      .then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(pushAny).then(storeAny)
      .then(wk("r1"))
      .expect(allHold and bkt.pseq == 3 and copiesOf("s1").size() == 1 and copiesOf("s2").size() == 1)
  // Fault E1 passes the message that it cannot read: the place passes u3, which neither session holds.
  run passUnreadableTest =
    badU3
      .then(if (FAULT == "pass-unreadable") handle("r1", "s1", false).then(handle("r1", "s2", false))
        .then(wk("r1")) else noStep)
      .expect(AtLeastOnce)

  // Rights' case: s2's copies under two hashes, r1's late copy under the old one and r2's under the new one.
  run rightsCaseTest =
    initProfile("rights")
      .then(s2GetsU3).then(pushAny).then(pause("r1"))
      .then(close)
      .then(takeover("r2")).then(readList("r2", false))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(rehash("s2")).then(publish("B"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(storeAny)
      .then(pushAny).then(storeAny).then(check("r2", "s2"))
      .then(resend("r2", "s2")).then(pushAny).then(storeAny)
      .expect(rightsChangeSeen and allHold)
}
