// -*- mode: Bluespec; -*-
module way_a_row_loss_1_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  // r2 writes the missing-row gap at 3 and then the copy of 4 at 4, which names the gap; s1's program, at 0, reads
  // the gap first.
  run goneRowCaseRowTest = goneTakeover.then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false)).then(pushAny)
    .then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and ses.get("s1").place == 4 and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  // Fault zero-row-no-gap: no gap; the copy of 4 names no copy before it, as none stands, and s1's program, at 0,
  // reads past copies 1 and 2 with no notice.
  run zeroRowNoGapFaultRowTest =
    goneTakeover
      .then(if (FAULT == "zero-row-no-gap") handle("r2", "s1", false).then(pushAny).then(storeAny)
        .then(sessRead("s1")) else noStep)
      .expect(LossTold)
  // GapOnce's exception (the search's trace from "rowLoss"): r1 copies 4 (copy 3); a day on, a message comes at 6 and
  // r1 writes s1's row (3), which falls back to 2; s1's program reads copy 3; message 4 and copy 3 end by age; r1's
  // copy of 6 is refused, and r2 takes over. r2 writes the missing-row gap (4), and then a gap entry for 4 (5), as
  // nothing that still stands says that s1 had 4. The loss is told twice, and nothing is lost.
  run agedBeforeSecondGapCaseRowTest = initRowLoss("rowLoss").then(handle("r1", "s1", false)).then(ageLog).then(pushAny)
    .then(storeAny).then(tick(MAXAGE)).then(reconnectAt("r1", CLOCK)).then(ageLog).then(readIds("r1")).then(ageLog)
    .then(publish("A")).then(expireCopy).then(reconnectAt("r2", CLOCK)).then(readList("r1", false))
    .then(writeRow("r1", "s1")).then(rowBack("s1", { num: 2, mlog: 1, mseq: 3, e: 1 })).then(readIds("r2"))
    .then(expireCopy).then(sessRead("s1")).then(ageLog).then(handle("r1", "s1", false)).then(writeM("r1"))
    .then(expireCopy).then(handle("r1", "s1", false)).then(pushAny).then(writeRow("r1", "s1"))
    .then(readList("r2", false)).then(takeover("r2")).then(storeAny).then(writeRow("r1", "s1"))
    .then(missingRowGap("r2", "s1")).then(followTail("r2")).then(handle("r2", "s1", false)).then(pushAny)
    .then(sessRead("s1")).then(storeAny)
    .expect(GapOnce and LossTold and mbox.first == 4 and copyAt(4).gapTo > 0 and copyAt(4).gapLog == 0
      and copyAt(5).gapLog == 1 and copyAt(5).gapTo == 4)
  // Fault began-by-rests-on: list 4 rests on 1, which lies below `began`, so r2 takes the row as never written; its
  // copy of 5 names none, and s1's program, at 0, reads past copy 1 with no notice.
  run beganByRestsOnFaultRowTest =
    initBegan("rowBegan").then(takeover("r2")).then(publish("A"))
      .then(if (FAULT == "began-by-rests-on") handle("r2", "s1", false).then(pushAny).then(storeAny)
        .then(sessRead("s1")) else noStep)
      .expect(LossTold)
  // "rowBeganLost": r2 starts at 3, which `began` names; the newest list at or below it, 1, lies below, so the missing
  // row was not lost: rule B raises s1's number to the mailbox's newest (2), and r2's copy of 4 names it.
  run beganLostCaseRowTest = initBegan("rowBeganLost").then(takeover("r2")).then(handle("r2", "s1", false)).then(pushAny)
    .then(storeAny).then(sessRead("s1")).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and bkt.began == (1, 3) and mbox.copies.forall(c => c.gapTo == 0) and copyAt(3).prev == 2)
  run rowLostGoneCaseRowTest = goneWhileSent
    .expect(NoRepeat and mbox.copies.size() == 2 and copyAt(2).gapTo > 0 and copyAt(2).prev == 1
      and nodes.get("r2").pend.get("s1").st == "idle" and nodes.get("r2").sc.get("s1") == 3)
}
