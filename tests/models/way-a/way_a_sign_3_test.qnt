// -*- mode: Bluespec; -*-
module way_a_sign_3_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"

  // The sign that the log has lost its end, with profile "cutCases": the log loses u3 (number 3) with no server saying
  // so, and the next message takes number 3. These runs start with "cut"; those with "Single" in their names need one
  // of the single modes. r1 has stored u3's copies and nothing of its state; r2's tail read from m + 1 finds them, the
  // log has no entry 3, and r2 raises the sign. No slice copies anything more.
  run cutCopiesCaseTest =
    copiedIn("cutCases").then(logCut(2)).then(r2Takes).expect(allHold and LostEndSigned and bkt.sign)
  // A stop after m, before the place: m covers both copies, so r2's tail read from 3 finds none; the place (0) is
  // below number 3, so the sign at the slice's place sees nothing either. m's record names u3 at number 3, where the
  // log has no entry, and r2 raises the sign.
  run cutAfterMCaseSingleTest =
    copiedIn("cutCases").then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(writeM("r1")).then(logCut(2))
      .then(r2Takes).expect(allHold and LostEndSigned and bkt.sign)
  run cutLateCopyCaseSingleTest =
    lateCopyAfterTakeoverIn("cutCases").then(mOr("r2")).then(logCut(2)).then(secondTakeover)
      .expect(allHold and LostEndSigned and bkt.sign)
  run cutReusedCopyCaseTest = reusedCopyState.expect(allHold and LostEndSigned and bkt.sign)
  // Fault LE3, the table without the time: number 3 below the first number raises a sign, with no loss.
  run cutAgedSignFaultTest = agedState.expect(SignOnlyAfterLoss)
  run cutRestoreCaseTest = restoredState.expect(allButRepeat and SignOnlyAfterLoss and not(bkt.sign))
  // Fault LI1: the look counts the record's number 3, above the restored log's end, and raises a sign with no loss.
  run cutRestoreOldIdFaultTest = restoredState.expect(SignOnlyAfterLoss)
}
