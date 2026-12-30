// Probes of a log that loses its end under one identity while an owner runs. SOURCE and PROFILE are put in by the runner.
module lossProbes {
  import wayA.* from "./SOURCE"
  import wayARuns.* from "./SOURCE"

  action h(s: str): bool = handle("r1", s, false)
  action copy(s: str): bool = h(s).then(pushAny).then(storeAny)
  action listsRead: bool = initProfile("PROFILE").then(h("s1")).then(h("s1")).then(h("s2")).then(h("s2")).then(wk("r1"))

  // The search's trace without the steps that change nothing in it: s1 has read the old entry 2, and s2 reads the new.
  run p1ReadBeforeLoss =
    initProfile("PROFILE").then(h("s1")).then(h("s1")).then(logCut(1)).then(publish("A")).then(h("s2")).then(h("s2"))
      .then(wk("r1")).expect(not(AtLeastOnce) and bkt.pseq == 2 and not(bkt.sign) and not(held("s1", env.uid)))
  // The place is written before the loss, and the new message takes its number.
  run p2PlaceBeforeLoss =
    listsRead.then(logCut(1)).then(publish("A")).expect(not(AtLeastOnce) and bkt.pseq == 2 and not(bkt.sign))

  // One round: the place is 2. The owner reads 3, the log loses 3, two new messages take 3 and 4, and the owner reads 4.
  action midRound: bool =
    listsRead.then(publish("B")).then(copy("s1")).then(copy("s2")).then(logCut(2)).then(publish("A")).then(publish("B"))
      .then(copy("s1")).then(copy("s2"))
  // The look at the old place, right before the new one is written: the entry there is the one that was read.
  run p3LookBeforeWriteFindsNothing =
    midRound.expect(bkt.pseq == 2 and log.last == 4 and ent(2).uid == 2 and mbox.copies.map(c => c.uid) == Set(3, 5))
  // The next look, at the new place: the entry there is the one that was read. Message 4 at number 3 has no copy, and
  // nobody is told.
  run p4NextLookFindsNothing =
    midRound.then(wk("r1")).expect(bkt.pseq == 4 and ent(4).uid == 5 and copyAt(newestAt("s1")).uid == 5
      and ent(3).uid == 4 and toGet("s1", 4) and not(held("s1", 4)) and toGet("s2", 4) == ghost.due.get(4).contains("s2")
      and not(held("s2", 4)) and not(bkt.sign) and ghost.told == Set() and ghost.gaps == Set()
      and mbox.copies.forall(c => c.gapTo == 0) and not(AtLeastOnce))
  // The same with the look of a takeover, where the profile has one.
  run p5TakeoverFindsNothing =
    midRound.then(wk("r1")).then(r2Takes).expect(bkt.owner == "r2" and not(bkt.sign) and not(AtLeastOnce))
}
