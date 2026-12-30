






module wayALossInRound {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a"

  action takes(s: str): bool = handle("r1", s, false)
  action copies(s: str): bool = takes(s).then(pushAny).then(storeAny)
  def lookFindsNothing(place: int, uid: int): bool = bkt.pseq == place and log.last >= place and ent(place).uid == uid


  action placeIsTwo: bool =
    initProfile("cutCases").then(takes("s1")).then(takes("s1")).then(takes("s2")).then(takes("s2")).then(wk("r1"))


  action oneRound: bool =
    placeIsTwo.then(publish("B")).then(copies("s1")).then(copies("s2")).then(logCut(2)).then(publish("A"))
      .then(publish("B")).then(copies("s1")).then(copies("s2"))

  val lostInSilence: bool = not(AtLeastOnce) and not(bkt.sign) and ent(3).uid == 4 and ghost.told == Set()
    and ghost.gaps == Set() and mbox.copies.forall(c => c.gapTo == 0)
    and SESSIONS.forall(s => toGet(s, 4) and not(held(s, 4)))


  run lossInRoundFirstLookFinding = oneRound.expect(lookFindsNothing(2, 2))

  run lossInRoundFinding = oneRound.then(wk("r1")).expect(lookFindsNothing(4, 5) and lostInSilence)

  run lossInRoundTakeoverFinding = oneRound.then(wk("r1")).then(r2Takes).expect(bkt.owner == "r2" and lostInSilence)
}
