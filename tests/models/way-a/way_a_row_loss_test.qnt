// -*- mode: Bluespec; -*-
module way_a_row_loss_test {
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
  run refusedRowKeptCaseRowTest = runningRefused.then(laterCopy).expect(LossTold and copyAt(4).prev == 3)
  // Fault adopt-older-row: r1 takes the older row (1), and its copy of 6 names 1: s1's program, at 1, reads past
  // copies 2 and 3 with no notice.
  run adoptOlderRowFaultRowTest = runningRefused.then(laterCopy).expect(LossTold)
  run runningGoneCaseRowTest = runningGone.then(writeRow("r1", "s1"))
    .expect(LossTold and nodes.get("r1").owe == Set() and mbox.copies.forall(c => c.gapTo == 0)
      and bkt.keys.get("s1") == nodes.get("r1").key.get("s1") and bkt.keys.get("s1").num == 3)
  run runningZeroCaseRowTest = runningZero.then(writeRow("r1", "s1"))
    .expect(NoRepeat and nodes.get("r1").owe == Set() and mbox.copies.forall(c => c.gapTo == 0)
      and bkt.keys.get("s1") == nodes.get("r1").key.get("s1") and bkt.keys.get("s1").e == 1)
  run olderRowCaseRowTest = olderRowGone.then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false)).then(pushAny)
    .then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  // Fault older-row-no-age-check: no gap; r2's copy of 4 is refused, r2 reads its own copy 1, which has ended, and
  // writes again naming 1: s1's program, at 1, reads past copy 2 with no notice.
  run olderRowNoAgeCheckFaultRowTest =
    olderRowGone
      .then(if (FAULT == "older-row-no-age-check") handle("r2", "s1", false).then(pushAny).then(storeAny)
        .then(check("r2", "s1")).then(resend("r2", "s1")).then(pushAny).then(storeAny).then(sessRead("s1")) else noStep)
      .expect(LossTold)
  // The aged starts reach the same ends as the traces whose first steps they stand for.
  run agedOlderRowCaseRowTest = initRowLoss("rowAged").then(takeover("r2")).then(missingRowGap("r2", "s1"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  run agedGoneRowCaseRowTest = initRowLoss("rowAgedZero").then(takeover("r2")).then(missingRowGap("r2", "s1"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and ses.get("s1").place == 4 and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  run renewedRowCaseRowTest = renewedRow.then(renewedLater)
    .expect(LossTold and bkt.keys.get("s1").e == 5 and copyAt(4).prev == 3)
  // Fault renew-without-compare: the renewal writes the row at 1 with list 5, and from then on the row looks right;
  // r2's copy of 6 names 1, and s1's program, at 1, reads past copies 2 and 3 with no notice.
  run renewWithoutCompareFaultRowTest = renewedRow.then(renewedLater).expect(LossTold)
  // A list written again after the takeover (6), and r2's first write only after the copies have ended: list 1 no
  // longer stands, so r2 writes the missing-row gap first, and s1's program reads it.
  run lateReadRowCaseRowTest = initRowLoss("rowRenew").then(sessRead("s1")).then(rowBack("s1", K1)).then(takeover("r2"))
    .then(rewrite("s1")).then(tick(MAXAGE)).then(reconnect("r2")).then(readIds("r2"))
    .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(expireCopy).then(expireCopy).then(expireCopy)
    .then(missingRowGap("r2", "s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(4).gapTo > 0 and ses.get("s1").place == 4)
  // r2's first write is for A: rule B raises its number to 1 with A's mark, so r2 passes A, and its row names 1.
  run judgedAfterBCaseRowTest = copyLandsAfterTakeover.then(handle("r2", "s1", false)).then(writeRow("r2", "s1"))
    .expect(NoRepeat and mbox.copies.size() == 1 and bkt.keys.get("s1").num == 1 and nodes.get("r2").cmp == Set())
  // Fault copied-judged-before-b: r2 judges A by its key before B, and copies it again on 1, the raised number.
  run copiedJudgedBeforeBFaultRowTest =
    copyLandsAfterTakeover.then(handle("r2", "s1", false))
      .then(if (FAULT == "copied-judged-before-b") pushAny.then(storeAny) else noStep)
      .expect(NoRepeat)
  // "rowBegan": the place passed list 4, which lies at or after `began` (2), so the missing row was lost. r2 writes the
  // missing-row gap (2) first, and its copy of 5 names it (3): s1's program reads the gap.
  run beganCaseRowTest = initBegan("rowBegan").then(takeover("r2")).then(missingRowGap("r2", "s1")).then(publish("A"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(2).gapTo > 0 and copyAt(3).prev == 2)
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
  // "rowRestored": s1's list carries first_write, so it is not new; no list of s1 lies at or below the place, and
  // `began` names the log's earlier identity: the missing row was lost. r2 writes the gap (2) before the row and the
  // copy of 2 (3), and s1's program reads the gap.
  run restoredCaseRowTest = initBegan("rowRestored").then(takeover("r2")).then(handle("r2", "s1", false))
    .then(missingRowGap("r2", "s1")).then(writeRow("r2", "s1")).then(publish("A")).then(handle("r2", "s1", false))
    .then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(2).gapTo > 0 and copyAt(3).prev == 2)
  // Fault written-back-as-new: r2 takes the list written back as new and writes the row at 0 with no gap; its copy of
  // 2 names none, and s1's program, at 0, reads past copy 1 with no notice.
  run writtenBackAsNewFaultRowTest =
    initBegan("rowRestored").then(takeover("r2")).then(handle("r2", "s1", false))
      .then(if (FAULT == "written-back-as-new") writeRow("r2", "s1").then(publish("A"))
        .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")) else noStep)
      .expect(LossTold)
  // "rowRestoredNew": the log and the bucket both came back new; r2 starts below s1's list written back at 1, and
  // `began` names the log's present identity. The list is not new (first_write, and copies stand), but nothing was
  // passed under this bucket: no gap, and s1's first row takes the mailbox's newest number (2).
  run restoredNewCaseRowTest = initBegan("rowRestoredNew").then(takeover("r2")).then(handle("r2", "s1", false))
    .then(writeRow("r2", "s1")).then(publish("A")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .then(sessRead("s1")).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and bkt.began == (2, 0) and mbox.copies.forall(c => c.gapTo == 0) and bkt.keys.get("s1").num == 2
      and copyAt(3).prev == 2)
  run firstListCaseRowTest = firstLostTakeover.then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
    .then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .expect(ChainIntact and NoRepeat and mbox.copies.size() == 3 and copyAt(3).prev == 2)
  run firstListEndedCaseRowTest = firstLostEnded.then(check("r2", "s1")).then(resend("r2", "s1")).then(pushAny)
    .then(storeAny).then(sessRead("s1")).expect(LossTold and copyAt(3).prev == 2)
  // Fault first-list-starts-at-zero: at list 1, r2 starts s1's row at 0 and reads no mailbox, and writes the row on 0.
  // Its copy of C goes on 0 at once and names 0: s1's program, at 0, reads past copies 1 and 2 with no notice.
  run firstListAtZeroFaultRowTest =
    firstLostEnded.then(if (FAULT == "first-list-starts-at-zero") sessRead("s1") else noStep).expect(LossTold)
  run agedPubRefusedCaseRowTest = agedPubCopy.expect(LossTold and copyAt(4).prev == 3)
  // Fault adopt-older-row: r1 takes the older row (1), and its copy of 6 names 1: s1's program, at 1, reads past
  // copies 2 and 3 with no notice.
  run agedPubAdoptFaultRowTest = agedPubCopy.expect(LossTold)
  run rowLostGoneCaseRowTest = goneWhileSent
    .expect(NoRepeat and mbox.copies.size() == 2 and copyAt(2).gapTo > 0 and copyAt(2).prev == 1
      and nodes.get("r2").pend.get("s1").st == "idle" and nodes.get("r2").sc.get("s1") == 3)
  run rowLostAgedCaseRowTest = agedWhileSent
    .expect(NoRepeat and mbox.copies.size() == 4 and copyAt(4).gapTo > 0 and copyAt(4).prev == 3
      and nodes.get("r2").pend.get("s1").st == "idle" and nodes.get("r2").sc.get("s1") == 5)
  // Fault row-lost-keeps-mark: the gap leaves r2's mark below A, and r2 copies A again.
  run rowLostKeepsMarkGoneFaultRowTest =
    goneWhileSent.then(if (FAULT == "row-lost-keeps-mark") pushAny.then(storeAny) else noStep).expect(NoRepeat)
  run rowLostKeepsMarkAgedFaultRowTest =
    agedWhileSent.then(if (FAULT == "row-lost-keeps-mark") pushAny.then(storeAny) else noStep).expect(NoRepeat)
  run takeoverReadCaseRowTest = lostAfterTakeover.then(handle("r2", "s1", false)).then(writeRow("r2", "s1"))
    .expect(NoRepeat and mbox.copies.size() == 1 and nodes.get("r2").owe == Set() and nodes.get("r2").cmp == Set()
      and nodes.get("r2").role == "standby" and bkt.keys.get("s1") == ZERO)
  run gapHidesCopyCaseRowTest = gapHidesState
    .expect(NoRepeat and mbox.copies.size() == 3 and nodes.get("r1").pend.get("s1").st == "idle"
      and nodes.get("r1").sc.get("s1") == 3 and nodes.get("r1").key.get("s1").mseq == 2)
  // Fault gap-hides-copy: the tail read and the gap take the mark from the newest entry alone, and r1 copies A again.
  run gapHidesCopyFaultRowTest =
    gapHidesState.then(if (FAULT == "gap-hides-copy") pushAny.then(storeAny) else noStep).expect(NoRepeat)
}
