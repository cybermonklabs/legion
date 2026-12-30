// Probes of the red case and the red control.
module caseProbes {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a"
  import wayAReadService.* from "./way_a"

  // s1 is handed over at 3, so nothing on topic A is due to it at 4: the owner passes the message for s1.
  action sameLog: bool =
    rsHandoverTwice("listHandoverCut").then(logCut(3)).then(publish("A"))
  run c1NoneDueToOldSession = sameLog.expect(not(toGet("s1", env.uid)) and toGet("s2", env.uid))
  run c2SameLogPassed =
    sameLog.then(rsPass("s1")).then(rsCopy("s2")).then(wk("r1")).then(rsHandoverBack)
      .expect(rsListChecks and log.last == 5 and ent(5).topic == "s2" and ent(5).fw == 3 and ent(5).ofSeq == 1)

  action settled: bool =
    initProfile("readFull").then(takeBackup).then(rsRestoreMailbox).then(rsMailPublish("s1a", 1, 0, Map(), 0))
      .then(rsTake("r1", "s1a", "mail")).then(rsSettle("r1", "s1a", "mail"))
  // On the copy with fault `restored-mailbox-id-kept`: the write itself, and that the answer does not go out behind it.
  run c3WrongAtWrite = settled.expect(not(RSRoomByRightPair) and rs.records.get("s1").mailboxId == 1
    and rs.records.get("s1").gaps.map(g => g.mailboxId) == Set(1))
  run c4NoAnswer = settled.then(rsMake("r1", "s1a", "mail")).expect(rs.outbox == Set())
  run c5FormAtWrite = settled.expect(RSRoomByRightPair and rs.records.get("s1").mailboxId == 2
    and rs.records.get("s1").gaps.map(g => g.mailboxId) == Set(2))
}
