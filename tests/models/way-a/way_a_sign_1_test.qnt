// -*- mode: Bluespec; -*-
module way_a_sign_1_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  // Fault LE1: without the look, r2 skips u4 for both sessions and its place passes number 3.
  run cutNoLookTest =
    copiedIn("cutCases").then(logCut(2)).then(r2Takes).then(if (FAULT == "no-end-look") cutSkipped("r2") else noStep)
      .expect(LostEndSigned)
  // After both rows, before m: the copies lie above m, and r2 raises the sign.
  run cutAfterRowsCaseSingleTest =
    copiedIn("cutCases").then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(logCut(2)).then(r2Takes)
      .expect(allHold and LostEndSigned and bkt.sign)
  // m held below the copies (bounds a, b and c of `mPos`): m stays below the copy, and the tail read finds it; with
  // faults SW4, SW5 and SW6 m passes the copy, and m's record names it. Either way the new owner raises the sign: these
  // runs pass on the form and on each of those faults' copies, which now break NumberCurrent only after a restore of
  // the log (`mBeforeRestoreFaultSingleTest` and the runs beside it).
  run cutMBeforeRowCaseSingleTest =
    copiedIn("cutCases").then(mOr("r1")).then(logCut(2)).then(r2Takes).expect(allHold and LostEndSigned and bkt.sign)
  run cutOneSessionCaseTest = oneCopiedState.expect(allHold and LostEndSigned and bkt.sign)
  run cutAgedOutCaseTest = agedState.expect(allHold and SignOnlyAfterLoss and not(bkt.sign))
  // Fault LE4: m moves to 2 and its record keeps u4's stored time at number 3. r1's own place then passes number 3,
  // and s1 never gets u4 (every mode; LostEndSigned does not see it, since no takeover came between).
  run cutTwoCopiesKeptFaultTest =
    twoCopiesState.then(if (FAULT == "end-mark-keeps-one") wk("r1") else noStep).expect(AtLeastOnce)
  // LE4 with a stop between m and the place (single writes): r2's tail read from 3 finds nothing, the record names
  // u4 at number 3, which the log holds, so no sign; r2 skips u4 for s1 by s1's row, and its place passes 3.
  run cutTwoCopiesKeptFaultSingleTest =
    twoCopiesState.then(toM("r1"))
      .then(if (FAULT == "end-mark-keeps-one") r2Takes.then(skips("r2", "s1")).then(skips("r2", "s2"))
        .then(finish("r2")) else noStep)
      .expect(LostEndSigned)
  // s1's list at 1 ends by age while the slice is behind, after s1's list was written again at 5 and 6; the log is
  // restored under a new identity, and r1 reads the identities again on its next connection. By the one look the list
  // written again, first written at 1, counts at r1's place, so r1 copies u3 for s1. Taken by plain listAt there,
  // r1 would know no list of s1 and pass u3 (the search's trace in profile cutCases, one session).
  run cutAgedListRestoreCaseTest =
    initProfile("cutCases").then(publish("B")).then(handle("r1", "s1", false)).then(readList("r2", false))
      .then(tick(MAXAGE)).then(reconnectAt("r2", 0)).then(pause("r1")).then(publish("B")).then(pause("r2")).then(resume("r2"))
      .then(resume("r1")).then(rewrite("s1")).then(tick(4)).then(rewrite("s1")).then(ageLog).then(tick(MAXAGE))
      .then(publish("B")).then(reconnectAt("r1", CLOCK)).then(readList("r1", false)).then(logRestore(7)).then(tick(LIFE))
      .then(tick(MAXAGE)).then(reconnectAt("r1", CLOCK)).then(publish("B")).then(logCut(7)).then(reconnectAt("r2", CLOCK))
      .then(readIds("r1")).then(readIds("r2")).then(tick(1)).then(tick(LIFE)).then(tick(MIN)).then(tick(MAXAGE))
      .then(tick(MIN)).then(tick(MAXAGE)).then(tick(STALL)).then(tick(LIFE)).then(tick(STALL)).then(reconnectAt("r1", CLOCK))
      .then(reconnectAt("r2", CLOCK)).then(readIds("r2")).then(tick(STALL)).then(tick(MIN)).then(readIds("r1"))
      .then(handle("r1", "s1", false)).then(writeRow("r1", "s1")).then(readList("r2", false)).then(writePlace("r1"))
      .then(readList("r1", true)).then(tick(1)).then(handle("r1", "s1", false))
      .expect(AtLeastOnce and nodes.get("r1").lst.get("s1") != NOLIST and nodes.get("r1").pend.get("s1").st == "out")
}
