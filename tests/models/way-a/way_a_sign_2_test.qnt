// -*- mode: Bluespec; -*-
module way_a_sign_2_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  // Fault LE2, whose record never moves from its first, empty value, in that case: r2 sees no sign, skips u4 for both
  // sessions, and its place passes number 3.
  run cutAfterMStaleFaultSingleTest =
    copiedIn("cutCases").then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(writeM("r1")).then(logCut(2))
      .then(r2Takes).then(publish("B"))
      .then(if (FAULT == "end-mark-stale") skips("r2", "s1").then(skips("r2", "s2")).then(finish("r2")) else noStep)
      .expect(LostEndSigned)
  run cutNoAnswerCaseSingleTest =
    unansweredFirstIn("cutCases").then(mOr("r1")).then(logCut(2)).then(r2Takes)
      .expect(allHold and LostEndSigned and bkt.sign)
  // Fault LE2: r2 sees no sign; it skips u4 (number 3) for s1, copies it for s2, and its place passes number 3. s1
  // never gets u4, and nobody is told.
  run cutOneSessionStaleFaultTest =
    oneCopiedState.then(publish("B"))
      .then(if (FAULT == "end-mark-stale") skips("r2", "s1").then(skips("r2", "s2")).then(pushAny).then(storeAny)
        .then(wk("r2")) else noStep)
      .expect(LostEndSigned)
  run cutLaterCopyCaseTest = laterCopyState.expect(allHold and LostEndSigned and bkt.sign)
  // Fault LE2: r2 sees no sign; it skips u5, now number 4, for s1 by s1's row and copies it for s2, and its place
  // passes number 4.
  run cutLaterCopyStaleFaultTest =
    laterCopyState.then(publish("B"))
      .then(if (FAULT == "end-mark-stale") handle("r2", "s1", false).then(handle("r2", "s2", false)).then(pushAny)
        .then(storeAny).then(wk("r2")) else noStep)
      .expect(LostEndSigned)
  // Fault LE2: r2 sees no sign; it skips u4 for s1 by s1's row, which names number 3, and its place passes 3.
  run cutReusedCopyStaleFaultTest =
    reusedCopyState
      .then(if (FAULT == "end-mark-stale") skips("r2", "s1").then(skips("r2", "s2")).then(wk("r2")) else noStep)
      .expect(LostEndSigned)
  run cutTwoCopiesCaseTest =
    twoCopiesState.then(toM("r1")).expect(allHold and SignOnlyAfterLoss and bkt.sign and bkt.m == 0)
}
