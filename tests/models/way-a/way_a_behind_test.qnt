// -*- mode: Bluespec; -*-
// Scripted runs of module wayABehind. Each passes on the form; each fault's run (`...FaultBehind...`) fails on its
// fault's copy.
module way_a_behind_test {
  import wayABehind.* from "./way_a_behind"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { log' = log, mbox' = mbox, row' = row, mark' = mark, rd' = rd, stops' = stops,
    first' = first, fresh' = fresh, waited' = waited, lost' = lost, signed' = signed, aged' = aged, pre' = pre }

  pure val mA: LEnt = { kind: "msg", topics: Set("A") }
  pure val mB: LEnt = { kind: "msg", topics: Set("B") }
  pure val lAB: LEnt = { kind: "list", topics: Set("A", "B") }
  // B is added between the mark's place and the row's message: the next owner reads from the mark, applies the list,
  // and copies u5 (topic B).
  action addedBefore: bool =
    initWith([mA, lAB, mB, mA, mB], false).then(read).then(writeCopy).then(writeRow).then(rewriteMark)
      .then(read).then(read).then(writeCopy).then(writeRow).then(stop).then(start)
  // S is behind (not new), and u1 and u2 end by age before its turn. At its turn the reader reads the first number (3),
  // its look at the slice's place shows no sign, and it writes S the gap entry for 2 and goes on at u3.
  action agedMark: bool = initWith([mA, mA, mA, mA, mA], false).then(age).then(age).then(read).then(look)
  // A new session waits for a full store more than ten minutes, and u1 and u2 end meanwhile: its turn writes the gap
  // entry for 2.
  action lateNew: bool = initWith([mA, mA, mA, mA, mA], true).then(tenMinutes).then(age).then(age).then(read).then(look)
  // A case that TLC found: copies 1 and 2 are written, the row is not; the reader stops; the next owner reads 1 and 2
  // again from the mark, and its first write is refused on the mailbox's two copies. Both waiting copies count as there
  // already, and nothing is written twice. Fault MK6 drops only 1, writes 2 again, and BehindNoRepeat breaks.
  action refusedRestart: bool = initWith([mA, mA, mA, mA, mA], false).then(read).then(writeCopy).then(read)
    .then(writeCopy).then(stop).then(start).then(read).then(read).then(writeCopy)
  // TLC's second order: the next owner reads 1 alone, is refused on the mailbox's two copies, and reads 2 after; 2 is
  // not above the newest copy the refusal showed, so it is not read for copying. Under MK6 2 is written again.
  action refusedEarly: bool = initWith([mA, mA, mA, mA, mA], false).then(read).then(writeCopy).then(read)
    .then(writeCopy).then(stop).then(start).then(read).then(writeCopy).then(read)
  // A stop between a copy and its row, after the mark moved: the next owner's copy is refused and finds it.
  run copyRowStopCaseBehindTest =
    initWith([mA, mA, mB, mA, mA], false).then(read).then(writeCopy).then(writeRow).then(rewriteMark)
      .then(read).then(writeCopy).then(stop).then(start).then(read).then(writeCopy).then(writeRow)
      .then(read).then(read).then(writeCopy).then(writeRow).then(read).then(writeCopy).then(writeRow).then(catchUp)
      .expect(behindChecks and not(mark.on) and mbox == [1, 2, 4, 5])
  run addedBetweenCaseBehindTest =
    addedBefore.then(read).then(read).then(read).then(read).then(writeCopy).then(writeRow).then(writeCopy)
      .then(writeRow).then(catchUp).expect(behindChecks and not(mark.on) and mbox == [1, 3, 4, 5])
  // Fault MK2: the next owner starts at the row's message (3) with the mark's list (A): u5 (topic B) is passed.
  run startAtRowFaultBehindTest = addedBefore.then(read).then(read).expect(BehindNoLoss)
  // Fault MK1: the reader has read u1 and u2 and written u1 and its row; the mark goes to its read place (2), and a
  // stop drops u2.
  run readPlaceFaultBehindTest =
    initWith([mA, mA, mA, mA, mA], false).then(read).then(read).then(writeCopy).then(writeRow).then(rewriteMark)
      .then(stop)
      .expect(BehindNoLoss)
  // The same on the form: the mark goes to u1, and the next owner copies u2.
  run readPlaceCaseBehindTest =
    initWith([mA, mA, mA, mA, mA], false).then(read).then(read).then(writeCopy).then(writeRow).then(rewriteMark).then(stop)
      .then(start).then(read).then(writeCopy).then(writeRow).expect(behindChecks and mbox == [1, 2])
  run agedMarkCaseBehindTest =
    agedMark.then(writeCopy).then(writeRow).then(read).then(writeCopy).then(writeRow).then(read).then(writeCopy)
      .then(writeRow).then(read).then(writeCopy).then(writeRow).then(catchUp)
      .expect(behindChecks and not(mark.on) and mbox == [-2, 3, 4, 5])
  // Fault MK3: no mark is compared with the first number, and S hears nothing of u1 and u2.
  run agedMarkFaultBehindTest = agedMark.expect(BehindNoLoss)
  // A server that lost its files leads, and S's place lies below its first number (6). The look at the slice's place
  // after the reading shows the sign, and nothing is written.
  run lostMarkCaseBehindTest =
    initWith([mA, mA, mA, mA, mA], false).then(lose).then(read).then(look).expect(behindChecks and signed and mbox == [])
  // Fault MK5: the reader goes on at the first number with no look after its reading, and S's gap entry tells u1 to
  // u5, which the other servers hold.
  run lostMarkFaultBehindTest =
    initWith([mA, mA, mA, mA, mA], false).then(lose).then(read)
      .then(if (FAULT == "gap-without-look") writeCopy else noStep)
      .expect(BehindNoGapForLoss)
  // A new session: u1 and u2 end before its turn, which comes within ten minutes after its first list: no gap, and it
  // starts at u3.
  run newSessionCaseBehindTest =
    initWith([mA, mA, mA, mA, mA], true).then(age).then(age).then(read).then(look).then(read).then(writeCopy)
      .then(writeRow).then(read).then(writeCopy).then(writeRow).then(read).then(writeCopy).then(writeRow).then(catchUp)
      .expect(behindChecks and not(mark.on) and mbox == [3, 4, 5])
  run lateNewCaseBehindTest = lateNew.then(writeCopy).then(writeRow).expect(behindChecks and mbox == [-2])
  // Fault MK4: a new session never hears of a gap, and u1 and u2 are lost untold.
  run lateNewFaultBehindTest = lateNew.expect(BehindNoLoss)
  run refusedRestartCaseBehindTest = refusedRestart.expect(behindChecks and mbox == [1, 2] and rd.buf == [])
  run refusalDropsFirstOnlyFaultBehindTest =
    refusedRestart.then(if (FAULT == "refusal-drops-first-only") writeCopy else noStep).expect(BehindNoRepeat)
  run refusedEarlyCaseBehindTest = refusedEarly.expect(behindChecks and mbox == [1, 2] and rd.buf == [])
  run refusedEarlyFaultBehindTest =
    refusedEarly.then(if (FAULT == "refusal-drops-first-only") writeCopy else noStep).expect(BehindNoRepeat)
}
